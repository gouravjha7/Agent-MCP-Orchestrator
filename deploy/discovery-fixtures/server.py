"""Deterministic HTTP fixtures for registry discovery; no tools or agents execute."""

import json
import os
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from urllib.parse import urlsplit

PROTOCOL_VERSION = "2025-11-25"
MODERN_PROTOCOL_VERSION = "2026-07-28"
MAX_BODY_BYTES = 65_536
TOOLS = [
    {
        "name": "research.search",
        "title": "Research search fixture",
        "description": "Discovery fixture for research search. Tool execution is unavailable.",
        "inputSchema": {
            "type": "object",
            "properties": {"query": {"type": "string", "minLength": 1}},
            "required": ["query"],
            "additionalProperties": False,
        },
        "annotations": {"readOnlyHint": True, "destructiveHint": False},
    },
    {
        "name": "text.summarize",
        "title": "Text summary fixture",
        "description": "Discovery fixture for text summarization. Tool execution is unavailable.",
        "inputSchema": {
            "type": "object",
            "properties": {"text": {"type": "string", "minLength": 1}},
            "required": ["text"],
            "additionalProperties": False,
        },
        "annotations": {"readOnlyHint": True, "destructiveHint": False},
    },
]


def tool_page(params, *, loop=False):
    cursor = params.get("cursor")
    if cursor is not None and (
        not isinstance(cursor, str) or cursor not in {"", "summary-page"}
    ):
        raise ValueError("Invalid cursor")
    if not cursor:
        return {"tools": [TOOLS[0]], "nextCursor": "summary-page"}
    result = {"tools": [TOOLS[1]]}
    if loop:
        result["nextCursor"] = "summary-page"
    return result


def agent_card(base_url, *, legacy=False):
    card = {
        "name": "local-research-agent",
        "description": (
            "Discovery fixture for a research and summary agent. "
            "The advertised endpoint does not execute tasks."
        ),
        "version": "1.0.0",
        "capabilities": {},
        "defaultInputModes": ["text/plain"],
        "defaultOutputModes": ["text/plain"],
        "skills": [
            {
                "id": "research",
                "name": "Research discovery fixture",
                "description": "Research capability metadata for registry tests only.",
                "tags": ["research", "discovery-fixture"],
            },
            {
                "id": "summarize",
                "name": "Summary discovery fixture",
                "description": "Summarization capability metadata for registry tests only.",
                "tags": ["summarize", "discovery-fixture"],
            },
        ],
    }
    endpoint = base_url.rstrip("/") + "/a2a"
    if legacy:
        card.update(
            protocolVersion="0.3.0",
            url=endpoint,
            preferredTransport="JSONRPC",
        )
    else:
        card["supportedInterfaces"] = [
            {
                "url": endpoint,
                "protocolBinding": "JSONRPC",
                "protocolVersion": "1.0",
            }
        ]
    return card


class FixtureServer(ThreadingHTTPServer):
    daemon_threads = True

    def __init__(self, address, *, mode, public_base_url):
        if mode not in {"mcp", "a2a"}:
            raise ValueError("MODE must be mcp or a2a")
        origin = urlsplit(public_base_url)
        if (
            origin.scheme not in {"http", "https"}
            or not origin.netloc
            or origin.username
            or origin.password
            or origin.path not in {"", "/"}
            or origin.query
            or origin.fragment
        ):
            raise ValueError(
                "PUBLIC_BASE_URL must be an HTTP origin without credentials"
            )
        self.mode = mode
        self.public_base_url = public_base_url.rstrip("/")
        super().__init__(address, FixtureHandler)


class FixtureHandler(BaseHTTPRequestHandler):
    server_version = "OrchestratorDiscoveryFixture/1.0"

    def log_message(self, *_args):
        # Fixture logs never echo request bodies, credentials, or arbitrary URLs.
        pass

    def setup(self):
        super().setup()
        self.connection.settimeout(5)

    def respond(self, status, payload=None, *, headers=None):
        encoded = (
            json.dumps(payload, separators=(",", ":")).encode("utf-8")
            if payload is not None
            else b""
        )
        self.send_response(status)
        if payload is not None:
            self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(encoded)))
        self.send_header("Cache-Control", "no-store")
        for name, value in (headers or {}).items():
            self.send_header(name, value)
        self.end_headers()
        if encoded:
            self.wfile.write(encoded)

    def allowed_origin(self):
        origin = self.headers.get("Origin")
        if origin is not None and origin != self.server.public_base_url:
            self.respond(403, {"error": "origin_not_allowed"})
            return False
        return True

    def rpc_error(self, request_id, code, message, *, status=200, data=None):
        error = {"code": code, "message": message}
        if data is not None:
            error["data"] = data
        self.respond(
            status,
            {
                "jsonrpc": "2.0",
                "id": request_id,
                "error": error,
            },
        )

    def do_GET(self):
        if not self.allowed_origin():
            return
        if self.path == "/healthz":
            self.respond(200, {"status": "ok", "mode": self.server.mode})
        elif self.server.mode == "a2a" and self.path in {
            "/.well-known/agent-card.json",
            "/legacy-card.json",
        }:
            self.respond(
                200,
                agent_card(
                    self.server.public_base_url,
                    legacy=self.path == "/legacy-card.json",
                ),
            )
        elif self.server.mode == "a2a" and self.path == "/bad-card.json":
            self.respond(200, {"name": "invalid-agent", "skills": "invalid"})
        elif self.server.mode == "mcp" and self.path in {
            "/mcp",
            "/mcp-loop",
            "/mcp-modern",
        }:
            self.respond(405, {"error": "sse_not_supported"}, headers={"Allow": "POST"})
        else:
            self.respond(404, {"error": "not_found"})

    def do_POST(self):
        if not self.allowed_origin():
            return
        if self.server.mode == "mcp" and self.path == "/mcp-broken":
            self.respond(503, {"error": "fixture_unavailable"})
            return
        expected_paths = (
            {"/mcp", "/mcp-loop", "/mcp-modern"}
            if self.server.mode == "mcp"
            else {"/a2a"}
        )
        if self.path not in expected_paths:
            self.respond(404, {"error": "not_found"})
            return
        if self.headers.get("Transfer-Encoding"):
            self.respond(400, {"error": "transfer_encoding_not_supported"})
            return
        try:
            length = int(self.headers.get("Content-Length", "-1"))
        except ValueError:
            self.respond(400, {"error": "invalid_content_length"})
            return
        if length < 0:
            self.respond(411, {"error": "content_length_required"})
            return
        if length > MAX_BODY_BYTES:
            self.respond(413, {"error": "request_too_large"})
            return
        if self.headers.get_content_type() != "application/json":
            self.respond(415, {"error": "json_required"})
            return
        try:
            request = json.loads(self.rfile.read(length))
        except (UnicodeDecodeError, json.JSONDecodeError):
            self.rpc_error(None, -32700, "Parse error")
            return
        if not isinstance(request, dict) or request.get("jsonrpc") != "2.0":
            self.rpc_error(None, -32600, "Invalid request")
            return
        request_id = request.get("id")
        if not isinstance(request.get("method"), str) or isinstance(
            request_id, (dict, list, bool)
        ):
            self.rpc_error(None, -32600, "Invalid request")
            return
        params = request.get("params", {})
        if not isinstance(params, dict):
            self.rpc_error(request_id, -32602, "Invalid params")
            return
        method = request["method"]
        if self.server.mode == "a2a":
            self.rpc_error(
                request_id, -32601, "Discovery fixture does not execute tasks"
            )
            return
        if self.path == "/mcp-modern":
            self.modern_rpc(request_id, method, params)
            return
        if method == "server/discover":
            # This endpoint supports only the explicitly selected 2025 protocol.
            self.rpc_error(request_id, -32601, "Method not found")
            return
        if (
            method != "initialize"
            and self.headers.get("MCP-Protocol-Version") != PROTOCOL_VERSION
        ):
            self.respond(400, {"error": "unsupported_protocol_version"})
            return
        if method == "notifications/initialized" and "id" not in request:
            self.respond(202)
            return
        if "id" not in request or request_id is None:
            self.respond(400, {"error": "request_id_required"})
            return
        if method == "initialize":
            result = {
                "protocolVersion": PROTOCOL_VERSION,
                "capabilities": {"tools": {"listChanged": False}},
                "serverInfo": {"name": "local-research-tools", "version": "1.0.0"},
                "instructions": "Discovery fixture only. Tools cannot be executed.",
            }
        elif method == "tools/list":
            try:
                result = tool_page(params, loop=self.path == "/mcp-loop")
            except ValueError:
                self.rpc_error(request_id, -32602, "Invalid cursor")
                return
        elif method == "ping":
            result = {}
        else:
            self.rpc_error(
                request_id, -32601, "Discovery fixture does not execute tools"
            )
            return
        self.respond(200, {"jsonrpc": "2.0", "id": request_id, "result": result})

    def modern_rpc(self, request_id, method, params):
        if request_id is None:
            self.rpc_error(None, -32600, "Request id required", status=400)
            return
        meta = params.get("_meta")
        if (
            not isinstance(meta, dict)
            or not isinstance(meta.get("io.modelcontextprotocol/protocolVersion"), str)
            or not isinstance(
                meta.get("io.modelcontextprotocol/clientCapabilities"), dict
            )
        ):
            self.rpc_error(
                request_id, -32602, "Required request metadata missing", status=400
            )
            return
        version = meta["io.modelcontextprotocol/protocolVersion"]
        if (
            self.headers.get("MCP-Protocol-Version") != version
            or self.headers.get("Mcp-Method") != method
        ):
            self.rpc_error(request_id, -32020, "Header mismatch", status=400)
            return
        if version != MODERN_PROTOCOL_VERSION:
            self.rpc_error(
                request_id,
                -32022,
                "Unsupported protocol version",
                status=400,
                data={"supported": [MODERN_PROTOCOL_VERSION], "requested": version},
            )
            return
        if method == "server/discover":
            result = {
                "supportedVersions": [MODERN_PROTOCOL_VERSION],
                "capabilities": {"tools": {}},
                "instructions": "Discovery fixture only. Tools cannot be executed.",
            }
        elif method == "tools/list":
            try:
                result = tool_page(params)
            except ValueError:
                self.rpc_error(request_id, -32602, "Invalid cursor", status=400)
                return
        else:
            self.rpc_error(
                request_id, -32601, "Discovery fixture method unavailable", status=404
            )
            return
        result["resultType"] = "complete"
        result["_meta"] = {
            "io.modelcontextprotocol/serverInfo": {
                "name": "local-research-tools-modern",
                "version": "1.0.0",
            }
        }
        self.respond(200, {"jsonrpc": "2.0", "id": request_id, "result": result})


def main():
    mode = os.environ.get("MODE", "mcp")
    port = int(os.environ.get("PORT", "8090"))
    base_url = os.environ.get("PUBLIC_BASE_URL", f"http://fixture-{mode}:{port}")
    server = FixtureServer(("0.0.0.0", port), mode=mode, public_base_url=base_url)
    print(f"Discovery fixture ready: mode={mode}, port={port}", flush=True)
    try:
        server.serve_forever()
    finally:
        server.server_close()


if __name__ == "__main__":
    main()
