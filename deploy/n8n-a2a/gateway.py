"""A2A 0.3 JSON-RPC facade over one authenticated n8n research workflow.

The official A2A SDK validates requests, cards and task responses. The Go control
plane owns admission, exclusive dispatch and durable task state. A webhook is
never resent after its exclusive claim, even when its outcome is uncertain.
"""

from __future__ import annotations

import asyncio
import hmac
import json
import os
import re
from dataclasses import dataclass
from typing import Any, Literal
from urllib.parse import urlsplit
from uuid import UUID

import httpx
from a2a.types import (
    AgentCapabilities,
    AgentCard,
    AgentSkill,
    Artifact,
    CancelTaskRequest,
    DataPart,
    GetTaskRequest,
    HTTPAuthSecurityScheme,
    Message,
    Part,
    SecurityScheme,
    SendMessageRequest,
    Task,
    TaskState,
    TaskStatus,
    TextPart,
)
from pydantic import BaseModel, ConfigDict, Field, ValidationError
from starlette.applications import Starlette
from starlette.requests import Request
from starlette.responses import JSONResponse
from starlette.routing import Route

IDENTIFIER = re.compile(r"^[A-Za-z0-9][A-Za-z0-9_.:-]{0,127}$")
MAX_REQUEST = 16384
MAX_WEBHOOK_RESULT = 32768
# Bedrock's budget must stay below the Go A2A client's 35s response-header timeout.
WEBHOOK_TIMEOUT_SECONDS = {"deterministic": 20, "bedrock": 28}


@dataclass(frozen=True)
class Config:
    control_url: str
    control_token: str
    gateway_token: str
    webhook_url: str
    webhook_token: str
    public_url: str
    mode: str = "deterministic"

    @classmethod
    def from_env(cls) -> Config:
        config = cls(
            control_url=os.getenv("CONTROL_URL", "http://api:8080").rstrip("/"),
            control_token=os.environ["A2A_CONTROL_TOKEN"],
            gateway_token=os.environ["A2A_GATEWAY_TOKEN"],
            webhook_url=os.environ["N8N_WEBHOOK_URL"],
            webhook_token=os.environ["N8N_WEBHOOK_TOKEN"],
            public_url=os.getenv("A2A_PUBLIC_URL", "http://n8n-a2a:8095").rstrip("/"),
            mode=os.getenv("GATEWAY_MODE", "deterministic"),
        )
        if config.mode not in WEBHOOK_TIMEOUT_SECONDS:
            raise ValueError("GATEWAY_MODE must be deterministic or bedrock")
        for value in (config.control_url, config.webhook_url, config.public_url):
            parsed = urlsplit(value)
            if (
                parsed.scheme not in {"http", "https"}
                or not parsed.hostname
                or parsed.username
                or parsed.password
                or parsed.query
                or parsed.fragment
            ):
                raise ValueError(
                    "gateway URLs must be absolute and contain no credentials, query or fragment"
                )
        secrets = (config.control_token, config.gateway_token, config.webhook_token)
        if (
            any(
                len(secret) < 24 or any(c.isspace() for c in secret)
                for secret in secrets
            )
            or len(set(secrets)) != 3
        ):
            raise ValueError(
                "gateway credentials must be distinct and at least 24 characters"
            )
        return config


class WebhookResult(BaseModel):
    model_config = ConfigDict(extra="forbid", strict=True)
    topic: str = Field(min_length=1, max_length=512)
    summary: str = Field(min_length=1, max_length=12000)
    source: Literal["n8n"]
    mode: Literal["deterministic", "bedrock"]
    operation_id: str = Field(min_length=1, max_length=128)


class RPCError(Exception):
    def __init__(self, code: int, message: str, http_status: int = 200):
        self.code = code
        self.message = message
        self.http_status = http_status


class ControlError(Exception):
    def __init__(self, status: int):
        self.status = status


def strict_json(raw: bytes) -> Any:
    def pairs(items: list[tuple[str, Any]]) -> dict[str, Any]:
        result: dict[str, Any] = {}
        for key, value in items:
            if key in result or "\x00" in key:
                raise ValueError("duplicate or invalid key")
            result[key] = value
        return result

    def reject_constant(_: str) -> None:
        raise ValueError("non-finite JSON number")

    result = json.loads(
        raw.decode("utf-8"), object_pairs_hook=pairs, parse_constant=reject_constant
    )

    def visit(value: Any, depth: int = 0) -> None:
        if depth > 20:
            raise ValueError("excessive JSON depth")
        if isinstance(value, str):
            if "\x00" in value:
                raise ValueError("invalid JSON string")
            value.encode("utf-8")
        elif isinstance(value, dict):
            for key, child in value.items():
                visit(key, depth + 1)
                visit(child, depth + 1)
        elif isinstance(value, list):
            for child in value:
                visit(child, depth + 1)

    visit(result)
    return result


class ControlClient:
    def __init__(
        self, config: Config, transport: httpx.AsyncBaseTransport | None = None
    ):
        self.config = config
        self.transport = transport

    async def call(self, method: str, path: str, payload: dict | None = None) -> dict:
        try:
            async with asyncio.timeout(5):
                async with (
                    httpx.AsyncClient(
                        transport=self.transport,
                        timeout=httpx.Timeout(4, connect=2),
                        follow_redirects=False,
                        trust_env=False,
                    ) as client,
                    client.stream(
                        method,
                        self.config.control_url + path,
                        json=payload,
                        headers={
                            "Authorization": "Bearer " + self.config.control_token,
                            "Accept": "application/json",
                            "Accept-Encoding": "identity",
                        },
                    ) as response,
                ):
                    if response.status_code not in {200, 201}:
                        raise ControlError(response.status_code)
                    if (
                        response.headers.get("content-encoding", "identity").lower()
                        != "identity"
                    ):
                        raise ValueError("compressed task responses are not supported")
                    raw = bytearray()
                    async for chunk in response.aiter_bytes(chunk_size=4096):
                        raw.extend(chunk)
                        if len(raw) > 98304:
                            raise ValueError("oversized task response")
                    result = strict_json(bytes(raw))
                    if not isinstance(result, dict):
                        raise TypeError("invalid task response")
                    return result
        except ControlError:
            raise
        except (
            httpx.HTTPError,
            TimeoutError,
            ValueError,
            TypeError,
            RecursionError,
        ) as exc:
            raise ControlError(503) from exc


class Gateway:
    def __init__(
        self,
        config: Config,
        control: ControlClient | None = None,
        webhook_transport: httpx.AsyncBaseTransport | None = None,
    ):
        self.config = config
        self.control = control or ControlClient(config)
        self.webhook_transport = webhook_transport
        if config.mode == "bedrock":
            name = "n8n Bedrock research workflow"
            description = "Runs a bounded n8n research summary workflow that calls a language model on AWS Bedrock. No live web research."
            skill_description = "Send one data part with topic (1..512 characters) and operation_id, plus a stable messageId. Returns a model-generated summary from n8n via AWS Bedrock; output is not deterministic. Retries must preserve all input and messageId."
        else:
            name = "n8n research workflow"
            description = "Runs a bounded deterministic n8n research summary workflow. No live web research or model calls."
            skill_description = "Send one data part with topic (1..512 characters) and operation_id, plus a stable messageId. Returns a deterministic summary from n8n. Retries must preserve all input and messageId."
        self.card = AgentCard(
            name=name,
            description=description,
            url=config.public_url + "/a2a",
            version="1.0.0",
            protocol_version="0.3.0",
            preferred_transport="JSONRPC",
            capabilities=AgentCapabilities(streaming=False, push_notifications=False),
            default_input_modes=["application/json"],
            default_output_modes=["application/json"],
            security_schemes={
                "bearer": SecurityScheme(root=HTTPAuthSecurityScheme(scheme="bearer"))
            },
            security=[{"bearer": []}],
            skills=[
                AgentSkill(
                    id="research",
                    name="Research summary",
                    description=skill_description,
                    tags=["n8n", "research", config.mode],
                )
            ],
        )

    def contains_credential(self, value: Any) -> bool:
        if isinstance(value, str):
            return any(
                secret in value
                for secret in (
                    self.config.control_token,
                    self.config.gateway_token,
                    self.config.webhook_token,
                )
            )
        if isinstance(value, dict):
            return any(
                self.contains_credential(key) or self.contains_credential(child)
                for key, child in value.items()
            )
        if isinstance(value, list):
            return any(self.contains_credential(child) for child in value)
        return False

    @staticmethod
    def task(record: dict) -> dict:
        task_id = str(UUID(record["task_id"]))
        state = TaskState(record["state"])
        artifacts = None
        status_message = None
        metadata = {
            "operation_id": record["operation_id"],
            "message_id": record["message_id"],
        }
        if state == TaskState.completed:
            artifacts = [
                Artifact(
                    artifact_id=task_id + ":result",
                    name="research-result",
                    parts=[Part(root=DataPart(data=record["result"]))],
                )
            ]
        if state == TaskState.failed:
            metadata["failure_code"] = record.get(
                "failure_code", "webhook_outcome_unknown"
            )
            metadata["outcome"] = "unknown"
            status_message = Message(
                message_id=task_id + ":status",
                role="agent",
                parts=[
                    Part(
                        root=TextPart(
                            text="The n8n webhook outcome is unknown. It will not be resent automatically; inspect the n8n execution before creating a new operation."
                        )
                    )
                ],
            )
        task = Task(
            id=task_id,
            context_id=record["context_id"],
            status=TaskStatus(
                state=state, timestamp=record["updated_at"], message=status_message
            ),
            artifacts=artifacts,
            metadata=metadata,
        )
        return task.model_dump(mode="json", by_alias=True, exclude_none=True)

    async def webhook(self, topic: str, operation_id: str) -> dict:
        budget = WEBHOOK_TIMEOUT_SECONDS[self.config.mode]
        async with asyncio.timeout(budget + 2):
            async with (
                httpx.AsyncClient(
                    transport=self.webhook_transport,
                    timeout=httpx.Timeout(budget, connect=3),
                    follow_redirects=False,
                    trust_env=False,
                ) as client,
                client.stream(
                    "POST",
                    self.config.webhook_url,
                    json={"topic": topic, "operation_id": operation_id},
                    headers={
                        "Authorization": "Bearer " + self.config.webhook_token,
                        "Accept": "application/json",
                        "Accept-Encoding": "identity",
                    },
                ) as response,
            ):
                if (
                    response.status_code != 200
                    or "application/json"
                    not in response.headers.get("content-type", "").lower()
                ):
                    raise ValueError("webhook did not return a JSON result")
                if (
                    response.headers.get("content-encoding", "identity").lower()
                    != "identity"
                ):
                    raise ValueError("compressed webhook results are not supported")
                raw = bytearray()
                async for chunk in response.aiter_bytes(chunk_size=4096):
                    raw.extend(chunk)
                    if len(raw) > MAX_WEBHOOK_RESULT:
                        raise ValueError("webhook result too large")
                result = WebhookResult.model_validate(strict_json(bytes(raw)))
                if result.topic != topic or result.operation_id != operation_id:
                    raise ValueError("webhook result does not match admitted input")
                if result.mode != self.config.mode:
                    raise ValueError("webhook result mode does not match this gateway")
                encoded = result.model_dump()
                if self.contains_credential(encoded):
                    raise ValueError("webhook result contains a credential")
                if len(json.dumps(encoded).encode()) > MAX_WEBHOOK_RESULT:
                    raise ValueError("normalized webhook result too large")
                return encoded

    async def send(self, body: dict) -> dict:
        request = SendMessageRequest.model_validate(body)
        message = request.params.message
        configuration = request.params.configuration
        if configuration and (
            configuration.push_notification_config or configuration.blocking is False
        ):
            raise RPCError(-32004, "Only bounded blocking execution is supported")
        if (
            configuration
            and configuration.accepted_output_modes
            and "application/json" not in configuration.accepted_output_modes
        ):
            raise RPCError(-32005, "Only application/json output is supported")
        if (
            message.role != "user"
            or message.task_id
            or message.extensions
            or message.reference_task_ids
            or len(message.parts) != 1
            or not isinstance(message.parts[0].root, DataPart)
        ):
            raise RPCError(-32602, "Send one user data part to start a new task")
        data = message.parts[0].root.data
        metadata = message.metadata or {}
        if set(data) - {"topic", "operation_id"} or set(metadata) - {"operation_id"}:
            raise RPCError(-32602, "Unsupported task input fields")
        operation_id = data.get("operation_id", metadata.get("operation_id"))
        if (
            "operation_id" in data
            and "operation_id" in metadata
            and data["operation_id"] != metadata["operation_id"]
        ):
            raise RPCError(-32602, "Conflicting operation_id values")
        topic = data.get("topic")
        if (
            not isinstance(topic, str)
            or not topic.strip()
            or len(topic) > 512
            or len(topic.encode()) > 2048
        ):
            raise RPCError(-32602, "topic must contain 1..512 characters")
        for value in (message.message_id, operation_id):
            if not isinstance(value, str) or not IDENTIFIER.fullmatch(value):
                raise RPCError(
                    -32602, "A stable messageId and operation_id are required"
                )
        if message.context_id and not IDENTIFIER.fullmatch(message.context_id):
            raise RPCError(-32602, "Invalid contextId")
        admission = {
            "topic": topic,
            "operation_id": operation_id,
            "message_id": message.message_id,
        }
        if message.context_id:
            admission["context_id"] = message.context_id
        if self.contains_credential(admission):
            raise RPCError(-32602, "Task input contains a service credential")
        try:
            record = await self.control.call("POST", "/internal/a2a/tasks", admission)
        except ControlError as exc:
            if exc.status == 409:
                raise RPCError(
                    -32602, "messageId or operation_id already has different input"
                ) from exc
            raise
        if record["state"] != "submitted":
            return self.task(record)
        task_id = str(UUID(record["task_id"]))
        claim = await self.control.call(
            "POST", f"/internal/a2a/tasks/{task_id}/claim", {}
        )
        if not claim["claimed"]:
            return self.task(claim["task"])
        completion = {"claim_token": claim["claim_token"]}
        try:
            result = await self.webhook(topic, operation_id)
            completion.update(state="completed", result=result)
        except (httpx.HTTPError, TimeoutError, ValueError, RecursionError):
            completion.update(state="failed", failure_code="webhook_outcome_unknown")
        # No dispatch retry follows a failed receipt. The durable lease will
        # eventually report uncertainty, including after process termination.
        record = await self.control.call(
            "POST", f"/internal/a2a/tasks/{task_id}/complete", completion
        )
        return self.task(record)

    async def rpc(self, request: Request) -> JSONResponse:
        if request.headers.get("origin"):
            return JSONResponse(
                {"error": "browser origins are not admitted"}, status_code=403
            )
        expected = "Bearer " + self.config.gateway_token
        if not hmac.compare_digest(
            request.headers.get("authorization", "").encode(), expected.encode()
        ):
            return JSONResponse({"error": "unauthorized"}, status_code=401)
        identifier = None
        try:
            if (
                request.headers.get("content-type", "").split(";")[0].lower()
                != "application/json"
            ):
                raise RPCError(-32600, "Content-Type must be application/json", 415)
            raw = bytearray()
            async with asyncio.timeout(5):
                async for chunk in request.stream():
                    raw.extend(chunk)
                    if len(raw) > MAX_REQUEST:
                        raise RPCError(-32600, "Request is too large", 413)
            try:
                body = strict_json(bytes(raw))
            except (ValueError, RecursionError) as exc:
                raise RPCError(-32700, "Invalid JSON") from exc
            if (
                not isinstance(body, dict)
                or body.get("jsonrpc") != "2.0"
                or set(body) - {"id", "jsonrpc", "method", "params"}
            ):
                raise RPCError(-32600, "Invalid JSON-RPC request")
            value = body.get("id")
            if (
                isinstance(value, bool)
                or not isinstance(value, (str, int))
                or (isinstance(value, str) and len(value) > 128)
            ):
                raise RPCError(-32600, "A bounded request id is required")
            identifier = value
            method = body.get("method")
            if method == "message/send":
                result = await self.send(body)
            elif method in {"tasks/get", "tasks/cancel"}:
                model = GetTaskRequest if method == "tasks/get" else CancelTaskRequest
                validated = model.model_validate(body)
                try:
                    task_id = str(UUID(validated.params.id))
                except ValueError as exc:
                    raise RPCError(-32001, "Task not found") from exc
                path = f"/internal/a2a/tasks/{task_id}"
                try:
                    if method == "tasks/get":
                        record = await self.control.call("GET", path)
                    else:
                        record = await self.control.call("POST", path + "/cancel", {})
                except ControlError as exc:
                    if method == "tasks/cancel" and exc.status == 409:
                        raise RPCError(
                            -32002,
                            "Task cannot be canceled after dispatch or completion",
                        ) from exc
                    raise
                result = self.task(record)
            else:
                raise RPCError(-32601, "Method not found")
            return JSONResponse({"jsonrpc": "2.0", "id": identifier, "result": result})
        except ValidationError:
            error = RPCError(-32602, "Invalid A2A parameters")
        except RPCError as exc:
            error = exc
        except ControlError as exc:
            error = (
                RPCError(-32001, "Task not found")
                if exc.status == 404
                else RPCError(-32603, "Task store unavailable", 503)
            )
        except TimeoutError:
            error = RPCError(-32600, "Request body timed out", 408)
        except (ValueError, KeyError, TypeError):
            error = RPCError(-32603, "Invalid task store response", 503)
        return JSONResponse(
            {
                "jsonrpc": "2.0",
                "id": identifier,
                "error": {"code": error.code, "message": error.message},
            },
            status_code=error.http_status,
        )


def create_app(
    config: Config | None = None,
    *,
    control: ControlClient | None = None,
    webhook_transport: httpx.AsyncBaseTransport | None = None,
) -> Starlette:
    gateway = Gateway(config or Config.from_env(), control, webhook_transport)

    async def card(_: Request) -> JSONResponse:
        return JSONResponse(
            gateway.card.model_dump(mode="json", by_alias=True, exclude_none=True)
        )

    async def health(_: Request) -> JSONResponse:
        return JSONResponse({"status": "ok"})

    return Starlette(
        routes=[
            Route("/healthz", health),
            Route("/.well-known/agent-card.json", card),
            Route("/a2a", gateway.rpc, methods=["POST"]),
        ]
    )
