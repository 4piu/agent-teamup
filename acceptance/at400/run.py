#!/usr/bin/env python3
"""Run the error-report cases against a real scratch room and isolated loopback HTTPS ingest."""
import argparse, hashlib, json, os, pathlib, shutil, socket, subprocess, time
p=argparse.ArgumentParser()
for name in ['head','scratch','evidence','node-modules']:p.add_argument('--'+name,required=True)
p.add_argument('--csp-baseline')
p.add_argument('--grep', help='Select only the named browser cases for a scoped follow-up.')
a=p.parse_args();repo=pathlib.Path(__file__).resolve().parents[2]
for key in ['scratch','evidence','node_modules']:setattr(a,key,pathlib.Path(getattr(a,key)).resolve())
head=subprocess.check_output(['git','rev-parse',a.head],cwd=repo,text=True).strip();tester=subprocess.check_output(['git','rev-parse','HEAD'],cwd=repo,text=True).strip()
assert not a.scratch.exists(),'scratch must be new';assert a.node_modules.is_dir()
def resources():return dict(load=os.getloadavg()[0],ram=int(next(l.split()[1] for l in pathlib.Path('/proc/meminfo').read_text().splitlines() if l.startswith('MemAvailable:')))*1024,disk=shutil.disk_usage(a.scratch.parent).free)
r=resources();assert r['load']<8 and r['ram']>=4e9 and r['disk']>=5e9,r
a.evidence.mkdir(parents=True,exist_ok=True);(a.evidence/'cases').mkdir(exist_ok=True);a.scratch.mkdir(mode=0o700)
manifest=dict(product_head=head,tester_head=tester,command=list(__import__('sys').argv),started=time.time(),start_resources=r,gates=[])
name='tess-at400-'+hashlib.sha256(str(a.scratch).encode()).hexdigest()[:10];container=False
try:
 source=a.scratch/'source';source.mkdir();archive=subprocess.Popen(['git','archive',head],cwd=repo,stdout=subprocess.PIPE)
 subprocess.run(['tar','-x','-C',str(source)],stdin=archive.stdout,check=True);archive.stdout.close();assert archive.wait()==0
 browser=source/'plugins/webui/browser-tests'
 for filename in ['at400-error-reports.case.ts','playwright.at400.config.ts','w6-real-fixture.ts']:
  shutil.copyfile(repo/'plugins/webui/browser-tests'/filename,browser/filename)
 for directory in ['home','config','cache','data','state','runtime','tmp','rooms','inputs','tls']:(a.scratch/directory).mkdir()
 subprocess.run(['openssl','req','-x509','-newkey','rsa:2048','-nodes','-days','2','-subj','/CN=at400-ingest.test',
   '-addext','subjectAltName=DNS:at400-ingest.test','-keyout',str(a.scratch/'tls/key.pem'),'-out',str(a.scratch/'tls/cert.pem')],
   stdout=subprocess.DEVNULL,stderr=subprocess.DEVNULL,check=True)
 if a.csp_baseline: shutil.copyfile(a.csp_baseline,a.scratch/'inputs/csp-baseline')
 env={k:v for k,v in os.environ.items() if not k.startswith(('TEAMUP_','OPENCODE','CLAUDE_CODE_'))};env.update(GOWORK='off',GOTOOLCHAIN='local',GOPROXY='off',GOSUMDB='off',TMPDIR=str(a.scratch/'tmp'),GOMAXPROCS='2')
 jobs=[('', 'teamup','./cmd/teamup'),('','teamup-core','./cmd/teamup-core'),('plugins/webui','teamup-webui','./cmd/teamup-webui')]
 for cwd,binary,target in jobs:
  cmd=['go','build','-p=2','-o',str(a.scratch/'inputs'/binary),target]
  with (a.evidence/(binary+'-build.log')).open('w') as log:
   log.write('command: '+repr(cmd)+'\nproduct commit: '+head+'\ntester commit: '+tester+'\n');log.flush();result=subprocess.run(cmd,cwd=source/cwd,env=env,stdout=log,stderr=subprocess.STDOUT,timeout=240)
  manifest['gates'].append(dict(binary=binary,exit=result.returncode));assert result.returncode==0,f'{binary} setup build failed'
 (source/'plugins/webui/node_modules').mkdir(exist_ok=True)
 with socket.socket() as sock:
  sock.bind(('127.0.0.1',0))
  port=sock.getsockname()[1]
 ce={'TEAMUP_MOCK_PORT':str(port),'HOME':'/s/home','XDG_CONFIG_HOME':'/s/config','XDG_CACHE_HOME':'/s/cache','XDG_DATA_HOME':'/s/data','XDG_STATE_HOME':'/s/state','XDG_RUNTIME_DIR':'/s/runtime','TMPDIR':'/s/tmp','PLAYWRIGHT_BROWSERS_PATH':'/ms-playwright','TEAMUP_W6_MANAGER_BIN':'/s/inputs/teamup','TEAMUP_W6_CORE_BIN':'/s/inputs/teamup-core','TEAMUP_W6_WEBUI_BIN':'/s/inputs/teamup-webui','TEAMUP_W6_SCRATCH_ROOT':'/s/rooms','TEAMUP_W6_EVIDENCE_ROOT':'/evidence/cases','TEAMUP_W6_PRODUCT_PLUGIN_ROOT':'/w/plugins/webui','TEAMUP_W6_PRODUCT_HEAD':head,'AT400_OUTPUT':'/evidence/results','AT400_REPORT':'/evidence/results.json','SSL_CERT_FILE':'/s/tls/cert.pem','NO_PROXY':'*','HTTP_PROXY':'','HTTPS_PROXY':'','ALL_PROXY':'','AT400_CSP_BASELINE':'/s/inputs/csp-baseline' if a.csp_baseline else ''}
 cmd=['docker','run','--rm','--init','--name',name,'--network','none','--add-host','at400-ingest.test:127.0.0.1','--sysctl','net.ipv4.ip_unprivileged_port_start=0','--user',f'{os.getuid()}:{os.getgid()}','--cpus','2','--memory','6g','--shm-size','1g','-v',f'{source}:/w:ro','-v',f'{a.scratch / "tls/cert.pem"}:/etc/ssl/certs/at400-fixture.pem:ro','-v',f'{a.node_modules}:/w/plugins/webui/node_modules:ro','-v',f'{a.scratch}:/s','-v',f'{a.evidence}:/evidence','-w','/w/plugins/webui']
 for k,v in ce.items():cmd += ['-e',k+'='+v]
 # Read the cgroup counters before Docker removes the container. The wrapper
 # preserves the browser's exit status, including a child killed by OOM.
 measure = """node "$@"
status=$?
cat /sys/fs/cgroup/memory.peak > /s/browser-memory.peak
cat /sys/fs/cgroup/memory.events > /s/browser-memory.events
exit "$status"
"""
 cmd += ['mcr.microsoft.com/playwright:v1.63.0-noble','sh','-c',measure,'at400-browser',
         'node_modules/@playwright/test/cli.js','test','--config','browser-tests/playwright.at400.config.ts']
 if a.grep: cmd.extend(['--grep', a.grep])
 manifest['browser_memory_cap_bytes']=6*1024**3
 browser_start=resources();manifest['browser_start_resources']=browser_start
 assert browser_start['load']<8 and browser_start['ram']>=4e9 and browser_start['disk']>=5e9,browser_start
 (a.evidence/'browser-command.json').write_text(json.dumps(cmd,indent=2));manifest['container']=name
 with (a.evidence/'browser.log').open('w') as log:
  log.write('command: '+repr(cmd)+'\nproduct commit: '+head+'\ntester commit: '+tester+'\n');log.flush();run=subprocess.Popen(cmd,stdout=log,stderr=subprocess.STDOUT);container=True;samples=[]
  while run.poll() is None:
   r=resources();samples.append(r)
   if r['load']>=12 or r['ram']<4e9 or r['disk']<5e9 or time.time()-manifest['started']>1200:
    manifest['setup_abort']=r;subprocess.run(['docker','stop','--time','5',name]);break
   time.sleep(2)
  manifest['browser_exit']=run.wait();manifest['resources']=samples
 raise SystemExit(manifest['browser_exit'])
finally:
 if container and subprocess.run(['docker','inspect',name],stdout=subprocess.DEVNULL,stderr=subprocess.DEVNULL).returncode==0:subprocess.run(['docker','stop','--time','5',name],check=True)
 if container:
  peak=a.scratch/'browser-memory.peak'
  events=a.scratch/'browser-memory.events'
  peak_value=peak.read_text().strip() if peak.exists() else ''
  manifest['browser_peak_memory_bytes']=int(peak_value) if peak_value.isdecimal() else None
  manifest['browser_peak_memory_source']='/sys/fs/cgroup/memory.peak'
  if events.exists():
   manifest['browser_memory_events']={key:int(value) for key,value in
                                      (line.split() for line in events.read_text().splitlines())}
 shutil.rmtree(a.scratch);manifest['finished']=time.time();manifest['Cleanup']='Owned container ended; source archive, binaries and disposable homes removed. Tests-first worktree and evidence retained until landing/smoke.'
 (a.evidence/'manifest.json').write_text(json.dumps(manifest,indent=2))
