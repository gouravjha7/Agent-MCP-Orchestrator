#!/usr/bin/env python3
"""Propose an approved MCP/A2A invocation using the shared capability catalog."""
from __future__ import annotations

import argparse
import json
import sys
from urllib.parse import urlencode

from demo import DemoError, LocalAPI, load_local_config


def find_capability(api: LocalAPI, qualified_name: str) -> dict:
    cursor = None
    for _ in range(128):
        filters = {"limit": "128"}
        if cursor:
            filters["cursor"] = cursor
        catalog = api.request("GET", "/v1/discovery?" + urlencode(filters))
        for entry in catalog["entries"]:
            if entry["qualified_name"] == qualified_name:
                return entry
        cursor = catalog.get("next_cursor")
        if not cursor:
            break
    raise DemoError("Capability not found in the current healthy discovery catalog.")


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("qualified_name", help="For example mcp/n8n-tools/research_summary")
    inputs = parser.add_mutually_exclusive_group(required=True)
    inputs.add_argument("--topic")
    inputs.add_argument("--arguments", help='Tool arguments as a JSON object, e.g. \'{"query": "embedded finance", "country": "india"}\'')
    parser.add_argument("--approval-timeout", type=int, default=86400)
    parser.add_argument("--idempotency-key")
    args = parser.parse_args()
    if args.arguments is not None:
        try:
            arguments = json.loads(args.arguments)
        except json.JSONDecodeError:
            parser.error("--arguments must be valid JSON")
        if not isinstance(arguments, dict):
            parser.error("--arguments must be a JSON object")
    else:
        arguments = {"topic": args.topic}
    try:
        api = LocalAPI(*load_local_config())
        entry = find_capability(api, args.qualified_name)
        result = api.request("POST", "/v1/capability-runs", {
            "registration_id": entry["registration_id"],
            "capability_id": entry["capability_id"],
            "snapshot_digest": entry["snapshot_digest"],
            "arguments": arguments,
            "approval_timeout_seconds": args.approval_timeout,
        }, idempotency_key=args.idempotency_key)
        print(json.dumps(result, indent=2))
        print("Review with scripts/demo.py status RUN_ID, then use approve or deny.")
        return 0
    except DemoError as error:
        print(str(error), file=sys.stderr)
        return 1


if __name__ == "__main__":
    raise SystemExit(main())
