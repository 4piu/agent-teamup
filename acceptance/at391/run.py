#!/usr/bin/env python3
"""Exact-head A-1..A-5; tester overlay is restricted to acceptance/at391.
Owns a source archive, disposable homes, binaries, one container and heavy lock.
"""
import argparse, hashlib, json, os, pathlib, shutil, socket, subprocess, time
p=argparse.ArgumentParser()
for name in ['head','scratch','evidence','node-modules']:p.add_argument('--'+name,required=True)
p.add_argument('--only',choices=['reader','browser','all'],default='all')
a=p.parse_args();repo=pathlib.Path(__file__).resolve().parents[2]
for key in ['scratch','evidence','node_modules']:setattr(a,key,pathlib.Path(getattr(a,key)).resolve())
head=subprocess.check_output(['git','rev-parse',a.head],cwd=repo,text=True).strip();tester=subprocess.check_output(['git','rev-parse','HEAD'],cwd=repo,text=True).strip()
assert not a.scratch.exists(),'scratch must be new';assert a.node_modules.is_dir()
def resources():return dict(load=os.getloadavg()[0],ram=int(next(l.split()[1] for l in pathlib.Path('/proc/meminfo').read_text().splitlines() if l.startswith('MemAvailable:')))*1024,disk=shutil.disk_usage(a.scratch.parent).free)
r=resources();assert r['load']<8 and r['ram']>=4e9 and r['disk']>=5e9,r
lock=pathlib.Path('/home/foo/Documents/Project/teamup-work/logs/delivery/heavy.lock')
owner=f'Tess AT-391 PID {os.getpid()}\n'
if a.only!='reader':
 try:lock.mkdir()
 except FileExistsError:raise SystemExit('Heavy lock busy: '+(lock/'owner').read_text())
 (lock/'owner').write_text(owner)
a.evidence.mkdir(parents=True,exist_ok=True);(a.evidence/'cases').mkdir(exist_ok=True);a.scratch.mkdir(mode=0o700)
manifest=dict(product_head=head,tester_head=tester,command=list(__import__('sys').argv),started=time.time(),start_resources=r,gates=[])
name='tess-at391-'+hashlib.sha256(str(a.scratch).encode()).hexdigest()[:10];container=False
try:
 source=a.scratch/'source';source.mkdir();archive=subprocess.Popen(['git','archive',head],cwd=repo,stdout=subprocess.PIPE)
 subprocess.run(['tar','-x','-C',str(source)],stdin=archive.stdout,check=True);archive.stdout.close();assert archive.wait()==0
 overlay=source/'acceptance/at391';shutil.copytree(repo/'acceptance/at391',overlay,dirs_exist_ok=True,ignore=shutil.ignore_patterns('__pycache__'))
 manifest['tester_files']={f.name:hashlib.sha256(f.read_bytes()).hexdigest() for f in overlay.iterdir() if f.is_file()}
 for directory in ['home','config','cache','data','state','runtime','tmp','rooms','inputs','reader-home']:(a.scratch/directory).mkdir()
 env={k:v for k,v in os.environ.items() if not k.startswith(('TEAMUP_','OPENCODE','CLAUDE_CODE_'))};env.update(GOWORK='off',GOTOOLCHAIN='local',GOPROXY='off',GOSUMDB='off',TMPDIR=str(a.scratch/'tmp'),GOMAXPROCS='2')
 jobs=[]
 if a.only in ['reader','all']:
  dest=source/'plugins/session-manager/cmd/at391-reader';dest.mkdir();shutil.copyfile(overlay/'reader.go.txt',dest/'main.go');jobs.append(('plugins/session-manager','reader','./cmd/at391-reader'))
 if a.only in ['browser','all']:jobs += [('', 'teamup','./cmd/teamup'),('','teamup-core','./cmd/teamup-core'),('plugins/webui','teamup-webui','./cmd/teamup-webui'),('plugins/session-manager','teamup-session-manager','./cmd/teamup-session-manager')]
 for cwd,binary,target in jobs:
  cmd=['go','build','-p=2','-o',str(a.scratch/'inputs'/binary),target]
  with (a.evidence/(binary+'-build.log')).open('w') as log:
   log.write('command: '+repr(cmd)+'\nproduct commit: '+head+'\ntester commit: '+tester+'\n');log.flush();result=subprocess.run(cmd,cwd=source/cwd,env=env,stdout=log,stderr=subprocess.STDOUT,timeout=240)
  manifest['gates'].append(dict(binary=binary,exit=result.returncode));assert result.returncode==0,f'{binary} setup build failed'
 exits=[]
 if a.only in ['reader','all']:
  cmd=['python3',str(overlay/'check-reader.py'),str(a.scratch/'inputs/reader'),str(a.scratch/'reader-home'),str(overlay/'sample.jsonl'),str(a.evidence/'reader-results.json')]
  with (a.evidence/'reader.log').open('w') as log:
   log.write('command: '+repr(cmd)+'\nproduct commit: '+head+'\ntester commit: '+tester+'\n');log.flush();result=subprocess.run(cmd,env=env,stdout=log,stderr=subprocess.STDOUT,timeout=60)
  manifest['reader_exit']=result.returncode;exits.append(result.returncode)
 if a.only in ['browser','all']:
  shutil.copyfile(overlay/'browser.case.ts',source/'plugins/webui/browser-tests/at391.case.ts');shutil.copyfile(overlay/'browser.config.ts',source/'plugins/webui/browser-tests/playwright.at391.config.ts');(source/'plugins/webui/node_modules').mkdir(exist_ok=True)
  with socket.socket() as s:s.bind(('127.0.0.1',0));port=s.getsockname()[1]
  ce={'TEAMUP_MOCK_PORT':str(port),'HOME':'/s/home','XDG_CONFIG_HOME':'/s/config','XDG_CACHE_HOME':'/s/cache','XDG_DATA_HOME':'/s/data','XDG_STATE_HOME':'/s/state','XDG_RUNTIME_DIR':'/s/runtime','TMPDIR':'/s/tmp','PLAYWRIGHT_BROWSERS_PATH':'/ms-playwright','TEAMUP_W6_MANAGER_BIN':'/s/inputs/teamup','TEAMUP_W6_CORE_BIN':'/s/inputs/teamup-core','TEAMUP_W6_WEBUI_BIN':'/s/inputs/teamup-webui','WORKERVIEW_HOST_BIN':'/s/inputs/teamup-session-manager','TEAMUP_W6_SCRATCH_ROOT':'/s/rooms','TEAMUP_W6_EVIDENCE_ROOT':'/evidence/cases','TEAMUP_W6_PRODUCT_PLUGIN_ROOT':'/w/plugins/webui','TEAMUP_W6_PRODUCT_HEAD':head,'WORKERVIEW_OUTPUT':'/evidence/results','WORKERVIEW_REPORT':'/evidence/results.json'}
  cmd=['docker','run','--rm','--init','--name',name,'--network','host','--user',f'{os.getuid()}:{os.getgid()}','--cpus','2','--memory','8g','--shm-size','1g','-v',f'{source}:/w:ro','-v',f'{a.node_modules}:/w/plugins/webui/node_modules:ro','-v',f'{a.scratch}:/s','-v',f'{a.evidence}:/evidence','-w','/w/plugins/webui']
  for k,v in ce.items():cmd += ['-e',k+'='+v]
  cmd += ['mcr.microsoft.com/playwright:v1.63.0-noble','node','node_modules/@playwright/test/cli.js','test','--config','browser-tests/playwright.at391.config.ts']
  (a.evidence/'browser-command.json').write_text(json.dumps(cmd,indent=2));manifest['container']=name
  with (a.evidence/'browser.log').open('w') as log:
   log.write('command: '+repr(cmd)+'\nproduct commit: '+head+'\ntester commit: '+tester+'\n');log.flush();run=subprocess.Popen(cmd,stdout=log,stderr=subprocess.STDOUT);container=True;samples=[]
   while run.poll() is None:
    r=resources();samples.append(r)
    if r['load']>=12 or r['ram']<4e9 or r['disk']<5e9 or time.time()-manifest['started']>1200:
     manifest['setup_abort']=r;subprocess.run(['docker','stop','--time','5',name]);break
    time.sleep(2)
   manifest['browser_exit']=run.wait();manifest['resources']=samples;exits.append(manifest['browser_exit'])
 raise SystemExit(1 if any(exits) else 0)
finally:
 if container and subprocess.run(['docker','inspect',name],stdout=subprocess.DEVNULL,stderr=subprocess.DEVNULL).returncode==0:subprocess.run(['docker','stop','--time','5',name],check=True)
 shutil.rmtree(a.scratch);manifest['finished']=time.time();manifest['Cleanup']='Owned container ended; source archive, binaries and disposable homes removed. Tests-first worktree and evidence retained until landing/smoke.'
 (a.evidence/'manifest.json').write_text(json.dumps(manifest,indent=2))
 if a.only!='reader':
  assert (lock/'owner').read_text()==owner,'Lock ownership changed; refusing removal';shutil.rmtree(lock)
