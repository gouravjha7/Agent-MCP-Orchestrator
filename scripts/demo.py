#!/usr/bin/env python3
"""Operate the local Docker demo without exposing credentials or autoapproving runs."""

from __future__ import annotations

import argparse
import json
import re
import sys
import urllib.error
import urllib.request
import uuid
from pathlib import Path
from typing import Any

ROOT = Path(__file__).resolve().parents[1]
MAX_JSON_BYTES = 1024 * 1024
MAX_ARTIFACT_BYTES = 32 * 1024


class DemoError(Exception):
    """An intentionally sanitized message suitable for the terminal."""


class NoRedirects(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, req, fp, code, msg, headers, newurl):
        # Never forward the local API credential or repeat a write on redirect.
        return None


def load_local_config() -> tuple[str, int]:
    """Read simple dotenv values as data, without sourcing or expanding the file."""
    try:
        with (ROOT / ".env").open(encoding="utf-8") as source:
            text = source.read(65537)
    except FileNotFoundError:
        raise DemoError("Missing .env; run python3 scripts/dev-env.py first.") from None
    except (OSError, UnicodeError):
        raise DemoError("Cannot read the local .env file.") from None
    if len(text) > 65536:
        raise DemoError("The local .env file exceeds the supported size.")

    values: dict[str, str] = {}
    for line in text.splitlines():
        line = line.strip()
        if not line or line.startswith("#"):
            continue
        if line.startswith("export "):
            line = line[7:].lstrip()
        key, separator, value = line.partition("=")
        key = key.strip()
        if not separator or key not in {"ORCH_API_KEY", "API_PORT"}:
            continue
        if key in values:
            raise DemoError("Duplicate API configuration in .env.")
        value = value.strip()
        if value.startswith(("'", '"')):
            if len(value) < 2 or value[-1] != value[0]:
                raise DemoError("Malformed quoted API configuration in .env.")
            value = value[1:-1]
        else:
            value = value.partition(" #")[0].rstrip()
        values[key] = value

    token = values.get("ORCH_API_KEY", "")
    if len(token) < 16 or any(ord(char) < 33 or ord(char) > 126 for char in token):
        raise DemoError("Set a valid ORCH_API_KEY in .env, or generate local credentials.")
    try:
        port = int(values.get("API_PORT", "18080"))
        if not 1 <= port <= 65535:
            raise ValueError
    except ValueError:
        raise DemoError("API_PORT in .env must be an integer between 1 and 65535.") from None
    return token, port


class LocalAPI:
    def __init__(self, token: str, port: int):
        self.token = token
        self.origin = f"http://127.0.0.1:{port}"
        self.opener = urllib.request.build_opener(urllib.request.ProxyHandler({}), NoRedirects())

    def request(
        self,
        method: str,
        path: str,
        body: dict[str, Any] | None = None,
        idempotency_key: str | None = None,
        artifact: bool = False,
    ) -> Any:
        headers = {"Authorization": "Bearer " + self.token}
        data = None
        if body is not None:
            headers["Content-Type"] = "application/json"
            data = json.dumps(body, ensure_ascii=False).encode("utf-8")
        if method == "POST":
            headers["Idempotency-Key"] = idempotency_key or str(uuid.uuid4())
        request = urllib.request.Request(
            self.origin + path, data=data, headers=headers, method=method
        )
        limit = MAX_ARTIFACT_BYTES if artifact else MAX_JSON_BYTES
        try:
            with self.opener.open(request, timeout=15) as response:
                raw = response.read(limit + 1)
        except urllib.error.HTTPError as error:
            code = error.code
            error.close()
            messages = {
                400: "The API rejected the request format.",
                401: "Authentication failed; check that Docker Compose uses the same .env.",
                403: "The API denied this action.",
                404: "The requested run or resource was not found.",
                409: "The action conflicts with the current run state or idempotency key.",
                422: "The API rejected one or more input values.",
                429: "The run's model request budget is exhausted.",
            }
            message = messages.get(
                code,
                "The API is unavailable; inspect the local service status."
                if code >= 500
                else "The API returned an unexpected HTTP status.",
            )
            # Do not print server diagnostics, request headers, tokens, or URLs.
            raise DemoError(f"HTTP {code}: {message}") from None
        except (urllib.error.URLError, OSError, TimeoutError):
            raise DemoError(
                "Cannot reach the local API; start Docker Compose and check API_PORT."
            ) from None
        if len(raw) > limit:
            raise DemoError("The API response exceeds the supported size.")
        if artifact:
            return raw
        try:
            result = json.loads(raw)
        except (ValueError, UnicodeError):
            raise DemoError("The API returned invalid JSON.") from None
        if not isinstance(result, (dict, list)):
            raise DemoError("The API returned an unexpected response shape.")
        return result

    def show(self, result: Any) -> None:
        # Escape terminal controls and redact the local credential if a response
        # unexpectedly echoes it. Configuration itself is never printed.
        rendered = json.dumps(result, indent=2, ensure_ascii=True)
        print(rendered.replace(self.token, "[REDACTED]"))


def run_id(value: str) -> str:
    try:
        return str(uuid.UUID(value))
    except ValueError:
        raise argparse.ArgumentTypeError("run_id must be a UUID") from None


def key(value: str) -> str:
    if not 1 <= len(value) <= 128 or any(ord(char) < 33 or ord(char) > 126 for char in value):
        raise argparse.ArgumentTypeError(
            "idempotency key must contain 1..128 visible ASCII characters"
        )
    return value


def parser() -> argparse.ArgumentParser:
    cli = argparse.ArgumentParser(
        description="Operate the local orchestrator using credentials from .env.",
        epilog="Review a run with 'status' before explicitly approving its current proposal.",
    )
    commands = cli.add_subparsers(dest="command", required=True)
    start = commands.add_parser("start", help="Start a run; publication still requires approval.")
    start.add_argument("topic", help="Research topic, at most 2000 UTF-8 bytes.")
    start.add_argument("--max-model-requests", type=int, default=3, metavar="N")
    start.add_argument("--approval-timeout-seconds", type=int, default=86400, metavar="SECONDS")
    start.add_argument("--idempotency-key", type=key)

    descriptions = {
        "status": "Show the run and proposed content for review.",
        "events": "Show durable events in sequence order.",
        "approve": "Explicitly approve the current proposal after reviewing it.",
        "deny": "Explicitly deny the current proposal.",
        "cancel": "Request durable cancellation of the run.",
        "artifact": "Download the verified published Markdown.",
    }
    for name, description in descriptions.items():
        command = commands.add_parser(name, help=description)
        command.add_argument("run_id", type=run_id)
        if name in {"approve", "deny", "cancel"}:
            command.add_argument("--idempotency-key", type=key)
        if name == "artifact":
            command.add_argument(
                "--output",
                type=Path,
                help="Create this file instead of writing to stdout; never overwrite.",
            )
    return cli


def execute(api: LocalAPI, args: argparse.Namespace) -> None:
    if args.command == "start":
        topic = args.topic.strip()
        if not topic or "\x00" in topic or len(topic.encode("utf-8")) > 2000:
            raise DemoError(
                "Topic must contain 1..2000 UTF-8 bytes of text without NUL characters."
            )
        if not 1 <= args.max_model_requests <= 10:
            raise DemoError("--max-model-requests must be between 1 and 10.")
        if not 1 <= args.approval_timeout_seconds <= 604800:
            raise DemoError("--approval-timeout-seconds must be between 1 and 604800.")
        api.show(
            api.request(
                "POST",
                "/v1/runs",
                {
                    "topic": topic,
                    "max_model_requests": args.max_model_requests,
                    "approval_timeout_seconds": args.approval_timeout_seconds,
                },
                args.idempotency_key,
            )
        )
        return

    path = f"/v1/runs/{args.run_id}"
    if args.command == "status":
        api.show(api.request("GET", path))
    elif args.command == "events":
        api.show(api.request("GET", path + "/events"))
    elif args.command in {"approve", "deny"}:
        current = api.request("GET", path)
        proposal = current.get("approval") if isinstance(current, dict) else None
        if not isinstance(proposal, dict):
            raise DemoError(
                "This run has no publish proposal; inspect its status after the agent finishes."
            )
        operation = proposal.get("operation_id")
        digest = proposal.get("action_digest")
        try:
            valid_operation = isinstance(operation, str) and str(uuid.UUID(operation)) == operation
        except ValueError:
            valid_operation = False
        if (
            not valid_operation
            or not isinstance(digest, str)
            or not re.fullmatch(r"[0-9a-f]{64}", digest)
        ):
            raise DemoError("The API returned an invalid proposal binding.")
        api.show(
            api.request(
                "POST",
                path + "/approval",
                {
                    "approved": args.command == "approve",
                    "operation_id": operation,
                    "action_digest": digest,
                },
                args.idempotency_key,
            )
        )
    elif args.command == "cancel":
        api.show(api.request("POST", path + "/cancel", {}, args.idempotency_key))
    elif args.command == "artifact":
        content = api.request("GET", path + "/artifact", artifact=True)
        if args.output is not None:
            try:
                with args.output.open("xb") as destination:
                    destination.write(content)
            except FileExistsError:
                raise DemoError("Output file already exists; choose a new --output path.") from None
            except OSError:
                raise DemoError("Cannot write the artifact to the requested output file.") from None
        else:
            if api.token.encode("ascii") in content:
                raise DemoError(
                    "Refusing to print an artifact containing the local API credential."
                )
            sys.stdout.buffer.write(content)


def main() -> int:
    args = parser().parse_args()
    try:
        token, port = load_local_config()
        execute(LocalAPI(token, port), args)
    except DemoError as error:
        print(f"Error: {error}", file=sys.stderr)
        return 1
    except BrokenPipeError:
        return 1
    except KeyboardInterrupt:
        return 130
    except Exception:
        # Unexpected client/transport failures must not expose headers or response
        # fragments through a traceback. Known failures above have useful messages.
        print(
            "Error: The demo command failed; check local service status and inputs.",
            file=sys.stderr,
        )
        return 1
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
