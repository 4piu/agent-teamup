#!/usr/bin/env python3
"""Run AT-348 model-free real-process cases once, preserving first failures."""
import argparse, hashlib, json, os, shutil, signal, subprocess, time, tempfile
from pathlib import Path
p=argparse.ArgumentParser()
p.add_argument('--product-base',required=True)
p.add_argument('--evidence',required=True)
a=p.parse_args()
repo=Path(__file__).resolve().parents[2]
head=subprocess.check_output(['git','rev-parse','HEAD'],cwd=repo,text=True).strip()
base=subprocess.check_output(['git','rev-parse',a.product_base],cwd=repo,text=True).strip()
changed=subprocess.check_output(['git','diff','--name-only',base,head],cwd=repo,text=True).splitlines()
assert all(x.startswith('acceptance/at348/') for x in changed),'test-only overlay required'
assert not subprocess.check_output(['git','status','--porcelain'],cwd=repo,text=True).strip(),'commit checkpoint first'
evidence=Path(a.evidence).resolve();evidence.mkdir(parents=True,exist_ok=False)
scratch=Path(tempfile.mkdtemp(prefix='a348b-',dir='/var/tmp'))
(scratch/'tmp').mkdir()
(scratch/'rooms').mkdir()
def resources():
 return {'at':time.time(),'load':os.getloadavg()[0],'memory':int(next(x.split()[1] for x in Path('/proc/meminfo').read_text().splitlines() if x.startswith('MemAvailable:')))*1024,'disk':shutil.disk_usage(scratch).free}
def good(r): return r['load']<8 and r['memory']>=4_000_000_000 and r['disk']>=5_000_000_000
initial=resources();assert good(initial),initial
manifest={'head':head,'product_base':base,'model_turns':0,'retries':0,'preflight':initial,'resources':[],'commands':[],'verdict':'not-run'}
env={k:v for k,v in os.environ.items() if not k.startswith(('TEAMUP_','CLAUDE_','CODEX_'))}
env.update(GOMAXPROCS='2',GOWORK='off',GOTOOLCHAIN='local',GOPROXY='off',GOSUMDB='off',CGO_ENABLED='0',GOTMPDIR=str(scratch/'tmp'),AT348_CORE=str(scratch/'teamup-core'),AT348_ENTRY=str(scratch/'teamup'),AT348_ROOMS=str(scratch/'rooms'))
status=2
try:
 for label,cmd in [('entry',['go','build','-p=2','-o',env['AT348_ENTRY'],'./cmd/teamup']),('build',['go','build','-p=2','-o',env['AT348_CORE'],'./cmd/teamup-core']),('cases',['go','test','-p=2','-tags','acceptance','-count=1','-timeout=4m','-run','^Test(A1HooksRealConnector|A3TmuxInjection|A9InstallUninstall)$','-v','./acceptance/at348'])]:
  if label=='cases':manifest['binary_sha256']=hashlib.sha256(Path(env['AT348_CORE']).read_bytes()).hexdigest()
  with (evidence/(label+'.log')).open('w') as log:
   log.write('head: '+head+'\nproduct_base: '+base+'\ncommand: '+repr(cmd)+'\n');log.flush()
   proc=subprocess.Popen(cmd,cwd=repo,env=env,stdout=log,stderr=subprocess.STDOUT,start_new_session=True)
   while proc.poll() is None:
    r=resources();manifest['resources'].append(r)
    if not good(r):
     manifest['setup_failure']='resource floor crossed';os.killpg(proc.pid,signal.SIGTERM)
     try:proc.wait(10)
     except subprocess.TimeoutExpired:os.killpg(proc.pid,signal.SIGKILL)
     break
    time.sleep(1)
   status=proc.wait()
  manifest['commands'].append({'argv':cmd,'exit':status})
  if status:manifest['verdict']='setup-failure' if label in ('entry','build') or manifest.get('setup_failure') else 'fail';break
 else:manifest['verdict']='pass'
finally:
 cleanup=[]
 for room in (scratch/'rooms').glob('a348-*'):
  socket=room/'tmux.sock'
  if socket.exists():subprocess.run(['tmux','-S',str(socket),'kill-server'],capture_output=True)
  core=room/'project/.teamup/programs/core/teamup-core'
  if core.exists():
   re=dict(env,HOME=str(room/'home'),XDG_CONFIG_HOME=str(room/'config'),XDG_DATA_HOME=str(room/'data'),XDG_STATE_HOME=str(room/'state'),XDG_RUNTIME_DIR=str(room/'run'),TMPDIR=str(room/'tmp'))
   stopped=subprocess.run([str(core),'server','down','--force'],cwd=room/'project',env=re,capture_output=True,text=True,timeout=20)
   cleanup.append({'room':str(room),'shutdown_exit':stopped.returncode})
 manifest['room_cleanup']=cleanup
 if all(x['shutdown_exit']==0 for x in cleanup):shutil.rmtree(scratch)
 else:manifest['scratch_retained']=str(scratch)
 manifest['exit']=status;manifest['cleanup']='Owned build directory removed; each test stops its own scratch server and tmux server. Logs retained.'
 (evidence/'manifest.json').write_text(json.dumps(manifest,indent=2))
 print(json.dumps({'evidence':str(evidence),'verdict':manifest['verdict'],'exit':status}))
raise SystemExit(status)
