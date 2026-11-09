#!/usr/bin/env python3
"""Validate registration and shared discovery against the local Docker stack."""

import argparse
from concurrent.futures import ThreadPoolExecutor
import json
import subprocess
import time
import urllib.error
import urllib.parse
import urllib.request

from races import compose
from smoke import BASE, ENV, ROOT, create, request as run_request
from smoke import require_deterministic_agent, wait_ready, wait_state

CHECKS = []


class NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, *args, **kwargs):
        return None


HTTP = urllib.request.build_opener(urllib.request.ProxyHandler({}), NoRedirect())


def request(method, path, body=None, role="operator", expected=(200,)):
    token = ENV["DISCOVERY_TOKEN" if role == "reader" else "ORCH_API_KEY"]
    headers = {"Authorization": "Bearer " + token}
    if path == "/mcp":
        headers.update({"Accept": "application/json, text/event-stream",
                        "MCP-Protocol-Version": "2025-11-25"})
    raw = None
    if body is not None:
        raw = json.dumps(body).encode()
        headers["Content-Type"] = "application/json"
    req = urllib.request.Request(BASE + path, data=raw, headers=headers, method=method)
    try:
        with HTTP.open(req, timeout=20) as response:
            status, output = response.status, response.read(1024 * 1024)
    except urllib.error.HTTPError as error:
        status, output = error.code, error.read(1024 * 1024)
    assert status in expected, f"{method} {path}: expected {expected}, got {status}"
    return json.loads(output) if output else None


def check(label):
    CHECKS.append(label)
    print("PASS:", label, flush=True)


def register(kind, name, endpoint, **extra):
    return request("POST", "/v1/registry/" + kind,
                   {"name": name, "endpoint": endpoint, "tags": ["local"], **extra},
                   expected=(200, 201))


def refresh(kind, identity):
    return request("POST", f"/v1/registry/{kind}/{identity}/refresh", {})


def registry_secret():
    # Store a random fixture-only bearer in emulated Secrets Manager. Its value
    # never appears in command text, console output, registry data, or reports.
    source = """import boto3,json,secrets
c=boto3.client('secretsmanager',endpoint_url='http://aws:5000',region_name='us-east-1',aws_access_key_id='test',aws_secret_access_key='test')
value=json.dumps({'bearer_token':secrets.token_hex(24)})
try:c.create_secret(Name='orchestrator/registry/local-fixture',SecretString=value)
except c.exceptions.ResourceExistsException:c.put_secret_value(SecretId='orchestrator/registry/local-fixture',SecretString=value)
"""
    compose("run", "--rm", "--no-deps", "--entrypoint", "python", "aws-init", "-c", source)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--recovery", action="store_true",
                        help="Also stop/restart the MCP fixture and restart the API.")
    args = parser.parse_args()
    require_deterministic_agent()
    wait_ready()
    request("GET", "/v1/discovery", role="reader")
    request("POST", "/v1/registry/mcp-servers", {}, role="reader", expected=(401,))
    request("GET", "/v1/registry/mcp-servers", role="reader", expected=(401,))
    request("GET", "/internal/discovery", expected=(401,))
    check("separate read-only discovery identity cannot register or access internal controls")

    for endpoint in ["http://169.254.169.254/latest/meta-data", "http://127.0.0.1:8080/mcp",
                     "http://fixture-mcp:8090/mcp?token=forbidden"]:
        request("POST", "/v1/registry/mcp-servers", {"name": "unsafe", "endpoint": endpoint},
                expected=(422,))
    request("POST", "/v1/registry/mcp-servers", {"name": "unsafe", "endpoint": "http://fixture-mcp:8090/mcp",
                                               "bearer_token": "not-allowed"}, expected=(400,))
    check("unapproved/metadata destinations and inline credentials rejected before discovery")

    with ThreadPoolExecutor(max_workers=8) as pool:
        duplicate = list(pool.map(lambda _: register("mcp-servers", "local-tools", "http://fixture-mcp:8090/mcp"), range(8)))
    assert len({item["registration_id"] for item in duplicate}) == 1
    mcp_id = duplicate[0]["registration_id"]
    mcp = refresh("mcp-servers", mcp_id)
    assert mcp["status"] == "READY", mcp.get("last_error")
    assert len(mcp["snapshot"]["tools"]) == 2
    assert all(tool["schema_digest"] for tool in mcp["snapshot"]["tools"])
    request("POST", "/v1/registry/mcp-servers", {"name": "local-tools", "endpoint": "http://fixture-mcp:8090/changed"}, expected=(409,))
    check("concurrent registration is idempotent; MCP handshake, pagination, and schema snapshots work")

    registry_secret()
    modern = register("mcp-servers", "local-tools-modern", "http://fixture-mcp:8090/mcp-modern",
                      protocol_version="2026-07-28", credential_ref="orchestrator/registry/local-fixture")
    modern = refresh("mcp-servers", modern["registration_id"])
    assert modern["status"] == "READY", modern.get("last_error")
    assert modern["snapshot"]["protocol_version"] == "2026-07-28"
    check("modern MCP discovery works with a scoped Secrets Manager credential reference")

    a2a = register("a2a-agents", "research-agent", "http://fixture-a2a:8090/.well-known/agent-card.json")
    a2a = refresh("a2a-agents", a2a["registration_id"])
    assert a2a["status"] == "READY", a2a.get("last_error")
    assert {skill["id"] for skill in a2a["snapshot"]["skills"]} == {"research", "summarize"}
    legacy = register("a2a-agents", "research-agent-legacy", "http://fixture-a2a:8090/legacy-card.json")
    legacy = refresh("a2a-agents", legacy["registration_id"])
    assert legacy["status"] == "READY", legacy.get("last_error")
    assert legacy["snapshot"]["protocol_version"] == "0.3"
    check("A2A 1.0 and 0.3 Agent Cards expose validated skills and interfaces")

    invalid = register("a2a-agents", "invalid-agent", "http://fixture-a2a:8090/bad-card.json")
    assert invalid["status"] == "ERROR"
    malformed = register("mcp-servers", "loop-tools", "http://fixture-mcp:8090/mcp-loop")
    assert malformed["status"] == "ERROR"
    missing = register("mcp-servers", "unavailable-tools", "http://fixture-mcp:8090/mcp-broken")
    assert missing["status"] == "ERROR"
    check("invalid Agent Cards, looping pagination, and unavailable servers remain undiscoverable")

    all_entries = request("GET", "/v1/discovery", role="reader")["entries"]
    fixture_ids = {mcp_id, modern["registration_id"], a2a["registration_id"], legacy["registration_id"]}
    assert len([entry for entry in all_entries if entry["registration_id"] in fixture_ids]) == 8
    assert {e["kind"] for e in all_entries} == {"mcp", "a2a"}
    assert all("credential_ref" not in e and "endpoint" not in e for e in all_entries)
    cursor = ""
    paged = []
    while True:
        page = request("GET", "/v1/discovery?limit=1" + ("&cursor=" + urllib.parse.quote(cursor) if cursor else ""), role="reader")
        paged.extend(page["entries"])
        if not page["truncated"]:
            break
        assert page.get("next_cursor") and page["next_cursor"] != cursor
        cursor = page["next_cursor"]
        assert len(paged) <= len(all_entries)
    assert paged == all_entries
    filtered = request("GET", "/v1/discovery?kind=a2a&q=research&tag=local", role="reader")
    assert filtered["entries"] and all(e["kind"] == "a2a" for e in filtered["entries"])
    resolved = request("GET", "/v1/discovery/" + modern["registration_id"], role="reader")
    assert resolved["endpoint"].endswith("/mcp-modern") and "credential_ref" not in resolved
    with ThreadPoolExecutor(max_workers=2) as pool:
        catalogs = list(pool.map(lambda _: request("GET", "/v1/discovery", role="reader"), range(2)))
    assert catalogs[0] == catalogs[1]
    check("multiple agent clients share a searchable, paginated catalog and credential-free resolution")

    request("PATCH", "/v1/registry/mcp-servers/" + mcp_id, {"enabled": False})
    assert all(e["registration_id"] != mcp_id for e in request("GET", "/v1/discovery", role="reader")["entries"])
    request("GET", "/v1/discovery/" + mcp_id, role="reader", expected=(404,))
    request("POST", "/v1/registry/mcp-servers/" + mcp_id + "/refresh", {}, expected=(409,))
    enabled = request("PATCH", "/v1/registry/mcp-servers/" + mcp_id, {"enabled": True})
    assert enabled["status"] == "READY"
    assert enabled["snapshot_digest"] == mcp["snapshot_digest"]
    check("disable immediately hides capabilities; enable refreshes and preserves unchanged snapshot digests")

    def rpc(method, params):
        return request("POST", "/mcp", {"jsonrpc": "2.0", "id": 1, "method": method, "params": params}, role="reader")
    assert rpc("initialize", {"protocolVersion": "2025-11-25", "capabilities": {}, "clientInfo": {"name": "registry-test", "version": "1"}})["result"]["protocolVersion"] == "2025-11-25"
    request("POST", "/mcp", {"jsonrpc": "2.0", "method": "notifications/initialized"}, role="reader", expected=(202,))
    assert {tool["name"] for tool in rpc("tools/list", {})["result"]["tools"]} == {"catalog.search", "catalog.resolve"}
    result = rpc("tools/call", {"name": "catalog.search", "arguments": {"kind": "a2a"}})["result"]
    assert result["structuredContent"]["entries"]
    assert "error" in rpc("tools/call", {"name": "research.search", "arguments": {}})
    check("external MCP clients can search/resolve the catalog without executing registered tools")

    run_id, _, _ = create("Show registered tools and specialist agents available for planning")
    pending = wait_state(run_id, "WAITING_APPROVAL")
    assert "mcp/local-tools/research.search" in pending["approval"]["content"]
    assert "a2a/research-agent/research" in pending["approval"]["content"]
    assert pending["model_requests"] == 1
    run_request("POST", f"/v1/runs/{run_id}/cancel", {}, "registry-smoke-cancel", expected=202)
    wait_state(run_id, "CANCELLED")
    check("orchestrator agent planning sees registered MCP tools and A2A skills using one model attempt")

    if args.recovery:
        try:
            compose("stop", "--timeout", "10", "fixture-mcp")
            failed = refresh("mcp-servers", mcp_id)
            assert failed["status"] == "ERROR" and failed["snapshot_digest"] == mcp["snapshot_digest"]
            assert all(e["registration_id"] != mcp_id for e in request("GET", "/v1/discovery", role="reader")["entries"])
        finally:
            compose("up", "-d", "--no-deps", "--wait", "--wait-timeout", "90", "fixture-mcp")
        assert refresh("mcp-servers", mcp_id)["status"] == "READY"
        refresh("mcp-servers", modern["registration_id"])
        check("failed refresh removes stale capabilities and fixture recovery restores discovery")
        compose("restart", "api")
        wait_ready()
        restored = request("GET", "/v1/registry/mcp-servers/" + mcp_id)
        assert restored["snapshot_digest"] == mcp["snapshot_digest"]
        assert request("GET", "/v1/discovery", role="reader")["entries"] == all_entries
        check("registrations, snapshots, and shared discovery persist across API restart")

    events = request("GET", "/v1/registry/mcp-servers/" + mcp_id + "/events")["events"]
    assert any(event["type"] == "registration.enabled_changed" for event in events)
    check("registry lifecycle changes have a durable audit record")
    result = {"checked_at": time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime()), "checks": CHECKS,
              "registration_ids": {"mcp": mcp_id, "a2a": a2a["registration_id"]},
              "recovery_tested": args.recovery, "real_aws_used": False, "live_models_used": False}
    (ROOT / ".local").mkdir(exist_ok=True)
    (ROOT / ".local/registry-smoke-result.json").write_text(json.dumps(result, indent=2) + "\n")
    print(f"Completed {len(CHECKS)} registry checks; report saved in .local/registry-smoke-result.json")


if __name__ == "__main__":
    main()
