import asyncio
import copy
import dataclasses
import gzip
import json
import threading
from concurrent.futures import ThreadPoolExecutor
from uuid import uuid4

import httpx
import pytest
from a2a.types import AgentCard, Task
from gateway import Config, ControlClient, create_app
from starlette.testclient import TestClient

CONFIG = Config(
    "http://control",
    "c" * 32,
    "g" * 32,
    "http://n8n/webhook/research",
    "n" * 32,
    "http://gateway",
)
HEADERS = {"Authorization": "Bearer " + CONFIG.gateway_token}


class TaskStoreAPI:
    """HTTP contract double. The Go integration test covers actual PostgreSQL CAS."""

    def __init__(self):
        self.tasks = {}
        self.lock = threading.Lock()
        self.fail_receipt = False

    def __call__(self, request):
        assert request.headers["authorization"] == "Bearer " + CONFIG.control_token
        body = json.loads(request.content or b"{}")
        path = request.url.path.removeprefix("/internal/a2a/tasks")
        with self.lock:
            if path == "":
                for task in self.tasks.values():
                    if task["message_id"] == body["message_id"]:
                        if task["input"] != body:
                            return httpx.Response(409)
                        return httpx.Response(200, json=task)
                    if task["operation_id"] == body["operation_id"]:
                        return httpx.Response(409)
                task_id = str(uuid4())
                task = dict(
                    body,
                    task_id=task_id,
                    context_id=body.get("context_id", str(uuid4())),
                    state="submitted",
                    updated_at="2026-01-01T00:00:00Z",
                    input=body,
                )
                self.tasks[task_id] = task
                return httpx.Response(201, json=task)
            pieces = path.strip("/").split("/")
            task = self.tasks.get(pieces[0])
            if task is None:
                return httpx.Response(404)
            if request.method == "GET":
                return httpx.Response(200, json=task)
            if pieces[1] == "claim":
                claimed = task["state"] == "submitted"
                if claimed:
                    task["state"] = "working"
                    task["claim_token"] = str(uuid4())
                return httpx.Response(
                    200,
                    json={
                        "claimed": claimed,
                        "claim_token": task.get("claim_token"),
                        "task": task,
                    },
                )
            if pieces[1] == "complete":
                if self.fail_receipt:
                    return httpx.Response(503)
                assert task["state"] == "working"
                assert task["claim_token"] == body["claim_token"]
                task.update(body)
                return httpx.Response(200, json=task)
            if pieces[1] == "cancel":
                if task["state"] not in {"submitted", "canceled"}:
                    return httpx.Response(409)
                task["state"] = "canceled"
                return httpx.Response(200, json=task)
            raise AssertionError("unexpected task route")


class Webhook:
    def __init__(self, result_mode="deterministic"):
        self.calls = 0
        self.mode = "ok"
        self.result_mode = result_mode

    async def __call__(self, request):
        self.calls += 1
        assert str(request.url) == CONFIG.webhook_url
        assert request.headers["authorization"] == "Bearer " + CONFIG.webhook_token
        body = json.loads(request.content)
        await asyncio.sleep(0.01)
        if self.mode == "redirect":
            return httpx.Response(302, headers={"location": "http://evil.invalid"})
        if self.mode == "timeout":
            raise httpx.ReadTimeout("do not leak secret upstream context")
        if self.mode == "oversize":
            return httpx.Response(
                200, content=b"x" * 32769, headers={"content-type": "application/json"}
            )
        if self.mode == "invalid":
            body["operation_id"] = "different"
        if self.mode == "compressed":
            return httpx.Response(
                200,
                content=gzip.compress(
                    json.dumps(
                        dict(
                            body,
                            source="n8n",
                            mode="deterministic",
                            summary="n8n result",
                        )
                    ).encode()
                ),
                headers={
                    "content-type": "application/json",
                    "content-encoding": "gzip",
                },
            )
        if self.mode == "credential":
            return httpx.Response(
                200,
                json=dict(
                    body,
                    source="n8n",
                    mode="deterministic",
                    summary=CONFIG.webhook_token,
                ),
            )
        return httpx.Response(
            200,
            json=dict(body, source="n8n", mode=self.result_mode, summary="n8n result"),
        )


def rpc_body(method="message/send", params=None):
    if params is None:
        params = {
            "message": {
                "role": "user",
                "messageId": "message-1",
                "parts": [
                    {
                        "kind": "data",
                        "data": {
                            "topic": "durable agents",
                            "operation_id": "operation-1",
                        },
                    }
                ],
            }
        }
    return {"jsonrpc": "2.0", "id": "request-1", "method": method, "params": params}


def setup_gateway(store=None, webhook=None, config=CONFIG):
    store = store or TaskStoreAPI()
    webhook = webhook or Webhook()
    control = ControlClient(config, httpx.MockTransport(store))
    app = create_app(
        config, control=control, webhook_transport=httpx.MockTransport(webhook)
    )
    return TestClient(app), store, webhook


BEDROCK_CONFIG = dataclasses.replace(CONFIG, mode="bedrock")


def test_bedrock_mode_accepts_only_bedrock_results():
    client, _, webhook = setup_gateway(
        webhook=Webhook(result_mode="bedrock"), config=BEDROCK_CONFIG
    )
    card = AgentCard.model_validate(client.get("/.well-known/agent-card.json").json())
    assert card.skills[0].id == "research"
    assert "bedrock" in card.skills[0].tags and "deterministic" not in card.skills[0].tags
    task = Task.model_validate(
        client.post("/a2a", json=rpc_body(), headers=HEADERS).json()["result"]
    )
    assert task.status.state.value == "completed"
    assert task.artifacts[0].parts[0].root.data["mode"] == "bedrock"

    client, _, webhook = setup_gateway(webhook=Webhook(), config=BEDROCK_CONFIG)
    result = client.post("/a2a", json=rpc_body(), headers=HEADERS).json()["result"]
    assert result["status"]["state"] == "failed" and webhook.calls == 1


def test_deterministic_mode_rejects_bedrock_results():
    client, _, _ = setup_gateway(webhook=Webhook(result_mode="bedrock"))
    result = client.post("/a2a", json=rpc_body(), headers=HEADERS).json()["result"]
    assert result["status"]["state"] == "failed"


def test_unknown_gateway_mode_is_rejected(monkeypatch):
    for key, value in {
        "A2A_CONTROL_TOKEN": "c" * 32,
        "A2A_GATEWAY_TOKEN": "g" * 32,
        "N8N_WEBHOOK_URL": "http://n8n/webhook/research",
        "N8N_WEBHOOK_TOKEN": "n" * 32,
        "GATEWAY_MODE": "openai",
    }.items():
        monkeypatch.setenv(key, value)
    with pytest.raises(ValueError):
        Config.from_env()


def test_official_agent_card_and_unauthorized_requests():
    client, store, webhook = setup_gateway()
    card = AgentCard.model_validate(client.get("/.well-known/agent-card.json").json())
    assert card.protocol_version == "0.3.0"
    assert card.url == "http://gateway/a2a"
    assert card.skills[0].id == "research"
    assert card.security == [{"bearer": []}]
    assert not card.capabilities.streaming
    assert client.post("/a2a", json=rpc_body()).status_code == 401
    assert (
        client.post(
            "/a2a", json=rpc_body(), headers={**HEADERS, "Origin": "http://example.com"}
        ).status_code
        == 403
    )
    assert not store.tasks and webhook.calls == 0


def test_success_uses_real_webhook_result_and_survives_gateway_restart():
    client, store, webhook = setup_gateway()
    response = client.post("/a2a", json=rpc_body(), headers=HEADERS)
    assert response.status_code == 200, response.text
    result = response.json()["result"]
    task = Task.model_validate(result)
    assert result["kind"] == "task"
    assert task.status.state.value == "completed"
    assert task.artifacts[0].parts[0].root.data["summary"] == "n8n result"
    new_client, _, _ = setup_gateway(store, webhook)
    assert (
        new_client.post("/a2a", json=rpc_body(), headers=HEADERS).json()["result"]
        == result
    )
    lookup = rpc_body("tasks/get", {"id": task.id})
    assert (
        new_client.post("/a2a", json=lookup, headers=HEADERS).json()["result"] == result
    )
    assert webhook.calls == 1


def test_concurrent_duplicate_send_dispatches_once():
    client, _, webhook = setup_gateway()
    with ThreadPoolExecutor(max_workers=8) as pool:
        results = list(
            pool.map(
                lambda _: client.post("/a2a", json=rpc_body(), headers=HEADERS).json(),
                range(8),
            )
        )
    assert len({result["result"]["id"] for result in results}) == 1
    assert {result["result"]["status"]["state"] for result in results} <= {
        "working",
        "completed",
    }
    assert webhook.calls == 1


def test_duplicate_message_or_operation_with_changed_input_rejected():
    client, _, webhook = setup_gateway()
    client.post("/a2a", json=rpc_body(), headers=HEADERS)
    changed = rpc_body()
    changed["params"]["message"]["parts"][0]["data"]["topic"] = "different topic"
    assert (
        client.post("/a2a", json=changed, headers=HEADERS).json()["error"]["code"]
        == -32602
    )
    changed = rpc_body()
    changed["params"]["message"]["messageId"] = "message-2"
    assert (
        client.post("/a2a", json=changed, headers=HEADERS).json()["error"]["code"]
        == -32602
    )
    assert webhook.calls == 1


@pytest.mark.parametrize(
    "mode", ["timeout", "redirect", "oversize", "invalid", "credential", "compressed"]
)
def test_uncertain_outcome_is_persisted_and_never_resent(mode):
    client, store, webhook = setup_gateway()
    webhook.mode = mode
    response = client.post("/a2a", json=rpc_body(), headers=HEADERS)
    result = response.json()["result"]
    assert result["status"]["state"] == "failed"
    assert result["metadata"]["outcome"] == "unknown"
    assert "secret" not in response.text and "evil.invalid" not in response.text
    assert CONFIG.webhook_token not in response.text
    fresh, _, _ = setup_gateway(store, webhook)
    assert (
        fresh.post("/a2a", json=rpc_body(), headers=HEADERS).json()["result"] == result
    )
    assert webhook.calls == 1


def test_uncommitted_result_does_not_trigger_another_webhook():
    client, store, webhook = setup_gateway()
    store.fail_receipt = True
    response = client.post("/a2a", json=rpc_body(), headers=HEADERS)
    assert response.status_code == 503
    fresh, _, _ = setup_gateway(store, webhook)
    repeated = fresh.post("/a2a", json=rpc_body(), headers=HEADERS).json()
    assert repeated["result"]["status"]["state"] == "working"
    assert webhook.calls == 1


def test_task_lookup_and_cancellation_are_honest():
    client, store, _ = setup_gateway()
    unknown = rpc_body("tasks/get", {"id": str(uuid4())})
    assert (
        client.post("/a2a", json=unknown, headers=HEADERS).json()["error"]["code"]
        == -32001
    )
    task = client.post("/a2a", json=rpc_body(), headers=HEADERS).json()["result"]
    cancel = rpc_body("tasks/cancel", {"id": task["id"]})
    assert (
        client.post("/a2a", json=cancel, headers=HEADERS).json()["error"]["code"]
        == -32002
    )
    store.tasks[task["id"]]["state"] = "working"
    assert (
        client.post("/a2a", json=cancel, headers=HEADERS).json()["error"]["code"]
        == -32002
    )
    store.tasks[task["id"]]["state"] = "submitted"
    assert (
        client.post("/a2a", json=cancel, headers=HEADERS).json()["result"]["status"][
            "state"
        ]
        == "canceled"
    )


@pytest.mark.parametrize(
    "mutation",
    [
        lambda b: b["params"]["message"]["parts"][0]["data"].pop("operation_id"),
        lambda b: b["params"]["message"]["parts"][0]["data"].update(topic="x" * 513),
        lambda b: b["params"]["message"]["parts"][0]["data"].update(topic=" "),
        lambda b: b["params"]["message"].update(role="agent"),
        lambda b: b["params"]["message"].update(taskId=str(uuid4())),
        lambda b: b["params"]["message"].update(metadata={"operation_id": "conflict"}),
        lambda b: b["params"].update(configuration={"blocking": False}),
    ],
)
def test_invalid_or_unsupported_input_has_no_effect(mutation):
    client, store, webhook = setup_gateway()
    body = copy.deepcopy(rpc_body())
    mutation(body)
    response = client.post("/a2a", json=body, headers=HEADERS)
    assert "error" in response.json()
    assert not store.tasks and webhook.calls == 0


def test_json_bounds_duplicate_keys_and_unknown_method():
    client, store, webhook = setup_gateway()
    content_headers = {**HEADERS, "Content-Type": "application/json"}
    for raw in [b'{"id":1,"id":2}', b'{"value":"\\u0000"}', b"[" * 1000]:
        assert (
            client.post("/a2a", content=raw, headers=content_headers).json()["error"][
                "code"
            ]
            == -32700
        )
    assert (
        client.post("/a2a", content=b"x" * 16385, headers=content_headers).status_code
        == 413
    )
    assert (
        client.post("/a2a", json=rpc_body("message/stream"), headers=HEADERS).json()[
            "error"
        ]["code"]
        == -32601
    )
    assert not store.tasks and webhook.calls == 0


def test_operation_id_can_be_in_message_metadata():
    client, _, webhook = setup_gateway()
    body = rpc_body()
    data = body["params"]["message"]["parts"][0]["data"]
    body["params"]["message"]["metadata"] = {"operation_id": data.pop("operation_id")}
    assert (
        client.post("/a2a", json=body, headers=HEADERS).json()["result"]["status"][
            "state"
        ]
        == "completed"
    )
    assert webhook.calls == 1


def test_credential_in_task_input_is_not_persisted():
    client, store, webhook = setup_gateway()
    body = rpc_body()
    body["params"]["message"]["parts"][0]["data"]["topic"] = CONFIG.gateway_token
    assert (
        client.post("/a2a", json=body, headers=HEADERS).json()["error"]["code"]
        == -32602
    )
    assert not store.tasks and webhook.calls == 0
