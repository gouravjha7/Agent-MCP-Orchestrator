#!/usr/bin/env python3
"""Verify real n8n MCP execution and A2A delegation through the local stack."""
from __future__ import annotations

import argparse
from concurrent.futures import ThreadPoolExecutor
import json
import subprocess
import time
import uuid

from races import compose, stopped_worker
from smoke import ROOT, decide, request, wait_ready, wait_state

CHECKS = []


def check(label):
    CHECKS.append(label)
    print('PASS:', label, flush=True)


def verify_deterministic_release():
    # A schema snapshot cannot reveal edited workflow internals. Verify both
    # published and draft nodes before a test that promises no paid/effectful work.
    probe = """const fs=require('fs'),cp=require('child_process'),assert=require('assert');
process.umask(0o077);const dir=fs.mkdtempSync('/tmp/n8n-release-check-');
try{
 const expected=JSON.parse(fs.readFileSync('/opt/orchestrator/workflows/research-v1.json'));
 for(const published of [false,true]){
  const file=dir+'/workflows.json';const args=['export:workflow','--all','--output='+file];if(published)args.push('--published');
  const p=cp.spawnSync('n8n',args,{encoding:'utf8'});assert.equal(p.status,0,'Cannot inspect deployed n8n workflow release');
  const actual=JSON.parse(fs.readFileSync(file));
  for(const e of expected){const a=actual.find(x=>x.id===e.id);assert(a,'Demo workflow missing');
   const nodes=value=>value.map(original=>{const node=JSON.parse(JSON.stringify(original));delete node.position;
    // The editor omits this native node's documented default when saving.
    if(node.type==='@n8n/n8n-nodes-langchain.toolWorkflow'&&node.typeVersion===2&&node.parameters.source===undefined)node.parameters.source='database';
    if(node.type==='n8n-nodes-base.webhook'&&node.typeVersion===2&&node.parameters.responseData===undefined)node.parameters.responseData='firstEntryJson';
    return node});
   assert.deepStrictEqual(nodes(a.nodes),nodes(e.nodes),'Demo workflow changed; smoke test refuses to execute it');
   assert.deepStrictEqual(a.connections,e.connections,'Demo workflow changed; smoke test refuses to execute it');
   const settings=value=>{const settings={...value};if(settings.executionTimeout===undefined)settings.executionTimeout=Number(process.env.EXECUTIONS_TIMEOUT);
    if(settings.binaryMode==='separate')delete settings.binaryMode;return settings};
   assert.deepStrictEqual(settings(a.settings),settings(e.settings),'Demo workflow changed; smoke test refuses to execute it');
  }
 }
 console.log('Verified deterministic release v1');
}finally{fs.rmSync(dir,{recursive:true,force:true})}
"""
    assert compose('exec', '-T', 'n8n', 'node', '-e', probe) == 'Verified deterministic release v1'


def body_for(entry, topic='n8n local integration', timeout=180):
    return {
        'registration_id': entry['registration_id'],
        'capability_id': entry['capability_id'],
        'snapshot_digest': entry['snapshot_digest'],
        'arguments': {'topic': topic},
        'approval_timeout_seconds': timeout,
    }


def start(entry, topic='n8n local integration', timeout=180):
    body = body_for(entry, topic, timeout)
    key = str(uuid.uuid4())
    admitted = request('POST', '/v1/capability-runs', body, key, expected=202)
    return admitted['run_id'], key, body


def events(run_id):
    return request('GET', f'/v1/runs/{run_id}/events')


def no_dispatch(run_id):
    assert not any(e['type'] in {'capability.dispatch_intent', 'capability.completed'} for e in events(run_id))
    state = request('GET', f'/v1/runs/{run_id}')
    assert not state['capability']['outcome']
    assert state['model_requests'] == 0


def result_data(run):
    result = run['capability']['result']
    if run['capability']['kind'] == 'mcp':
        assert not result.get('isError', False)
        texts = [item['text'] for item in result['content'] if item.get('type') == 'text']
        assert len(texts) == 1
        return json.loads(texts[0])
    assert result['kind'] == 'task' and result['status']['state'] == 'completed'
    parts = result['artifacts'][0]['parts']
    assert len(parts) == 1 and parts[0]['kind'] == 'data'
    return parts[0]['data']


def assert_result(run, topic):
    assert run['capability']['outcome'] == 'SUCCEEDED'
    data = result_data(run)
    assert data['source'] == 'n8n' and data['mode'] == 'deterministic'
    assert data['topic'] == topic and data['operation_id'] == run['capability']['operation_id']
    assert 'does not perform web research' in data['summary']
    assert run['model_requests'] == 0


def gateway(method, params, authenticated=True):
    # Only the fixed local gateway is contacted. The bearer is read inside its
    # container and never appears in subprocess arguments, logs, or reports.
    probe = """import json,os,sys,urllib.request,urllib.error
body=json.loads(sys.argv[1]); headers={'Content-Type':'application/json'}
if sys.argv[2]=='yes':headers['Authorization']='Bearer '+os.environ['A2A_GATEWAY_TOKEN']
req=urllib.request.Request('http://127.0.0.1:8095/a2a',data=json.dumps(body).encode(),headers=headers,method='POST')
try:
 with urllib.request.urlopen(req,timeout=35) as r: status,raw=r.status,r.read(98305)
except urllib.error.HTTPError as e: status,raw=e.code,e.read(98305)
assert len(raw)<=98304
print(json.dumps({'status':status,'body':json.loads(raw)}))
"""
    raw = compose('exec', '-T', 'n8n-a2a', 'python', '-c', probe,
                  json.dumps({'jsonrpc': '2.0', 'id': 'smoke', 'method': method, 'params': params}),
                  'yes' if authenticated else 'no')
    response = json.loads(raw)
    assert response['status'] == (200 if authenticated else 401)
    return response['body']


def direct_a2a():
    operation = 'smoke-' + str(uuid.uuid4())
    message = {
        'role': 'user', 'messageId': operation,
        'parts': [{'kind': 'data', 'data': {'topic': 'Direct A2A replay verification', 'operation_id': operation}}],
    }
    gateway('message/send', {'message': message}, authenticated=False)
    first = gateway('message/send', {'message': message})['result']
    assert first['status']['state'] == 'completed'
    duplicate = gateway('message/send', {'message': message})['result']
    assert duplicate == first
    saved = gateway('tasks/get', {'id': first['id']})['result']
    assert saved == first
    changed = json.loads(json.dumps(message))
    changed['parts'][0]['data']['topic'] = 'Conflicting replay'
    assert gateway('message/send', {'message': changed})['error']['code'] == -32602
    assert gateway('tasks/cancel', {'id': first['id']})['error']['code'] == -32002
    return first


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--recovery', action='store_true', help='Also restart local services and fence a disabled registration before dispatch.')
    args = parser.parse_args()
    wait_ready()
    verify_deterministic_release()
    check('deployed n8n drafts and published workflows match the deterministic release fixtures')
    subprocess.run(['python3', str(ROOT / 'scripts/n8n-setup.py')], cwd=ROOT, check=True)
    catalog = request('GET', '/v1/discovery?tag=release-v1')['entries']
    entries = {}
    for kind, name, capability in [('mcp', 'n8n-tools-v1', 'research_summary'), ('a2a', 'n8n-research-v1', 'research')]:
        matches = [entry for entry in catalog if entry['kind'] == kind and entry['name'] == name and entry['capability_id'] == capability]
        assert len(matches) == 1
        entries[kind] = matches[0]
    check('real native n8n MCP tool and A2A gateway skill register and appear in shared discovery')

    request('POST', '/v1/capability-runs', body_for(entries['mcp']), str(uuid.uuid4()), auth=False, expected=401)
    invalid = body_for(entries['mcp'])
    invalid['unexpected'] = True
    request('POST', '/v1/capability-runs', invalid, str(uuid.uuid4()), expected=400)
    invalid = body_for(entries['mcp'])
    invalid['arguments'] = {'topic': 42}
    request('POST', '/v1/capability-runs', invalid, str(uuid.uuid4()), expected=422)
    invalid['arguments'] = {'topic': 'valid', 'operation_id': 'caller-forged'}
    request('POST', '/v1/capability-runs', invalid, str(uuid.uuid4()), expected=422)
    invalid = body_for(entries['mcp'])
    invalid['snapshot_digest'] = '0' * 64
    request('POST', '/v1/capability-runs', invalid, str(uuid.uuid4()), expected=409)
    check('execution authenticates, validates discovered tool inputs, allocates operation IDs, and pins metadata')

    key = str(uuid.uuid4())
    body = body_for(entries['mcp'], 'Concurrent n8n admission')
    with ThreadPoolExecutor(max_workers=8) as pool:
        admitted = list(pool.map(lambda _: request('POST', '/v1/capability-runs', body, key, expected=202), range(8)))
    identities = {item['run_id'] for item in admitted}
    assert len(identities) == 1
    mcp_id = next(iter(identities))
    request('POST', '/v1/capability-runs', {**body, 'arguments': {'topic': 'changed'}}, key, expected=409)
    pending = wait_state(mcp_id, 'WAITING_APPROVAL')
    time.sleep(1)
    no_dispatch(mcp_id)
    approved_input = json.loads(pending['approval']['content'])
    assert approved_input['arguments']['operation_id'] == pending['capability']['operation_id']
    assert approved_input['snapshot_digest'] == entries['mcp']['snapshot_digest']
    decide(mcp_id, pending, digest='0' * 64, expected=409)
    check('eight simultaneous starts share one durable run and remote execution waits for exact-action approval')

    if args.recovery:
        compose('kill', '--signal', 'SIGKILL', 'worker')
        compose('up', '-d', '--no-deps', '--wait', '--wait-timeout', '180', 'worker')
        restored = wait_state(mcp_id, 'WAITING_APPROVAL')
        assert restored['approval']['action_digest'] == pending['approval']['action_digest']
        no_dispatch(mcp_id)
        check('Temporal worker crash preserves the pending capability approval without dispatch')

    decide(mcp_id, pending)
    decide(mcp_id, pending)
    mcp_run = wait_state(mcp_id, 'SUCCEEDED')
    assert_result(mcp_run, body['arguments']['topic'])
    assert sum(e['type'] == 'capability.dispatch_intent' for e in events(mcp_id)) == 1
    assert sum(e['type'] == 'capability.completed' for e in events(mcp_id)) == 1
    assert request('POST', '/v1/capability-runs', body, key, expected=202)['run_id'] == mcp_id
    check('Go and Temporal invoke the real n8n MCP tool through Rust and preserve one completion receipt')

    a2a_id, _, a2a_body = start(entries['a2a'], 'Delegated n8n research')
    a2a_pending = wait_state(a2a_id, 'WAITING_APPROVAL')
    no_dispatch(a2a_id)
    decide(a2a_id, a2a_pending)
    a2a_run = wait_state(a2a_id, 'SUCCEEDED')
    assert_result(a2a_run, a2a_body['arguments']['topic'])
    task_id = a2a_run['capability']['result']['id']
    assert gateway('tasks/get', {'id': task_id})['result'] == a2a_run['capability']['result']
    check('approved A2A delegation runs the actual authenticated n8n webhook and persists its task artifact')

    for kind in ('mcp', 'a2a'):
        denied_id, _, _ = start(entries[kind], 'Denied n8n dispatch')
        denied = wait_state(denied_id, 'WAITING_APPROVAL')
        decide(denied_id, denied, approved=False)
        wait_state(denied_id, 'FAILED')
        no_dispatch(denied_id)
        cancelled_id, _, _ = start(entries[kind], 'Cancelled n8n dispatch')
        wait_state(cancelled_id, 'WAITING_APPROVAL')
        request('POST', f'/v1/runs/{cancelled_id}/cancel', {}, str(uuid.uuid4()), expected=202)
        cancelled = wait_state(cancelled_id, 'CANCELLED')
        decide(cancelled_id, cancelled, expected=409)
        no_dispatch(cancelled_id)
    check('approval denial and cancellation prevent both MCP calls and A2A task dispatch')

    expired_id, _, _ = start(entries['mcp'], 'Expired n8n proposal', timeout=2)
    wait_state(expired_id, 'TIMED_OUT')
    no_dispatch(expired_id)
    check('durable approval expiry prevents remote invocation')

    direct_task = direct_a2a()
    check('A2A authentication, duplicate message/result reuse, conflicting replay, and task lookup are enforced')

    if args.recovery:
        resource = '/v1/registry/mcp-servers/' + entries['mcp']['registration_id']
        try:
            with stopped_worker():
                fenced_id, _, _ = start(entries['mcp'], 'Registration disabled before dispatch')
                fenced_pending = wait_state(fenced_id, 'WAITING_APPROVAL')
                decide(fenced_id, fenced_pending)
                request('PATCH', resource, {'enabled': False})
            wait_state(fenced_id, 'FAILED')
            no_dispatch(fenced_id)
        finally:
            request('PATCH', resource, {'enabled': True})
            request('POST', resource + '/refresh', {})
        check('disabling a registration after approval fences dispatch when the worker resumes')

        compose('restart', 'api', 'n8n-a2a', 'n8n')
        wait_ready()
        compose('up', '-d', '--no-deps', '--wait', '--wait-timeout', '120', 'api', 'n8n-a2a', 'n8n')
        for run_id, original in [(mcp_id, mcp_run), (a2a_id, a2a_run)]:
            restored = request('GET', f'/v1/runs/{run_id}')
            assert restored['capability'] == original['capability'] and restored['status'] == 'SUCCEEDED'
        assert gateway('tasks/get', {'id': direct_task['id']})['result'] == direct_task
        assert gateway('tasks/get', {'id': task_id})['result'] == a2a_run['capability']['result']
        check('MCP receipts and A2A tasks/results survive API, gateway, and n8n restart')

    report = {
        'checked_at': time.strftime('%Y-%m-%dT%H:%M:%SZ', time.gmtime()),
        'checks': CHECKS, 'successful_run_ids': {'mcp': mcp_id, 'a2a': a2a_id},
        'a2a_task_ids': [task_id, direct_task['id']], 'recovery_tested': args.recovery,
        'n8n_version': '2.39.10', 'mcp_protocol': '2025-11-25', 'a2a_protocol': '0.3.0',
        'real_aws_used': False, 'live_models_used': False,
    }
    (ROOT / '.local').mkdir(exist_ok=True)
    (ROOT / '.local/n8n-smoke-result.json').write_text(json.dumps(report, indent=2) + '\n')
    print(f'Completed {len(CHECKS)} n8n integration checks; report saved in .local/n8n-smoke-result.json')


if __name__ == '__main__':
    main()
