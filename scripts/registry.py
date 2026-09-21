#!/usr/bin/env python3
"""Manage local MCP/A2A registrations without exposing development credentials."""

from __future__ import annotations

import argparse
import sys
import urllib.parse
import uuid

from demo import DemoError, LocalAPI, load_local_config

KINDS = {"mcp": "mcp-servers", "a2a": "a2a-agents"}


def registration_id(value: str) -> str:
    try:
        return str(uuid.UUID(value))
    except ValueError:
        raise argparse.ArgumentTypeError("registration_id must be a UUID") from None


def endpoint(value: str) -> str:
    try:
        url = urllib.parse.urlsplit(value)
        valid_port = url.port is None or 1 <= url.port <= 65535
        if (
            len(value) > 4096
            or url.scheme not in {"http", "https"}
            or not url.hostname
            or url.username is not None
            or url.password is not None
            or url.query
            or url.fragment
            or not valid_port
            or any(ord(char) < 33 or ord(char) > 126 for char in value)
        ):
            raise ValueError
    except ValueError:
        raise argparse.ArgumentTypeError(
            "endpoint must be an HTTP(S) URL without credentials, query, or fragment"
        ) from None
    return value


def page_limit(value: str) -> int:
    try:
        limit = int(value)
        if not 1 <= limit <= 128:
            raise ValueError
    except ValueError:
        raise argparse.ArgumentTypeError("limit must be between 1 and 128") from None
    return limit


def cursor(value: str) -> str:
    if not 1 <= len(value) <= 1024 or any(ord(char) < 33 or ord(char) > 126 for char in value):
        raise argparse.ArgumentTypeError("cursor must contain 1..1024 visible ASCII characters")
    return value


def parser() -> argparse.ArgumentParser:
    cli = argparse.ArgumentParser(
        description="Manage the local orchestrator capability registry using .env credentials.",
        epilog=(
            "Registration discovers metadata; it does not grant execution permission. "
            "Endpoints must be explicitly allowed by the API's egress policy."
        ),
    )
    commands = cli.add_subparsers(dest="command", required=True)

    register = commands.add_parser(
        "register", help="Register and discover an MCP server or A2A agent."
    )
    register.add_argument("kind", choices=KINDS)
    register.add_argument("name", help="Stable name within this registry kind.")
    register.add_argument(
        "endpoint", type=endpoint, help="MCP Streamable HTTP endpoint or exact A2A Agent Card URL."
    )
    register.add_argument(
        "--credential-ref",
        help="Secrets Manager reference for a bearer token; never a token value.",
    )
    register.add_argument("--tag", action="append", default=[], dest="tags")
    register.add_argument(
        "--protocol-version",
        choices=["2025-11-25", "2026-07-28"],
        help="Requested MCP protocol version; MCP only, otherwise the server default is used.",
    )

    listing = commands.add_parser("list", help="List registrations, including disabled entries.")
    listing.add_argument("kind", choices=KINDS, nargs="?")

    for command, description in {
        "get": "Show a registration and its discovered snapshot.",
        "refresh": "Refresh discovered metadata from the registered endpoint.",
        "enable": "Make a healthy registration discoverable again.",
        "disable": "Hide this registration from new discovery responses.",
    }.items():
        action = commands.add_parser(command, help=description)
        action.add_argument("kind", choices=KINDS)
        action.add_argument("registration_id", type=registration_id)

    discover = commands.add_parser("discover", help="Read the orchestrator's capability catalog.")
    discover.add_argument("--kind", choices=KINDS)
    discover.add_argument("--query", "-q", help="Search capability names and descriptions.")
    discover.add_argument("--tag", help="Filter by a registration or capability tag.")
    discover.add_argument("--cursor", type=cursor, help="Opaque next_cursor from a previous page.")
    discover.add_argument(
        "--limit", type=page_limit, help="Maximum capabilities in a page, 1..128."
    )
    return cli


def execute(api: LocalAPI, args: argparse.Namespace) -> None:
    if args.command == "discover":
        query = {
            key: value
            for key, value in {
                "kind": args.kind,
                "q": args.query,
                "tag": args.tag,
                "cursor": args.cursor,
                "limit": args.limit,
            }.items()
            if value is not None
        }
        suffix = "?" + urllib.parse.urlencode(query) if query else ""
        api.show(api.request("GET", "/v1/discovery" + suffix))
        return
    if args.command == "list" and args.kind is None:
        api.show({kind: api.request("GET", f"/v1/registry/{path}") for kind, path in KINDS.items()})
        return

    path = f"/v1/registry/{KINDS[args.kind]}"
    if args.command == "register":
        body = {"name": args.name, "endpoint": args.endpoint, "tags": args.tags}
        if args.credential_ref:
            body["credential_ref"] = args.credential_ref
        if args.protocol_version:
            if args.kind != "mcp":
                raise DemoError("--protocol-version is only supported for MCP registration.")
            body["protocol_version"] = args.protocol_version
        api.show(api.request("POST", path, body))
    elif args.command == "list":
        api.show(api.request("GET", path))
    else:
        path += "/" + args.registration_id
        if args.command == "get":
            api.show(api.request("GET", path))
        elif args.command == "refresh":
            api.show(api.request("POST", path + "/refresh", {}))
        else:
            api.show(api.request("PATCH", path, {"enabled": args.command == "enable"}))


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
        print(
            "Error: The registry command failed; check local service status and inputs.",
            file=sys.stderr,
        )
        return 1
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
