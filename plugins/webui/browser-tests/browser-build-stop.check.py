"""Browser preparation shutdown probe. Pass an owned detached candidate checkout without node_modules.

No browser, Docker container, native app or real Go build is run. Docker image
lookup and Python preparation are stubbed; preparation starts one long-lived
child, like prepare-browser-inputs.py's subprocess.run(go build).
"""
from pathlib import Path
import json, os, shutil, signal, subprocess, sys, tempfile, time

checkout = Path(sys.argv[1]).resolve()
plugin = checkout / 'plugins/webui'
dependencies = plugin / 'node_modules'
assert not dependencies.exists(), 'Use a private checkout without dependencies.'
scratch = Path(tempfile.mkdtemp(prefix='rex-build-stop-', dir='/var/tmp'))
fakebin = scratch / 'bin'
fakebin.mkdir()
(dependencies / '@playwright/test').mkdir(parents=True)
(dependencies / '@playwright/test/package.json').write_text('{"version":"1.63.0"}')
docker = fakebin / 'docker'
docker.write_text('#!/bin/sh\nprintf "sha256:review-fixture\\n"\n')
docker.chmod(0o700)
python = fakebin / 'python3'
python.write_text('#!' + sys.executable + '\nimport subprocess,os,time\n'
                  'p=subprocess.Popen(["/usr/bin/node","-e","setTimeout(()=>{},30000)"])\n'
                  'open(os.environ["REX_CHILD_PID_FILE"],"w").write(str(p.pid))\n'
                  'time.sleep(30)\n')
python.chmod(0o700)
environment = {**os.environ, 'PATH': str(fakebin) + os.pathsep + os.environ['PATH'],
               'REX_CHILD_PID_FILE': str(scratch / 'child.pid'), 'TEAMUP_BROWSER_SHARDS': '1'}
runner = None
child_pid = None
try:
    runner = subprocess.Popen(['node', 'browser-tests/run-browser-container.mjs', 'browser'],
                              cwd=plugin, env=environment)
    deadline = time.monotonic() + 8
    while not (scratch / 'child.pid').exists() and time.monotonic() < deadline and runner.poll() is None:
        time.sleep(.05)
    assert (scratch / 'child.pid').exists(), 'Preparation never started.'
    child_pid = int((scratch / 'child.pid').read_text())
    runner.send_signal(signal.SIGTERM)
    code = runner.wait(timeout=8)
    stat = Path(f'/proc/{child_pid}/stat')
    state = stat.read_text().rsplit(')', 1)[1].split()[0] if stat.exists() else None
    result = {'runnerExit': code, 'childStateAfterExit': state, 'leftRunning': state not in [None, 'Z']}
    print(json.dumps(result), flush=True)
    assert not result['leftRunning'], 'preparation descendant survived runner shutdown.'
finally:
    if runner and runner.poll() is None:
        runner.kill()
        runner.wait()
    if child_pid:
        try:
            os.kill(child_pid, signal.SIGKILL)
        except ProcessLookupError:
            pass
    shutil.rmtree(dependencies)
    shutil.rmtree(scratch)
