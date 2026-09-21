#!/usr/bin/env python3
"""Exercise the real local stack; no real AWS or model-provider calls."""
import argparse
import hashlib
import json
from pathlib import Path
import subprocess
import time
import urllib.error
import urllib.request
import uuid

ROOT = Path(__file__).resolve().parents[1]
ENV = dict(line.split('=', 1) for line in (ROOT / '.env').read_text().splitlines() if line and not line.startswith('#'))
BASE = 'http://127.0.0.1:' + ENV.get('API_PORT', '18080')
CHECKS = []

def require_deterministic_agent():
    if ENV.get('MODEL_MODE', 'deterministic') != 'deterministic':
        raise SystemExit('Tests require MODEL_MODE=deterministic to avoid paid provider calls.')
    # Compose interpolation can be overridden by the shell; a stale container
    # can also differ from .env. Inspect only this non-secret runtime setting.
    result = subprocess.run(
        ['docker', 'compose', 'exec', '-T', 'agent', 'python', '-c',
         "import os; print(os.environ.get('MODEL_MODE', 'deterministic'))"],
        cwd=ROOT, capture_output=True, text=True, timeout=20, check=False)
    if result.returncode != 0 or result.stdout.strip() != 'deterministic':
        raise SystemExit('Tests require a running agent configured in deterministic mode.')

def request(method, path, body=None, key=None, auth=True, expected=200):
    headers = {}
    if auth:
        headers['Authorization'] = 'Bearer ' + ENV['ORCH_API_KEY']
    if key:
        headers['Idempotency-Key'] = key
    payload = None
    if body is not None:
        payload = json.dumps(body).encode()
        headers['Content-Type'] = 'application/json'
    req = urllib.request.Request(BASE + path, data=payload, headers=headers, method=method)
    try:
        with urllib.request.urlopen(req, timeout=15) as response:
            status, raw = response.status, response.read()
    except urllib.error.HTTPError as error:
        status, raw = error.code, error.read()
    assert status == expected, f'{method} {path}: expected {expected}, got {status}: {raw[:300]!r}'
    try:
        return json.loads(raw)
    except json.JSONDecodeError:
        return raw

def check(name):
    CHECKS.append(name)
    print('PASS:', name, flush=True)

def wait_ready(timeout=180):
    deadline = time.monotonic() + timeout
    while time.monotonic() < deadline:
        try:
            request('GET', '/readyz', auth=False)
            return
        except (OSError, AssertionError):
            time.sleep(1)
    raise AssertionError('API did not become ready')

def create(topic='Local durable orchestration demonstration', **limits):
    key = str(uuid.uuid4())
    body = {'topic': topic, **limits}
    result = request('POST', '/v1/runs', body, key, expected=202)
    return result['run_id'], key, body

def wait_state(run_id, state, timeout=120):
    deadline = time.monotonic() + timeout
    last = None
    while time.monotonic() < deadline:
        last = request('GET', '/v1/runs/' + run_id)
        if last['status'] == state:
            return last
        if last['status'] in {'FAILED', 'CANCELLED', 'TIMED_OUT', 'SUCCEEDED'}:
            raise AssertionError(f'Expected {state}, got {last["status"]}: {last.get("error", "")}')
        time.sleep(.5)
    raise AssertionError(f'Run did not reach {state}; last status {last and last["status"]}')

def decide(run_id, run, approved=True, expected=202, digest=None):
    proposal = run['approval']
    return request('POST', f'/v1/runs/{run_id}/approval', {
        'approved': approved, 'operation_id': proposal['operation_id'],
        'action_digest': digest or proposal['action_digest']}, str(uuid.uuid4()), expected=expected)

def main():
    parser = argparse.ArgumentParser()
    parser.add_argument('--recovery', action='store_true', help='Crash and restart the local Go worker while approval is pending.')
    args = parser.parse_args()
    require_deterministic_agent()
    wait_ready()
    request('GET', '/v1/runs/unknown', auth=False, expected=401)
    request('POST', '/internal/model-turns/reserve', {}, expected=401)
    request('POST', '/v1/runs', {'topic':'x','tenant_id':'forged'}, str(uuid.uuid4()), expected=400)
    check('public authentication, internal identity separation, and strict input validation')

    run_id, key, body = create()
    assert request('POST', '/v1/runs', body, key, expected=202)['run_id'] == run_id
    request('POST', '/v1/runs', {'topic':'changed'}, key, expected=409)
    check('idempotent admission and conflicting request rejection')
    pending = wait_state(run_id, 'WAITING_APPROVAL')
    assert pending['model_requests'] == 1
    request('GET', f'/v1/runs/{run_id}/artifact', expected=409)
    decide(run_id, pending, digest='0' * 64, expected=409)
    check('Go to Python typed activity, one model reservation, exact-action approval gate')

    if args.recovery:
        subprocess.run(['docker','compose','kill','--signal','SIGKILL','worker'], cwd=ROOT, check=True)
        subprocess.run(['docker','compose','up','-d','--wait','--wait-timeout','180','worker'], cwd=ROOT, check=True)
        recovered = wait_state(run_id, 'WAITING_APPROVAL')
        assert recovered['approval']['action_digest'] == pending['approval']['action_digest']
        assert recovered['model_requests'] == 1
        check('worker crash recovery preserves approval and committed model result')

    decide(run_id, pending)
    decide(run_id, pending)
    decide(run_id, pending, approved=False, expected=409)
    finished = wait_state(run_id, 'SUCCEEDED')
    content = request('GET', f'/v1/runs/{run_id}/artifact')
    assert hashlib.sha256(content).hexdigest() == pending['approval']['content_sha256']
    assert finished['artifact_key'].endswith('/report.md')
    assert finished['model_requests'] == 1
    check('duplicate approval safety, Go to Rust gRPC, approved S3 PUT, verified artifact receipt')

    events = request('GET', f'/v1/runs/{run_id}/events')
    assert [e['sequence'] for e in events] == list(range(1, len(events) + 1))
    assert sum(e['type'] == 'tool.succeeded' for e in events) == 1
    check('durable ordered domain events and one logical publish completion')

    cancelled, _, _ = create('Cancelled workflow')
    wait_state(cancelled, 'WAITING_APPROVAL')
    request('POST', f'/v1/runs/{cancelled}/cancel', {}, str(uuid.uuid4()), expected=202)
    cancelled_run = wait_state(cancelled, 'CANCELLED')
    decide(cancelled, cancelled_run, expected=409)
    request('GET', f'/v1/runs/{cancelled}/artifact', expected=409)
    check('durable cancellation prevents approval and publication')

    denied, _, _ = create('Rejected workflow')
    denied_run = wait_state(denied, 'WAITING_APPROVAL')
    decide(denied, denied_run, approved=False)
    wait_state(denied, 'FAILED')
    request('GET', f'/v1/runs/{denied}/artifact', expected=409)
    check('approval denial terminates without publishing')

    expired, _, _ = create('Expired approval workflow', approval_timeout_seconds=2)
    wait_state(expired, 'TIMED_OUT')
    request('GET', f'/v1/runs/{expired}/artifact', expected=409)
    check('durable approval timeout prevents publication')

    # Inspect emulated SQS using the bootstrap image and its local-only SDK endpoints.
    probe = """import boto3,json
q=boto3.client('sqs',endpoint_url='http://aws:5000',region_name='us-east-1',aws_access_key_id='test',aws_secret_access_key='test')
url=q.get_queue_url(QueueName='orchestrator-events')['QueueUrl']
r=q.receive_message(QueueUrl=url,MaxNumberOfMessages=10,WaitTimeSeconds=2)
assert r.get('Messages'),'No durable event reached emulated SQS'
assert all('event_id' in json.loads(m['Body']) for m in r['Messages'])
print('SQS event delivery verified')
"""
    subprocess.run(['docker','compose','run','--rm','--no-deps','--entrypoint','python','aws-init','-c',probe], cwd=ROOT, check=True)
    check('AWS SDK event outbox delivery to emulated SQS')

    report = {'checked_at':time.strftime('%Y-%m-%dT%H:%M:%SZ',time.gmtime()), 'checks':CHECKS,
              'successful_run_id':run_id,'artifact_sha256':hashlib.sha256(content).hexdigest(),
              'recovery_tested':args.recovery,'model_mode':'deterministic','real_aws_used':False}
    (ROOT / '.local').mkdir(exist_ok=True)
    (ROOT / '.local/smoke-result.json').write_text(json.dumps(report,indent=2)+'\n')
    print(f'Completed {len(CHECKS)} integration checks; report saved in .local/smoke-result.json')

if __name__ == '__main__':
    main()
