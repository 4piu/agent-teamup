#!/usr/bin/env python3
"""Transparent native-app recorder; records methods/IDs, never prompt bodies."""
import json, os, pathlib, subprocess, sys, threading, time
root=pathlib.Path(__file__).resolve().parent
signedout=(root/'signed-out').exists()
def record(**kw):
    with (root/'native-events.jsonl').open('a') as f:
        f.write(json.dumps(dict(at=time.time(),pid=os.getpid(),signed_out=signedout,**kw))+'\n')
env=os.environ.copy()
if signedout:
    home=root/'empty-home';home.mkdir(exist_ok=True)
    env={'HOME':str(home),'PATH':os.environ['PATH'],'LANG':'C.UTF-8','XDG_CONFIG_HOME':str(home/'config'),'XDG_DATA_HOME':str(home/'data'),'XDG_STATE_HOME':str(home/'state'),'XDG_CACHE_HOME':str(home/'cache')}
record(event='launch',args=sys.argv[1:])
if sys.argv[1:]!=['acp']:
    os.execve('/home/foo/.local/bin/agy',['/home/foo/.local/bin/agy',*sys.argv[1:]],env)
p=subprocess.Popen(['/home/foo/.local/bin/agy','acp'],env=env,stdin=subprocess.PIPE,stdout=subprocess.PIPE)
def incoming():
    for line in sys.stdin.buffer:
        try:
            r=json.loads(line)
            if 'method' in r:record(event='request',method=r['method'],session=r.get('params',{}).get('sessionId'))
        except Exception:pass
        try:p.stdin.write(line);p.stdin.flush()
        except BrokenPipeError:return
    p.stdin.close()
threading.Thread(target=incoming,daemon=True).start()
try:
    for line in p.stdout:
        try:
            r=json.loads(line);v=r.get('result',{})
            if isinstance(v,dict) and ('sessionId' in v or 'stopReason' in v):record(event='answer',session=v.get('sessionId'),stop_reason=v.get('stopReason'))
            if r.get('method')=='session/update':record(event='update',session=r.get('params',{}).get('sessionId'),kind=r.get('params',{}).get('update',{}).get('sessionUpdate'))
        except Exception:pass
        sys.stdout.buffer.write(line);sys.stdout.buffer.flush()
finally:
    if p.poll() is None:p.terminate()
    try:p.wait(timeout=3)
    except subprocess.TimeoutExpired:p.kill();p.wait()
sys.exit(p.returncode)
