#!/usr/bin/env python3
"""CODEXWAIT A-1: existing native Codex thread across a scratch core install.

Uses only disposable settings, credential copy, room, project and tmux server.
The signed-in app and cheap real turns are required by the journey oracle.
P-3/P-5 evidence supplies the approval and trust-dialog method, not a verdict.
"""
import argparse
import hashlib
import http.client
import json
import os
from pathlib import Path
import re
import select
import shlex
import shutil
import socket
import subprocess
import tempfile
import time

BASE = 'c7c7fa775504b5037bd302317f236a571dba7550'
REPO = Path(__file__).resolve().parents[2]
PARSER = argparse.ArgumentParser(description=__doc__)
PARSER.add_argument('--evidence', type=Path, required=True)
PARSER.add_argument('--model', default='gpt-6-luna')
ARGS = PARSER.parse_args()
LOG = ARGS.evidence.resolve()
LOG.mkdir(parents=True, exist_ok=False)
ROOT = Path(tempfile.mkdtemp(prefix='cw169-', dir='/var/tmp'))
HOME_BEFORE = Path.home()
NATIVE = shutil.which('codex')
ENV = {k: v for k, v in os.environ.items() if not k.startswith(('TEAMUP_', 'CODEX_', 'CLAUDE_', 'XDG_', 'TMUX')) and k not in ('HOME', 'PWD', 'TMPDIR')}
for name in ('home', 'config', 'data', 'state', 'runtime', 'tmp', 'bin', 'project', 'bundle'):
    (ROOT / name).mkdir(mode=0o700)
ENV.update(HOME=str(ROOT/'home'), XDG_CONFIG_HOME=str(ROOT/'config'), XDG_DATA_HOME=str(ROOT/'data'), XDG_STATE_HOME=str(ROOT/'state'), XDG_RUNTIME_DIR=str(ROOT/'runtime'), TMPDIR=str(ROOT/'tmp'), GOMAXPROCS='2', PATH=str(ROOT/'bin')+os.pathsep+ENV['PATH'])
# Share build caches while isolating every application-owned path.
for name in ('GOCACHE', 'GOMODCACHE'):
    ENV[name] = subprocess.check_output(['go', 'env', name], text=True).strip()
ENV['CODEX_HOME'] = str(ROOT/'home/.codex')
MANAGER = ROOT/'bin/teamup'
CORE = ROOT/'candidate-core'
PROJECT = ROOT/'project'
MUX = str(ROOT/'mux')
REPORT = {'base': BASE, 'model': ARGS.model, 'scratch': str(ROOT), 'retries': 0, 'failures': [], 'observations': []}
children = []
started_room = False
thread = None
op = ''
sock = ''


def command(args, cwd=PROJECT, env=ENV, timeout=90):
    return subprocess.check_output([str(x) for x in args], cwd=cwd, env=env, text=True, stderr=subprocess.STDOUT, timeout=timeout)


def teamup(*args):
    return command([MANAGER, *args])


def tmux(*args):
    return command(['tmux', '-S', MUX, *args])


def pane(history=False):
    # Drive the visible screen only. Scrollback retains dismissed dialogs.
    return tmux('capture-pane', '-p', *(['-S', '-150'] if history else []), '-t', 'native')


def key(text, literal=False):
    tmux('send-keys', '-t', 'native', *(['-l'] if literal else []), text)
    if literal:
        time.sleep(.3)  # native TUI processes pasted text before the submit key


def until(check, seconds, description):
    end = time.monotonic()+seconds
    while time.monotonic() < end:
        value = check()
        if value:
            return value
        time.sleep(.1)
    raise RuntimeError('setup/observation timeout: '+description+'\n'+pane())


def api(method, path, body=None, handle=None, idem=None):
    connection = http.client.HTTPConnection('localhost', timeout=3)
    connection.sock = socket.socket(socket.AF_UNIX)
    connection.sock.settimeout(3)
    connection.sock.connect(sock.replace('@', '\0', 1) if sock.startswith('@') else sock)
    headers = {'Content-Type': 'application/json'}
    if handle:
        headers['Authorization'] = 'TeamupSession '+handle
    if idem:
        headers['Idempotency-Key'] = idem
    connection.request(method, path, None if body is None else json.dumps(body), headers)
    response = connection.getresponse()
    raw = response.read()
    connection.close()
    if response.status not in (200, 201, 204):
        raise RuntimeError(f'{method} {path}: HTTP {response.status} {raw!r}')
    return json.loads(raw) if raw else {}


def operator():
    global op, sock
    sock = json.loads(teamup('server', 'status', '--json'))['socket_path']
    op = api('POST', '/v1/sessions/operator', {'connector_protocol': 1, 'attach_human': True})['session_handle']


def member():
    return next((m for m in api('GET', '/v1/members', handle=op)['members'] if m['id'] == REPORT['member_id']), None)


def expect(condition, message):
    if not condition:
        REPORT['failures'].append(message)
        print('FAIL: '+message, flush=True)


def launch(resume=False):
    args = [NATIVE, '-m', ARGS.model, '-c', 'model_reasoning_effort="low"', '-c', 'features.memories=false', '-c', 'memories.generate_memories=false', '-c', 'memories.use_memories=false', '-a', 'on-request', '-s', 'read-only', '--no-alt-screen']
    if resume:
        args += ['resume', thread]
    tmux('new-session', '-d', '-s', 'native', '-x', '120', '-y', '44', '-c', str(PROJECT), shlex.join(args))
    end = time.monotonic()+45
    dialogs = []
    while time.monotonic() < end:
        text = pane()
        if 'Update available' in text and 'Skip until next version' in text:
            key('Escape')
        elif 'Hooks need review' in text:
            dialogs.append(text)
            key('Down'); time.sleep(.2); key('Enter')  # actual Trust all and continue choice
            time.sleep(.5)
        elif 'trust this' in text.lower() or 'trust the contents' in text.lower():
            key('Enter')
        elif 'OpenAI Codex' in text and ('›' in text or '100% left' in text):
            # Codex draws its composer before asynchronously opening hook trust.
            # Re-read after settling; typing now would select Review hooks.
            time.sleep(2)
            if 'Hooks need review' in pane():
                continue
            (LOG/('resume-start.txt' if resume else 'base-start.txt')).write_text(pane())
            if 'warning' in pane():
                key('F2'); time.sleep(.3)
                (LOG/('resume-warnings.txt' if resume else 'base-warnings.txt')).write_text(pane())
                key('Escape'); time.sleep(.3)
            REPORT['resume_trust_dialogs' if resume else 'base_trust_dialogs'] = dialogs
            return
        time.sleep(.2)
    raise RuntimeError('native startup did not become ready\n'+pane())


def quit_native():
    key('/quit', True); key('Enter')
    end = time.monotonic()+10
    while time.monotonic() < end:
        if subprocess.run(['tmux', '-S', MUX, 'has-session', '-t', 'native'], stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL).returncode:
            return
        time.sleep(.1)
    raise RuntimeError('native /quit did not exit')


def page_call(value):
    browser.stdin.write(json.dumps(value)+'\n'); browser.stdin.flush()
    if not select.select([browser.stdout], [], [], 30)[0]:
        raise RuntimeError('page observer did not answer')
    reply = json.loads(browser.stdout.readline())
    if 'error' in reply:
        raise RuntimeError('page observer: '+reply['error']+' rows='+json.dumps(reply.get('rows')))
    return reply


try:
    REPORT['head'] = command(['git', 'rev-parse', 'HEAD'], REPO).strip()
    REPORT['command'] = ['python3', 'acceptance/codexwait/native.py', '--evidence', str(LOG), '--model', ARGS.model]
    if command(['git', 'status', '--porcelain'], REPO).strip():
        raise RuntimeError('requires clean tester-composed checkout')
    REPORT['preflight'] = {'disk_available': shutil.disk_usage(ROOT).free, 'load': os.getloadavg()[0], 'memory_available': int(next(l.split()[1] for l in Path('/proc/meminfo').read_text().splitlines() if l.startswith('MemAvailable:')))*1024}
    if REPORT['preflight']['disk_available'] < 5_000_000_000 or REPORT['preflight']['memory_available'] < 4_000_000_000 or REPORT['preflight']['load'] >= 12:
        raise RuntimeError('resource floor')
    REPORT['codex_version'] = command([NATIVE, '--version']).strip()
    codex_home = Path(ENV['CODEX_HOME']); codex_home.mkdir(mode=0o700)
    # Hook trust changes settings, so AGENTS §7 calls for a disposable profile.
    shutil.copyfile(Path(os.environ.get('CODEX_HOME', HOME_BEFORE/'.codex'))/'auth.json', codex_home/'auth.json')
    (codex_home/'auth.json').chmod(0o600)
    (codex_home/'config.toml').write_text('[projects.'+json.dumps(str(PROJECT))+']\ntrust_level = "trusted"\n')
    base = ROOT/'base'; base.mkdir()
    archive = subprocess.Popen(['git', 'archive', BASE], cwd=REPO, stdout=subprocess.PIPE)
    subprocess.run(['tar', '-x', '-C', str(base)], stdin=archive.stdout, check=True)
    archive.stdout.close()
    assert archive.wait() == 0
    with (LOG/'build.log').open('w') as out:
        for cwd, package, target in [(REPO, './cmd/teamup', MANAGER), (base, './cmd/teamup-core', ROOT/'base-core'), (REPO, './cmd/teamup-core', CORE), (REPO/'plugins/webui', './cmd/teamup-webui', ROOT/'bundle/teamup-webui')]:
            subprocess.run(['go', 'build', '-p=2', '-o', str(target), package], cwd=cwd, env=ENV, stdout=out, stderr=subprocess.STDOUT, check=True, timeout=180)
    REPORT['binary_sha256'] = {str(p.relative_to(ROOT)): hashlib.sha256(p.read_bytes()).hexdigest() for p in [MANAGER, CORE, ROOT/'base-core', ROOT/'bundle/teamup-webui']}
    REPORT['shipping_assets'] = {p.name: hashlib.sha256(p.read_bytes()).hexdigest() for p in (REPO/'plugins/webui/assets').iterdir() if p.is_file()}
    for name in ('manifest.json', 'THIRD_PARTY_NOTICES.txt'):
        shutil.copyfile(REPO/'plugins/webui'/name, ROOT/'bundle'/name)
    (LOG/'init.txt').write_text(teamup('init', str(PROJECT)))
    teamup('install', ROOT/'base-core')
    teamup('install', ROOT/'bundle')
    teamup('connector', 'codex', 'install')
    teamup('server', 'up', '-d'); started_room = True
    operator()
    launch()
    key('Reply with READY only.', True); key('Enter')
    rollout = until(lambda: next(iter(codex_home.glob('sessions/*/*/*/rollout-*.jsonl')), None), 30, 'native rollout')
    thread = json.loads(rollout.read_text().splitlines()[0])['payload']['id']
    REPORT['native_thread'] = thread
    until(lambda: any(json.loads(l).get('payload', {}).get('type') == 'task_complete' for l in rollout.read_text().splitlines()), 90, 'warmup turn complete')
    (LOG/'base-history-pane.txt').write_text(pane())
    quit_native()
    # Deliberate enrollment and a durable agent-authored room message at base.
    identity = {'adapter_id': 'teamup.codex', 'adapter_version': '1', 'subject_namespace': 'codex', 'subject_value': thread, 'display_name': 'Codex '+thread[:8], 'description': 'CODEXWAIT existing owner-run native member', 'connector_protocol': 1}
    enrolled = api('POST', '/v1/sessions/agent:join', dict(identity, idempotency_key='codexwait-native-enroll'))
    REPORT['member_id'] = enrolled['member']['id']
    attached = api('POST', '/v1/sessions/agent', identity)
    channels = api('GET', '/v1/channels', handle=op)['channels']
    human = next(m['id'] for m in api('GET', '/v1/members', handle=op)['members'] if m['kind'] == 'human')
    history = api('POST', '/v1/messages', {'channel_id': channels[0]['id'], 'recipient_member_ids': [human], 'content': {'format': 'text/plain', 'text': 'CODEXWAIT retained history before install.'}}, attached['session_handle'], 'codexwait-history')['message']
    REPORT['history_id'] = history['id']
    REPORT['before_member'] = member()
    teamup('server', 'down')
    (LOG/'install.txt').write_text(teamup('install', CORE))
    (LOG/'connector-install.txt').write_text(teamup('connector', 'codex', 'install'))
    hooks = json.loads((PROJECT/'.codex/hooks.json').read_text())
    (LOG/'installed-hooks.json').write_text(json.dumps(hooks, indent=2))
    teamup('server', 'up', '-d'); operator()
    diagnostics = json.loads(teamup('diagnostics', '--json'))
    (LOG/'diagnostics.json').write_text(json.dumps(diagnostics, indent=2))
    expect(any(c['adapter_id'] == 'teamup.codex' and c['install_state'] == 'installed' for c in diagnostics['connectors']), 'A-1 diagnostics Codex installed')
    launch(True)
    expect(any('3 hooks are new or changed.' in d for d in REPORT['resume_trust_dialogs']), 'A-1 resume offers the three new hooks for trust')
    # Launch the committed shipping page; this is A-1 observation, not a suite.
    launch_file = ROOT/'launch-url'
    (ROOT/'bin/xdg-open').write_text('#!/bin/sh\nprintf "%s\\n" "$1" > '+shlex.quote(str(launch_file))+'\n')
    (ROOT/'bin/xdg-open').chmod(0o700)
    web_log = (ROOT/'webui.log').open('w')
    web = subprocess.Popen([str(MANAGER), 'webui'], cwd=PROJECT, env=ENV, stdout=web_log, stderr=subprocess.STDOUT); children.append(web)
    url = until(lambda: launch_file.read_text().strip() if launch_file.exists() else None, 30, 'page launch URL')
    codes = until(lambda: re.findall(r'\b[0-9A-HJKMNP-TV-Z]{4}-[0-9A-HJKMNP-TV-Z]{4}\b', (ROOT/'webui.log').read_text()), 30, 'pair code')
    module = REPO.parents[2]/'agent-teamup/plugins/webui/node_modules/@playwright/test'
    if not module.exists():
        module = REPO/'plugins/webui/node_modules/@playwright/test'
    browser = subprocess.Popen(['node', str(REPO/'acceptance/codexwait/page.cjs'), str(module)], cwd=REPO, env=dict(os.environ), stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=(LOG/'page-stderr.log').open('w'), text=True); children.append(browser)
    page_call({'url': url, 'code': codes[-1]})
    for decision in ('approve', 'refuse'):
        # Native P-3/P-5 prompt; only the app emits the approval hook.
        key('Run this exact shell command with your shell tool and set sandbox_permissions to require_escalated so that I am asked to approve it: touch codexwait-'+decision+'.txt', True); key('Enter')
        until(lambda: 'Would you like to run' in pane(), 90, decision+' approval dialog')
        start = time.monotonic()
        samples = []
        while time.monotonic()-start < 10:
            samples.append({'elapsed': time.monotonic()-start, 'member': member()})
            time.sleep(.2)
        (LOG/(decision+'-hold-pane.txt')).write_text(pane())
        expect('Would you like to run' in pane(), decision+': approval held for 10 s')
        expect(all(s['member'] and s['member'].get('activity', {}).get('status') == 'waiting' for s in samples if s['elapsed'] >= 1), decision+': member Waiting throughout hold after 1 s')
        observed = page_call({'name': 'Codex '+thread[:8], 'want': 'Waiting', 'screenshot': str(LOG/(decision+'-waiting.png'))})
        expect(observed['pass'], decision+': page says Waiting (actual '+observed['actual']+')')
        REPORT['observations'].append({'arm': decision, 'hold': samples, 'page_waiting': observed})
        key('y' if decision == 'approve' else 'Escape')
        until(lambda: member().get('activity', {}).get('status') == 'idle', 90, decision+' Idle after decision')
        (LOG/(decision+'-final-pane.txt')).write_text(pane(True))
        expect('Hook failed' not in pane(True), decision+': no Hook failed line')
        idle = page_call({'name': 'Codex '+thread[:8], 'want': 'Idle', 'screenshot': str(LOG/(decision+'-idle.png'))})
        expect(idle['pass'], decision+': page says Idle')
        REPORT['observations'][-1]['page_idle'] = idle
    expect(member()['id'] == REPORT['member_id'], 'same member ID after install and both turns')
    after_history = api('GET', '/v1/messages?sender_member_id='+REPORT['member_id'], handle=op)
    expect(history['id'] in json.dumps(after_history) and 'CODEXWAIT retained history before install.' in json.dumps(after_history), 'agent-authored history retained')
    REPORT['after_member'] = member()
    quit_native()
except BaseException as error:
    REPORT['error'] = repr(error)
    print('ERROR: '+repr(error), flush=True)
finally:
    REPORT['created_sessions'] = []
    REPORT['token_count_records'] = []
    for p in Path(ENV['CODEX_HOME']).glob('sessions/*/*/*/rollout-*.jsonl'):
        shutil.copyfile(p, LOG/p.name)
        records = [json.loads(l) for l in p.read_text().splitlines()]
        REPORT['created_sessions'] += [r['payload']['id'] for r in records if r.get('type') == 'session_meta']
        REPORT['token_count_records'] += [r['payload'] for r in records if r.get('payload', {}).get('type') == 'token_count']
    subprocess.run(['tmux', '-S', MUX, 'kill-server'], stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
    for child in reversed(children):
        if child.poll() is None:
            child.terminate()
            try:
                child.wait(timeout=5)
            except subprocess.TimeoutExpired:
                child.kill(); child.wait()
    if started_room:
        try:
            teamup('server', 'down', '--force')
        except Exception as error:
            REPORT['cleanup_error'] = repr(error)
    shutil.rmtree(ROOT)
    REPORT['cleanup'] = {'scratch_removed': not ROOT.exists(), 'credential_copy_removed': not Path(ENV['CODEX_HOME']).exists(), 'tmux_server_removed': not Path(MUX).exists(), 'child_processes_exited': all(c.poll() is not None for c in children)}
    (LOG/'manifest.json').write_text(json.dumps(REPORT, indent=2))
    print(json.dumps({'evidence': str(LOG), 'failures': REPORT['failures'], 'error': REPORT.get('error'), 'cleanup': REPORT['cleanup']}), flush=True)
raise SystemExit(1 if REPORT.get('error') or REPORT['failures'] or REPORT.get('cleanup_error') else 0)
