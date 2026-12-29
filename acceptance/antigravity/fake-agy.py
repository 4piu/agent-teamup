#!/usr/bin/env python3
"""Native-shaped model-free agy; Teamup replies use the supplied real connector."""
import fcntl
import json
import os
from pathlib import Path
import re
import subprocess
import sys
import threading
import time
import uuid

root = Path(__file__).resolve().parent
lock = threading.Lock()
permissions = {}
children = []
active = {}
connection_ready = {}


def record(event, **fields):
    with (root / 'fake-events.jsonl').open('a') as out:
        out.write(json.dumps(dict(event=event, at=time.time(), pid=os.getpid(), **fields)) + '\n')


def sessions(change=None):
    with (root / 'sessions.lock').open('a') as guard:
        fcntl.flock(guard, fcntl.LOCK_EX)
        path = root / 'sessions.json'
        values = json.loads(path.read_text()) if path.exists() else {}
        if change:
            change(values)
            path.write_text(json.dumps(values))
        return values


def emit(value):
    with lock:
        print(json.dumps(dict(jsonrpc='2.0', **value)), flush=True)


def update(sid, body):
    emit(dict(method='session/update', params=dict(sessionId=sid, update=body)))


def model_lines():
    path = root / 'native-models.tsv'
    return path.read_text().strip() if path.exists() else 'gemini-3.8-flash-low\tGemini 3.8 Flash (Low)\ngemini-3.8-flash-medium\tGemini 3.8 Flash (Medium)'


def catalog(sid):
    model = sessions()[sid]['model']
    return dict(models=dict(currentModelId=model, availableModels=[dict(modelId=m, name=m) for m in [line.split('\t')[0] for line in model_lines().splitlines()]]),
                modes=dict(currentModeId='auto', availableModes=[dict(id='auto', name='Auto')]), configOptions=[])


class MCP:
    def __init__(self, server):
        env = {k: v for k, v in os.environ.items() if not k.startswith('TEAMUP_MANAGED_')}
        env.update({item['name']: item['value'] for item in server['env']})
        self.process = subprocess.Popen([server['command'], *server['args']], env=env,
                                        stdin=subprocess.PIPE, stdout=subprocess.PIPE, text=True)
        children.append(self.process)
        self.serial = 0
        self.call('initialize', dict(protocolVersion='2024-11-05', capabilities={}, clientInfo=dict(name='antigravity fake agy', version='1')))
        self.write(dict(method='notifications/initialized'))
        listed = self.call('tools/list', {})
        names = [tool['name'] for tool in listed['tools']]
        assert 'send' in names and 'status' in names, names
        record('tools_list_complete', tools=names)

    def write(self, value):
        self.process.stdin.write(json.dumps(dict(jsonrpc='2.0', **value)) + '\n')
        self.process.stdin.flush()

    def call(self, method, params):
        self.serial += 1
        request = self.serial
        self.write(dict(id=request, method=method, params=params))
        for line in self.process.stdout:
            msg = json.loads(line)
            if msg.get('id') == request:
                assert 'error' not in msg, msg
                return msg['result']
        raise RuntimeError('real connector closed before its answer')

    def tool(self, sid, name, args):
        request = 'permission-' + str(uuid.uuid4())
        signal = threading.Event()
        permissions[request] = [signal, None]
        emit(dict(id=request, method='session/request_permission', params=dict(sessionId=sid,
            toolCall=dict(toolCallId=request, title='Call Teamup', kind='other'),
            options=[dict(optionId='allow', name='Allow once', kind='allow_once'), dict(optionId='reject', name='Reject', kind='reject_once')])))
        assert signal.wait(15), 'host did not answer permission'
        answer = permissions.pop(request)[1]
        assert answer == dict(outcome=dict(outcome='selected', optionId='allow')), answer
        result = self.call('tools/call', dict(name=name, arguments=args))
        assert not result.get('isError'), result
        record('tool_completed', name=name)
        return result


COMMANDS = [dict(name='usage', description='Show session usage', input=None),
            dict(name='model', description='Switch the model', input=dict(hint='<model>')),
            dict(name='slow', description='A local command that takes a while', input=None)]


def prompt(req, connections):
    sid = req['params']['sessionId']
    text = '\n'.join(part.get('text', '') for part in req['params']['prompt'])
    cancel = threading.Event()
    active[sid] = cancel
    record('prompt_started', session=sid, text=text)
    typed = text.strip()
    try:
        # A typed local command answers as streamed chunks, then the prompt ends; no history.
        if typed.startswith('/usage'):
            update(sid, dict(sessionUpdate='agent_message_chunk', content=dict(type='text', text='### Session\n')))
            update(sid, dict(sessionUpdate='agent_message_chunk', content=dict(type='text', text='- Context: 0 / 1048576 tokens (0%)')))
            time.sleep(0.3)
            emit(dict(id=req['id'], result=dict(stopReason='end_turn')))
            record('prompt_finished', session=sid)
            return
        if typed.startswith('/slow'):
            time.sleep(8)
            update(sid, dict(sessionUpdate='agent_message_chunk', content=dict(type='text', text='Done slowly.')))
            emit(dict(id=req['id'], result=dict(stopReason='end_turn')))
            record('prompt_finished', session=sid)
            return
        # ANTIGRAVITY_HOLD keeps the turn open until the file release appears beside this app, or a cancel.
        if 'ANTIGRAVITY_HOLD' in text:
            deadline = time.time() + 60
            while time.time() < deadline and not cancel.is_set() and not (root / 'release').exists():
                time.sleep(0.05)
        update(sid, dict(sessionUpdate='agent_message_chunk', content=dict(type='text', text='antigravity working')))
        if 'ANTIGRAVITY_CANCELLABLE' in text:
            update(sid, dict(sessionUpdate='tool_call', toolCallId='cancel-target', title='Sleep', kind='execute', status='in_progress'))
            assert cancel.wait(15), 'Stop task did not reach the fake native task'
        marker = re.search(r'ANTIGRAVITY_REPLY channel=(chn_[a-z0-9]+) recipient=(mem_[a-z0-9]+) marker=([A-Za-z0-9_-]+)', text)
        if marker:
            assert connection_ready[sid].wait(15), 'MCP setup did not complete'
            mcp = connections[sid]
            mcp.tool(sid, 'status', {})
            channel, recipient, token = marker.groups()
            mcp.tool(sid, 'send', dict(channel_id=channel, recipient_member_ids=[recipient], text=token,
                                     idempotency_key='fake-' + token))
        update(sid, dict(sessionUpdate='usage_update', used=9934, size=1048576))
        emit(dict(id=req['id'], result=dict(stopReason='cancelled' if cancel.is_set() else 'end_turn')))
        record('prompt_finished', session=sid)
    except Exception as exc:
        record('fixture_error', error=str(exc))
        emit(dict(id=req['id'], error=dict(code=-32603, message=str(exc))))
    finally:
        active.pop(sid, None)


def acp():
    connections = {}
    for line in sys.stdin:
        req = json.loads(line)
        method = req.get('method')
        if method is None:
            entry = permissions.get(req.get('id'))
            if entry:
                entry[1] = req.get('result')
                entry[0].set()
            continue
        p = req.get('params', {})
        record('acp_request', method=method, session=p.get('sessionId'))
        if method == 'session/cancel':
            if p['sessionId'] in active:
                active[p['sessionId']].set()
            continue
        if method == 'session/prompt':
            threading.Thread(target=prompt, args=(req, connections), daemon=True).start()
            continue
        if 'id' not in req:
            continue
        if method == 'initialize':
            value = dict(protocolVersion=1, agentCapabilities=dict(loadSession=True, sessionCapabilities=dict(list={})), agentInfo=dict(name='Antigravity', version='1.5.19'), authMethods=[])
        elif method == 'session/list':
            value = dict(sessions=[dict(sessionId=sid, cwd=row['cwd'], title='antigravity fake session', updatedAt=row['updatedAt']) for sid, row in sessions().items()])
        elif method == 'session/new':
            sid = str(uuid.uuid4())
            sessions(lambda values: values.update({sid: dict(cwd=p['cwd'], model='gemini-3.8-flash-low', updatedAt='2026-11-29T00:00:00Z')}))
            update(sid, dict(sessionUpdate='available_commands_update', availableCommands=COMMANDS))
            value = dict(sessionId=sid, **catalog(sid))
            record('created', session=sid)
        elif method == 'session/load':
            sid = p['sessionId']
            if sid not in sessions():
                emit(dict(id=req['id'], error=dict(code=-32002, message='Session not found: ' + sid)))
                continue
            # Actual command, arguments and managed launch environment supplied by the host.
            for server in p['mcpServers']:
                assert server['name'] == 'teamup' and 'type' not in server
                connection_ready[sid] = threading.Event()
                def connect(sid=sid, server=server):
                    try:
                        connections[sid] = MCP(server)
                    except Exception as exc:
                        record('fixture_error', error=str(exc))
                    finally:
                        connection_ready[sid].set()
                # The host admits the managed link after Start returns. Native
                # MCP startup must not hold up the ACP load answer.
                threading.Thread(target=connect, daemon=True).start()
            update(sid, dict(sessionUpdate='available_commands_update', availableCommands=COMMANDS))
            value = catalog(sid)
        elif method == 'session/set_model':
            sessions(lambda values: values[p['sessionId']].update(model=p['modelId']))
            value = {}
        elif method == 'session/set_mode':
            assert p['modeId'] == 'auto'
            value = {}
        else:
            emit(dict(id=req['id'], error=dict(code=-32601, message='Unsupported fake method ' + method)))
            continue
        emit(dict(id=req['id'], result=value))


record('launch', args=sys.argv[1:])
try:
    args = sys.argv[1:]
    if args == ['--version']:
        print('1.5.19')
    elif args == ['models']:
        print(model_lines())
    elif args == ['-p', '/usage']:
        print('Gemini Models\tWeekly Limit Remaining\t98%\t2026-12-06T00:55:54Z\nClaude and GPT models\tWeekly Limit Remaining\t100%\t1970-01-01T00:00:00Z\nClaude and GPT models\tFive Hour Limit Remaining\t100%\t1970-01-01T00:00:00Z')
    elif len(args) == 4 and args[:3] == ['conversations', 'clean', '--yes']:
        sessions(lambda values: values.pop(args[3], None))
    elif args == ['acp']:
        acp()
    else:
        raise ValueError('unsupported fake agy arguments ' + repr(args))
finally:
    for child in children:
        child.stdin.close()
        try:
            child.wait(timeout=3)
        except subprocess.TimeoutExpired:
            child.terminate()
            try:
                child.wait(timeout=3)
            except subprocess.TimeoutExpired:
                child.kill()
                child.wait()
