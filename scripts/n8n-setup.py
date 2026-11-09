#!/usr/bin/env python3
"""Register the local n8n release after Compose startup; never emit credentials."""
from __future__ import annotations

import json
import sys

from demo import ROOT, DemoError, LocalAPI, load_local_config


def main() -> int:
    token, port = load_local_config()
    api = LocalAPI(token, port)
    records = {}
    env = (ROOT / '.env').read_text().splitlines()
    fintech = any(line.startswith('TAVILY_API_KEY=') and line.split('=', 1)[1].strip() for line in env)
    registrations = [
        ('mcp', 'mcp', 'mcp-servers', {
            'name': 'n8n-tools-v1',
            'endpoint': 'http://n8n:5678/mcp/orchestrator-tools-v1',
            'credential_ref': 'orchestrator/registry/n8n-mcp',
            'protocol_version': '2025-11-25',
            'tags': ['n8n', 'deterministic', 'release-v1'],
        }),
        ('a2a', 'a2a', 'a2a-agents', {
            'name': 'n8n-research-v1',
            'endpoint': 'http://n8n-a2a:8095/.well-known/agent-card.json',
            'credential_ref': 'orchestrator/registry/n8n-a2a',
            'tags': ['n8n', 'deterministic', 'release-v1'],
        }),
        ('a2a-bedrock', 'a2a', 'a2a-agents', {
            'name': 'n8n-bedrock-research-v1',
            'endpoint': 'http://n8n-bedrock-a2a:8095/.well-known/agent-card.json',
            'credential_ref': 'orchestrator/registry/n8n-a2a',
            'tags': ['n8n', 'bedrock', 'bedrock-v1'],
        }),
    ]
    if fintech:
        registrations.append(('mcp-fintech', 'mcp', 'mcp-servers', {
            'name': 'n8n-fintech-v2',
            'endpoint': 'http://n8n:5678/mcp/orchestrator-fintech-v2',
            'credential_ref': 'orchestrator/registry/n8n-mcp',
            'protocol_version': '2025-11-25',
            'tags': ['n8n', 'fintech', 'tavily', 'signals'],
        }))
    for key, kind, resource, body in registrations:
        registration = api.request('POST', f'/v1/registry/{resource}', body)
        if not registration.get('enabled', False):
            raise DemoError(f'{kind} registration is disabled; explicitly enable it using registry.py.')
        registration = api.request('POST', f'/v1/registry/{resource}/{registration["registration_id"]}/refresh', {})
        if registration.get('status') != 'READY':
            raise DemoError(f'{kind} metadata discovery failed; inspect service health and registry events.')
        records[key] = {
            'registration_id': registration['registration_id'],
            'name': body['name'],
            'endpoint': body['endpoint'],
            'snapshot_digest': registration['snapshot_digest'],
        }
    directory = ROOT / '.local'
    directory.mkdir(mode=0o700, exist_ok=True)
    (directory / 'n8n-registrations.json').write_text(json.dumps(records, indent=2) + '\n')
    print('n8n MCP tools and A2A research agents (deterministic and Bedrock) registered and discoverable.')
    print('Fintech signal-fetch MCP tools registered.' if fintech else 'Fintech MCP tools skipped: set TAVILY_API_KEY in .env to enable them.')
    print('Registration IDs saved to .local/n8n-registrations.json (no credentials).')
    return 0


if __name__ == '__main__':
    try:
        raise SystemExit(main())
    except DemoError as error:
        print(f'Error: {error}', file=sys.stderr)
        raise SystemExit(1) from None
    except (KeyError, OSError, ValueError):
        print('Error: Unexpected setup response or local output failure.', file=sys.stderr)
        raise SystemExit(1) from None
