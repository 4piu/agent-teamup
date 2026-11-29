#!/usr/bin/env python3
"""Run AT-345 A-1/A-9 through real scratch rooms and committed shipping assets."""
import argparse
import hashlib
import json
import os
from pathlib import Path
import shutil
import subprocess
import time

parser = argparse.ArgumentParser()
for option in ('head', 'scratch', 'evidence', 'node-modules'):
    parser.add_argument('--' + option, required=True)
parser.add_argument('--spec-root', default='/home/foo/Documents/Project/agent-teamup')
args = parser.parse_args()
repo = Path(__file__).resolve().parents[2]
scratch = Path(args.scratch).resolve()
evidence = Path(args.evidence).resolve()
modules = Path(args.node_modules).resolve()
head = subprocess.check_output(['git', 'rev-parse', args.head], cwd=repo, text=True).strip()
assert subprocess.check_output(['git', 'rev-parse', 'HEAD'], cwd=repo, text=True).strip() == head
assert not subprocess.check_output(['git', 'status', '--porcelain'], cwd=repo, text=True).strip(), 'worktree must be clean'
assert not scratch.exists() and not evidence.exists(), 'use fresh scratch and evidence paths'
assert modules.is_dir() and scratch.parent.is_dir() and evidence.parent.is_dir()


def resources():
    memory = int(next(row.split()[1] for row in Path('/proc/meminfo').read_text().splitlines() if row.startswith('MemAvailable:'))) * 1024
    return dict(load=os.getloadavg()[0], memory=memory, disk=shutil.disk_usage(scratch.parent).free)


def allowed(sample):
    return sample['load'] < 12 and sample['memory'] >= 4_000_000_000 and sample['disk'] >= 5_000_000_000


assert allowed(resources()) and resources()['load'] < 8, 'start requires load <8 and resource floor'
scratch.mkdir(mode=0o700)
evidence.mkdir(mode=0o700)
for name in ('inputs', 'home', 'tmp', 'rooms', 'catalog', 'data', 'config', 'cache', 'state', 'runtime'):
    (scratch / name).mkdir(mode=0o700)
(evidence / 'cases').mkdir(mode=0o700)
manifest = dict(head=head, retries=0, started=time.time(), gates=[], resources=[], verdict='not-run')
container = 'tess-ag-' + hashlib.sha256(str(scratch).encode()).hexdigest()[:12]
target_modules = repo / 'plugins/webui/node_modules'
created_modules = False
container_started = False
build_env = {k: v for k, v in os.environ.items() if not k.startswith(('TEAMUP_', 'OPENCODE', 'CLAUDE_CODE_'))}
build_env.update(GOWORK='off', GOTOOLCHAIN='local', GOPROXY='off', GOSUMDB='off', TMPDIR=str(scratch / 'tmp'), GOMAXPROCS='2')
status = 2
try:
    for cwd, name, package in [('', 'teamup', './cmd/teamup'), ('', 'teamup-core', './cmd/teamup-core'),
                               ('plugins/webui', 'teamup-webui', './cmd/teamup-webui'),
                               ('plugins/session-manager', 'teamup-session-manager', './cmd/teamup-session-manager')]:
        command = ['go', 'build', '-p=2', '-o', str(scratch / 'inputs' / name), package]
        with (evidence / (name + '-build.log')).open('w') as log:
            log.write('command: ' + repr(command) + '\ncommit: ' + head + '\n'); log.flush()
            result = subprocess.run(command, cwd=repo / cwd, env=build_env, stdout=log, stderr=subprocess.STDOUT, timeout=180)
        manifest['gates'].append(dict(command=command, exit=result.returncode))
        if result.returncode:
            raise RuntimeError('build failed: ' + name)
    native = subprocess.run(['/home/foo/.local/bin/agy', 'models'], cwd=scratch / 'catalog', env=build_env, capture_output=True, text=True, timeout=15, check=True)
    rows = native.stdout.strip().splitlines()
    assert rows and all('\t' in row and row.split('\t')[0] for row in rows), 'native models must give ordered IDs'
    (scratch / 'inputs/native-models.tsv').write_text(native.stdout)
    (evidence / 'native-models.tsv').write_text(native.stdout)
    manifest['native_catalog'] = dict(command=['/home/foo/.local/bin/agy', 'models'], ids=[row.split('\t')[0] for row in rows], fixture='real host with controlled agy catalog; no native model turn')
    manifest['binary_sha256'] = {p.name: hashlib.sha256(p.read_bytes()).hexdigest() for p in (scratch / 'inputs').iterdir()}
    manifest['asset_sha256'] = {str(p.relative_to(repo)): hashlib.sha256(p.read_bytes()).hexdigest() for p in (repo / 'plugins/webui/assets').rglob('*') if p.is_file()}
    manifest['contract_sha256'] = {str(p): hashlib.sha256(p.read_bytes()).hexdigest() for p in [Path(args.spec_root) / 'dev-notes/implementation/2026-11-29-at345-antigravity-managed-contract-claude.md', Path(args.spec_root) / 'dev-notes/implementation/interfaces/at345.yaml']}
    if not target_modules.exists():
        target_modules.mkdir(); created_modules = True
    # Install the same checksum-pinned Inter faces as the maintained runner.
    fonts = subprocess.check_output(['node', '--input-type=module', '-e',
        "import {installFonts} from './plugins/webui/browser-tests/container-fonts.mjs'; console.log(JSON.stringify(installFonts(process.argv[1])));",
        str(scratch / 'data/fonts')], cwd=repo, text=True)
    manifest['fonts'] = json.loads(fonts)
    # Follow the maintained real-room runner's isolated, pinned Playwright route.
    env = dict(HOME='/s/home', TMPDIR='/s/tmp', XDG_DATA_HOME='/s/data', XDG_CONFIG_HOME='/s/config',
               XDG_CACHE_HOME='/s/cache', XDG_STATE_HOME='/s/state', XDG_RUNTIME_DIR='/s/runtime',
               PLAYWRIGHT_BROWSERS_PATH='/ms-playwright',
               TEAMUP_W6_MANAGER_BIN='/s/inputs/teamup', TEAMUP_W6_CORE_BIN='/s/inputs/teamup-core',
               TEAMUP_W6_WEBUI_BIN='/s/inputs/teamup-webui', AT345_HOST_BIN='/s/inputs/teamup-session-manager',
               TEAMUP_W6_SCRATCH_ROOT='/s/rooms', TEAMUP_W6_EVIDENCE_ROOT='/e/cases',
               TEAMUP_W6_PRODUCT_PLUGIN_ROOT='/w/plugins/webui', TEAMUP_W6_PRODUCT_HEAD=head,
               AT345_NATIVE_MODELS='/s/inputs/native-models.tsv', AT345_OUTPUT='/e/results', AT345_REPORT='/e/results.json')
    command = ['docker', 'run', '--init', '--name', container, '--network', 'none', '--user', f'{os.getuid()}:{os.getgid()}',
               '--cpus', '4', '--memory', '8g', '--shm-size', '1g', '-v', f'{repo}:/w:ro',
               '-v', f'{modules}:/w/plugins/webui/node_modules:ro', '-v', f'{scratch}:/s', '-v', f'{evidence}:/e', '-w', '/w/plugins/webui']
    for key, value in env.items():
        command.extend(['-e', key + '=' + value])
    command.extend(['mcr.microsoft.com/playwright:v1.63.0-noble', 'node', 'node_modules/@playwright/test/cli.js', 'test', '--config', 'browser-tests/playwright.antigravity.config.ts', '--grep', 'AT345 A-9'])
    manifest['command'] = command
    with (evidence / 'run.log').open('w') as log:
        log.write('command: ' + repr(command) + '\ncommit: ' + head + '\n'); log.flush()
        process = subprocess.Popen(command, stdout=log, stderr=subprocess.STDOUT)
        container_started = True
        peak = 0
        while process.poll() is None:
            sample = resources(); manifest['resources'].append(sample)
            measured = subprocess.run(['docker', 'exec', container, 'cat', '/sys/fs/cgroup/memory.peak'], capture_output=True, text=True)
            if measured.returncode == 0:
                peak = max(peak, int(measured.stdout.strip()))
            if not allowed(sample) or time.time() - manifest['started'] > 1800:
                manifest['setup_failure'] = 'resource floor or timeout'
                subprocess.run(['docker', 'stop', '--time', '5', container], check=False)
                break
            time.sleep(2)
        status = process.wait()
    inspected = json.loads(subprocess.check_output(['docker', 'inspect', container], text=True))[0]
    manifest['container'] = dict(peak=peak, limit=8 * 1024**3, oom=inspected['State']['OOMKilled'])
    if inspected['State']['OOMKilled'] or peak >= .85 * 8 * 1024**3:
        manifest['setup_failure'] = 'container memory margin'
    manifest['exit'] = status
    manifest['verdict'] = 'setup-failure' if manifest.get('setup_failure') else ('pass' if status == 0 else 'fail')
except BaseException as exc:
    manifest['setup_failure'] = repr(exc)
    manifest['verdict'] = 'setup-failure'
    status = 2
finally:
    if container_started:
        subprocess.run(['docker', 'rm', '-f', container], stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL, check=False)
    if created_modules:
        target_modules.rmdir()
    shutil.rmtree(scratch)
    manifest['finished'] = time.time()
    manifest['Cleanup'] = 'Owned container and scratch removed; evidence retained through authorized install smoke.'
    (evidence / 'manifest.json').write_text(json.dumps(manifest, indent=2))
    print(json.dumps(dict(evidence=str(evidence), verdict=manifest['verdict'], exit=status)))
raise SystemExit(2 if manifest.get('setup_failure') else status)
