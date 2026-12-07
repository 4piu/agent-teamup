#!/usr/bin/env python3
"""Build candidate Go consumers of committed shipping assets; run real rooms."""
import argparse, hashlib, json, os, pathlib, shutil, subprocess, time, socket
import yaml
p=argparse.ArgumentParser()
for name in ['head','scratch','evidence','node-modules','interface']:p.add_argument('--'+name,required=True)
p.add_argument('--grep');a=p.parse_args();repo=pathlib.Path(__file__).resolve().parents[2]
for key in ['scratch','evidence','node_modules','interface']:setattr(a,key,pathlib.Path(getattr(a,key)).resolve())
assert not a.scratch.exists(),'scratch must be new'
assert a.node_modules.is_dir() and a.interface.is_file()
a.head=subprocess.check_output(['git','rev-parse',a.head],cwd=repo,text=True).strip()
assert subprocess.check_output(['git','rev-parse','HEAD'],cwd=repo,text=True).strip()==a.head,'run from requested head'
def resources():return {'load':os.getloadavg()[0],'ram':int(next(x.split()[1] for x in pathlib.Path('/proc/meminfo').read_text().splitlines() if x.startswith('MemAvailable:')))*1024,'disk':shutil.disk_usage(a.scratch.parent).free}
def allowed(r):return r['load']<12 and r['ram']>=4e9 and r['disk']>=5e9
assert allowed(resources()),'resource floor not met'
a.scratch.mkdir(parents=True,mode=0o700);a.evidence.mkdir(parents=True,exist_ok=True);(a.evidence/'cases').mkdir(exist_ok=True)
for name in ['home','config','cache','data','state','runtime','tmp','rooms','inputs']:(a.scratch/name).mkdir()
(a.scratch/'inputs/interface.json').write_text(json.dumps(yaml.safe_load(a.interface.read_text())))
manifest={'head':a.head,'interface_sha256':hashlib.sha256(a.interface.read_bytes()).hexdigest(),'started':time.time(),'gates':[]}
build_env={k:v for k,v in os.environ.items() if not k.startswith(('TEAMUP_','OPENCODE','CLAUDE_CODE_'))};build_env.update(GOWORK='off',GOTOOLCHAIN='local',GOPROXY='off',GOSUMDB='off',TMPDIR=str(a.scratch/'tmp'))
jobs=[('','teamup','./cmd/teamup',[]),('','teamup-core','./cmd/teamup-core',[]),('plugins/webui','teamup-webui','./cmd/teamup-webui',[]),('plugins/session-manager','teamup-session-manager','./cmd/teamup-session-manager',[]),('','fake-claude','./acceptance/followup/fake-claude',['-tags','acceptance']),('','teamup-fu-fixture-service','./acceptance/followup/fixture-service',['-tags','acceptance'])]
name='tess-workerview-'+hashlib.sha256(str(a.scratch).encode()).hexdigest()[:10];created_modules=False;container_started=False
try:
 for cwd,binary,target,flags in jobs:
  cmd=['go','build',*flags,'-o',str(a.scratch/'inputs'/binary),target]
  with (a.evidence/(binary+'-build.log')).open('w') as log:
   log.write('command: '+repr(cmd)+'\ncommit: '+a.head+'\n');log.flush();r=subprocess.run(cmd,cwd=repo/cwd,env=build_env,stdout=log,stderr=subprocess.STDOUT,timeout=180)
  manifest['gates'].append({'command':cmd,'exit':r.returncode})
  if r.returncode:raise SystemExit(r.returncode)
 smoke=['python',str(repo/'acceptance/workerview/check-fake.py'),str(a.scratch/'inputs/fake-claude'),str(a.scratch/'fake-smoke'),str(a.evidence/'fake-smoke.json')]
 subprocess.run(smoke,check=True,timeout=30)
 with socket.socket() as reserve:
  reserve.bind(('127.0.0.1',0));mock_port=reserve.getsockname()[1]
 env={'TEAMUP_MOCK_PORT':str(mock_port),'HOME':'/s/home','XDG_CONFIG_HOME':'/s/config','XDG_CACHE_HOME':'/s/cache','XDG_DATA_HOME':'/s/data','XDG_STATE_HOME':'/s/state','XDG_RUNTIME_DIR':'/s/runtime','TMPDIR':'/s/tmp','PLAYWRIGHT_BROWSERS_PATH':'/ms-playwright','TEAMUP_REAL_BROWSER_MANAGER_BIN':'/s/inputs/teamup','TEAMUP_REAL_BROWSER_CORE_BIN':'/s/inputs/teamup-core','TEAMUP_REAL_BROWSER_WEBUI_BIN':'/s/inputs/teamup-webui','TEAMUP_BROWSER_HOST_BIN':'/s/inputs/teamup-fu-fixture-service','WORKERVIEW_HOST_BIN':'/s/inputs/teamup-session-manager','WORKERVIEW_FAKE_CLAUDE':'/s/inputs/fake-claude','WORKERVIEW_INTERFACE':'/s/inputs/interface.json','TEAMUP_REAL_BROWSER_SCRATCH_ROOT':'/s/rooms','TEAMUP_REAL_BROWSER_EVIDENCE_ROOT':'/evidence/cases','TEAMUP_REAL_BROWSER_PRODUCT_PLUGIN_ROOT':'/w/plugins/webui','TEAMUP_REAL_BROWSER_PRODUCT_HEAD':a.head,'WORKERVIEW_OUTPUT':'/evidence/results','WORKERVIEW_REPORT':'/evidence/results.json'}
 modules=repo/'plugins/webui/node_modules'
 if not modules.exists():modules.mkdir();created_modules=True
 cmd=['docker','run','--rm','--init','--name',name,'--network','host','--user',str(os.getuid())+':'+str(os.getgid()),'--cpus','4','--memory','8g','--shm-size','1g','-v',str(repo)+':/w:ro','-v',str(a.node_modules)+':/w/plugins/webui/node_modules:ro','-v',str(a.scratch)+':/s','-v',str(a.evidence)+':/evidence','-w','/w/plugins/webui']
 for k,v in env.items():cmd+=['-e',k+'='+v]
 cmd+=['mcr.microsoft.com/playwright:v1.63.0-noble','node','node_modules/@playwright/test/cli.js','test','--config','browser-tests/playwright.workerview.config.ts']
 if a.grep:cmd+=['--grep',a.grep]
 (a.evidence/'command.json').write_text(json.dumps(cmd,indent=2));manifest['binaries']={f.name:hashlib.sha256(f.read_bytes()).hexdigest() for f in (a.scratch/'inputs').iterdir()}
 with (a.evidence/'run.log').open('w') as log:
  log.write('command: '+repr(cmd)+'\ncommit: '+a.head+'\n');log.flush();process=subprocess.Popen(cmd,stdout=log,stderr=subprocess.STDOUT);container_started=True;samples=[]
  while process.poll() is None:
   sample=resources();samples.append(sample)
   if not allowed(sample) or time.time()-manifest['started']>1800:
    manifest['abort']=sample;subprocess.run(['docker','stop','--time','5',name]);break
   time.sleep(2)
  manifest['exit']=process.wait();manifest['resources']=samples
 raise SystemExit(manifest['exit'])
finally:
 if container_started:
  check=subprocess.run(['docker','inspect',name],stdout=subprocess.DEVNULL,stderr=subprocess.DEVNULL)
  if check.returncode==0:subprocess.run(['docker','stop','--time','5',name],check=True)
 if created_modules:(repo/'plugins/webui/node_modules').rmdir()
 shutil.rmtree(a.scratch);manifest['scratch_removed']=not a.scratch.exists();manifest['finished']=time.time();manifest['Cleanup']='Owned container stopped, scratch removed; evidence retained through installation smoke.'
 (a.evidence/'manifest.json').write_text(json.dumps(manifest,indent=2))
