#!/usr/bin/env python3
"""Create local-only credentials without printing or overwriting them."""
import os
from pathlib import Path
import secrets

root = Path(__file__).resolve().parents[1]
path = root / '.env'
if path.exists():
    current = path.read_text()
    keys = {line.split('=', 1)[0].strip() for line in current.splitlines() if '=' in line and not line.startswith('#')}
    additions = ''
    if 'DISCOVERY_TOKEN' not in keys:
        additions += 'DISCOVERY_TOKEN=' + secrets.token_hex(24) + '\n'
    if 'REGISTRY_ALLOWED_ORIGINS' not in keys:
        additions += 'REGISTRY_ALLOWED_ORIGINS=http://fixture-mcp:8090,http://fixture-a2a:8090\n'
    if additions:
        with path.open('a') as file:
            file.write(('\n' if current and not current.endswith('\n') else '') + additions)
        path.chmod(0o600)
        print('Added missing registry settings; existing credentials preserved.')
    else:
        print('.env already exists; existing credentials preserved.')
else:
    keys = ['ORCH_API_KEY', 'CONTROL_TOKEN', 'EXECUTOR_CONTROL_TOKEN', 'EXECUTOR_TOKEN',
            'POSTGRES_PASSWORD', 'TEMPORAL_POSTGRES_PASSWORD', 'S3_SECRET_KEY', 'DISCOVERY_TOKEN']
    content = '# Local development only. Do not commit.\n'
    content += ''.join(f'{key}={secrets.token_hex(24)}\n' for key in keys)
    content += 'S3_ACCESS_KEY=orchestrator-local\nMODEL_MODE=deterministic\nMODEL_NAME=\nOPENAI_API_KEY=\nAPI_PORT=18080\nTEMPORAL_UI_PORT=8088\n'
    content += 'REGISTRY_ALLOWED_ORIGINS=http://fixture-mcp:8090,http://fixture-a2a:8090\n'
    fd = os.open(str(path), os.O_CREAT | os.O_EXCL | os.O_WRONLY, 0o600)
    with os.fdopen(fd, 'w') as file:
        file.write(content)
    print('Created .env with local development credentials (mode 0600).')
