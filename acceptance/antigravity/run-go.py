#!/usr/bin/env python3
"""One model-free AT-345 A-1 Go run under the shared resource guards."""
import argparse
import hashlib
import json
import os
from pathlib import Path
import re
import shutil
import signal
import subprocess
import time

parser = argparse.ArgumentParser()
for name in ('head', 'base', 'scratch', 'evidence'):
    parser.add_argument('--' + name, required=True)
parser.add_argument('--case', choices=('A-1', 'native', 'A-6', 'A-6-preflight', 'A-3'), default='A-1')
a = parser.parse_args()
repo = Path(__file__).resolve().parents[2]
head = subprocess.check_output(['git', 'rev-parse', 'HEAD'], cwd=repo, text=True).strip()
assert head == a.head
base = subprocess.check_output(['git', 'rev-parse', a.base], cwd=repo, text=True).strip()
assert not subprocess.check_output(['git', 'status', '--porcelain'], cwd=repo, text=True).strip()
changed = subprocess.check_output(['git', 'diff', '--name-only', base, head], cwd=repo, text=True).splitlines()
# A tests-first candidate need not descend from the developer branch. Its tree
# must differ only in tester-owned acceptance/browser/conformance files.
assert all(path.startswith(('acceptance/', 'plugins/webui/browser-tests/')) or path == 'conformance/session_manager_manifest_test.go' for path in changed), 'tester overlay only'
scratch, evidence = Path(a.scratch).resolve(), Path(a.evidence).resolve()
assert not scratch.exists() and not evidence.exists()
assert scratch.parent.is_dir() and evidence.parent.is_dir()


def probe():
    docker = subprocess.check_output(['docker', 'ps', '--format', '{{.Names}}'], text=True).splitlines()
    processes = subprocess.check_output(['ps', '-eo', 'args='], text=True).splitlines()
    browsers = [name for name in docker if name.startswith(('teamup-browser-', 'tess-workerview-', 'tess-ag-'))]
    browsers += [line for line in processes if re.search(r'(?:cli\.js|playwright)\s+test\b|run-browser-container\.mjs\s', line)]
    memory = int(next(x.split()[1] for x in Path('/proc/meminfo').read_text().splitlines() if x.startswith('MemAvailable:'))) * 1024
    return dict(at=time.time(), load=os.getloadavg()[0], memory=memory, disk=shutil.disk_usage(scratch.parent).free, active_browser=browsers)


initial = probe()
assert initial['load'] < 8, 'A-1 start requires load <8'
assert initial['memory'] >= 4_000_000_000 and initial['disk'] >= 5_000_000_000
scratch.mkdir(mode=0o700); evidence.mkdir(mode=0o700)
for name in ('build', 'rooms', 'tmp'):
    (scratch / name).mkdir(mode=0o700)
env = {k: v for k, v in os.environ.items() if not k.startswith(('TEAMUP_', 'FU_', 'OPENCODE', 'CLAUDE_CODE_'))}
env.update(GOWORK='off', GOTOOLCHAIN='local', GOPROXY='off', GOSUMDB='off', GOMAXPROCS='2', CGO_ENABLED='0',
           GOTMPDIR=str(scratch / 'tmp'), FU_BINARY=str(scratch / 'build/teamup-core'), FU_SCRATCH=str(scratch / 'rooms'), AT345_EVIDENCE=str(evidence))
if a.case == 'native':
    env['AT345_NATIVE_AUTHORIZED'] = 'four-tasks'
if a.case == 'A-6':
    env['AT345_NATIVE_AUTHORIZED'] = 'one-a6-task'
if a.case == 'A-3':
    env['AT345_NATIVE_AUTHORIZED'] = 'one-a3-task'
manifest = dict(head=head, product_base=base, retries=0, case=a.case, started=time.time(), preflight=initial, commands=[], resources=[], verdict='not-run')
status = 2
try:
    commands = [['go', 'build', '-p=2', '-o', env['FU_BINARY'], './cmd/teamup-core'],
                ['go', 'test', '-p=2', '-tags=acceptance,p6one', '-count=1', '-timeout=' + ('25m' if a.case == 'native' else '8m'), '-run=^' + ('TestAT345NativeLifecycle' if a.case == 'native' else 'TestAT345NativeAddExisting' if a.case == 'A-6' else 'TestAT345AddExistingMethodPreflight' if a.case == 'A-6-preflight' else 'TestAT345NativeStopReceipt' if a.case == 'A-3' else 'TestAT345A1ManagedAntigravityToolReply') + '$', '-v', './acceptance/followup']]
    for index, command in enumerate(commands):
        if index == 1:
            env['FU_EXPECTED_SHA256'] = hashlib.sha256(Path(env['FU_BINARY']).read_bytes()).hexdigest()
            manifest['binary_sha256'] = env['FU_EXPECTED_SHA256']
        with (evidence / ('build.log' if index == 0 else 'a1.log')).open('w') as log:
            log.write('command: ' + repr(command) + '\ncommit: ' + head + '\nproduct_base: ' + base + '\nretries: 0\n'); log.flush()
            process = subprocess.Popen(command, cwd=repo, env=env, stdout=log, stderr=subprocess.STDOUT, start_new_session=True)
            while process.poll() is None:
                sample = probe(); manifest['resources'].append(sample)
                if sample['load'] > 12 or sample['memory'] < 4_000_000_000 or sample['disk'] < 5_000_000_000 or time.time() - manifest['started'] > (1620 if a.case == 'native' else 720):
                    manifest['setup_failure'] = 'reservation/resource change or timeout'
                    os.killpg(process.pid, signal.SIGTERM)
                    try:
                        process.wait(timeout=5)
                    except subprocess.TimeoutExpired:
                        os.killpg(process.pid, signal.SIGKILL)
                    break
                time.sleep(2)
            status = process.wait()
        manifest['commands'].append(dict(command=command, exit=status))
        if status:
            manifest['verdict'] = 'setup-failure' if index == 0 or manifest.get('setup_failure') else 'fail'
            break
    else:
        manifest['verdict'] = 'pass'
except BaseException as exc:
    manifest['setup_failure'] = repr(exc); manifest['verdict'] = 'setup-failure'
finally:
    # The fixture normally stops its own room. Also handle an externally stopped test.
    cleanup = []
    if Path(env['FU_BINARY']).exists():
        for project in (scratch / 'rooms').glob('case-*/project'):
            room_env = dict(env, TEAMUP_ENABLE_TEST_COMMANDS='1', HOME=str(project.parent / 'home'), XDG_CONFIG_HOME=str(project.parent / 'config'), XDG_DATA_HOME=str(project.parent / 'data'), XDG_STATE_HOME=str(project.parent / 'state'), XDG_RUNTIME_DIR=str(project.parent / 'run'))
            result = subprocess.run([env['FU_BINARY'], 'server', 'down', '--force'], cwd=project, env=room_env, capture_output=True, text=True, timeout=20)
            cleanup.append(dict(project=str(project), exit=result.returncode))
            logs = project / '.teamup/logs'
            if logs.is_dir():
                shutil.copytree(logs, evidence / ('room-logs-' + project.parent.name), dirs_exist_ok=True)
    manifest['room_cleanup'] = cleanup
    # Preserve scratch when a cleanup call fails rather than losing its recovery data.
    if all(item['exit'] == 0 for item in cleanup):
        shutil.rmtree(scratch)
    manifest['scratch_removed'] = not scratch.exists()
    manifest['exit'] = status; manifest['finished'] = time.time()
    manifest['Cleanup'] = 'Owned rooms stopped; scratch removed when verified; evidence retained through install smoke.'
    (evidence / 'manifest.json').write_text(json.dumps(manifest, indent=2))
    print(json.dumps(dict(evidence=str(evidence), verdict=manifest['verdict'], exit=status)))
raise SystemExit(2 if manifest.get('setup_failure') else status)
