#!/usr/bin/env python3
"""Create local-only credentials without printing or overwriting them."""
import os
from pathlib import Path
import secrets

root = Path(__file__).resolve().parents[1]
path = root / '.env'
secret_keys = ['ORCH_API_KEY', 'CONTROL_TOKEN', 'EXECUTOR_CONTROL_TOKEN', 'EXECUTOR_TOKEN',
               'POSTGRES_PASSWORD', 'TEMPORAL_POSTGRES_PASSWORD', 'S3_SECRET_KEY', 'DISCOVERY_TOKEN',
               'N8N_POSTGRES_PASSWORD', 'N8N_ENCRYPTION_KEY', 'N8N_MCP_TOKEN', 'N8N_WEBHOOK_TOKEN',
               'A2A_GATEWAY_TOKEN', 'A2A_CONTROL_TOKEN']
required_origins = ['http://fixture-mcp:8090', 'http://fixture-a2a:8090',
                    'http://n8n:5678', 'http://n8n-a2a:8095', 'http://n8n-bedrock-a2a:8095']
if path.exists():
    current = path.read_text()
    keys = {line.split('=', 1)[0].strip() for line in current.splitlines() if '=' in line and not line.startswith('#')}
    additions = ''.join(f'{key}={secrets.token_hex(24)}\n' for key in secret_keys if key not in keys)
    if 'REGISTRY_ALLOWED_ORIGINS' not in keys:
        additions += 'REGISTRY_ALLOWED_ORIGINS=' + ','.join(required_origins) + '\n'
    lines = current.splitlines(keepends=True)
    origins_updated = False
    for index, line in enumerate(lines):
        if line.startswith('REGISTRY_ALLOWED_ORIGINS='):
            origins = line.split('=', 1)[1].strip().strip('\"\'').split(',')
            missing = [origin for origin in required_origins if origin not in origins]
            if missing:
                lines[index] = 'REGISTRY_ALLOWED_ORIGINS=' + ','.join(origins + missing) + '\n'
                origins_updated = True
    if additions or origins_updated:
        current = ''.join(lines)
        path.write_text(current + ('\n' if current and not current.endswith('\n') else '') + additions)
        path.chmod(0o600)
        print('Added missing local integration settings; existing credentials and custom origins preserved.')
    else:
        print('.env already exists; existing credentials preserved.')
else:
    content = '# Local development only. Do not commit.\n'
    content += ''.join(f'{key}={secrets.token_hex(24)}\n' for key in secret_keys)
    content += 'S3_ACCESS_KEY=orchestrator-local\nMODEL_MODE=deterministic\nMODEL_NAME=\nOPENAI_API_KEY=\nAPI_PORT=18080\nTEMPORAL_UI_PORT=8088\n'
    content += 'N8N_PORT=5678\nREGISTRY_ALLOWED_ORIGINS=' + ','.join(required_origins) + '\n'
    fd = os.open(str(path), os.O_CREAT | os.O_EXCL | os.O_WRONLY, 0o600)
    with os.fdopen(fd, 'w') as file:
        file.write(content)
    print('Created .env with local development credentials (mode 0600).')
