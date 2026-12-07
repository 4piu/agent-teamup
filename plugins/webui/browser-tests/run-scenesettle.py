#!/usr/bin/env python3
"""Bounded real-server SCENESETTLE runner; product binaries embed committed shipping assets."""
import argparse, hashlib, json, os, pathlib, shutil, subprocess, time
p=argparse.ArgumentParser();p.add_argument('--head',required=True);p.add_argument('--binaries',type=pathlib.Path,required=True);p.add_argument('--scratch',type=pathlib.Path,required=True);p.add_argument('--evidence',type=pathlib.Path,required=True);p.add_argument('--node-modules',type=pathlib.Path,required=True);p.add_argument('--grep',default='the first unread stays at the top of the view once the opening settles');p.add_argument('--project');a=p.parse_args()
work=pathlib.Path(__file__).resolve().parents[3];a.binaries=a.binaries.resolve();a.scratch=a.scratch.resolve();a.evidence=a.evidence.resolve();a.node_modules=a.node_modules.resolve()
def resources():return dict(load=os.getloadavg()[0],ram=int(next(x.split()[1] for x in pathlib.Path('/proc/meminfo').read_text().splitlines() if x.startswith('MemAvailable:')))*1024,disk=shutil.disk_usage(a.scratch.parent).free)
def allowed(r):return r['load']<12 and r['ram']>=4e9 and r['disk']>=5e9
assert allowed(resources()),'resource floor not met'
a.scratch.mkdir(parents=True,exist_ok=False);a.evidence.mkdir(parents=True,exist_ok=True);(a.evidence/'cases').mkdir(exist_ok=True)
for name in ['home','config','cache','data','state','runtime','tmp','rooms']:(a.scratch/name).mkdir()
(work/'plugins/webui/node_modules').mkdir(exist_ok=True)
name='tess-scenesettle-'+hashlib.sha256(str(a.scratch).encode()).hexdigest()[:10]
env={'HOME':'/s/home','XDG_CONFIG_HOME':'/s/config','XDG_CACHE_HOME':'/s/cache','XDG_DATA_HOME':'/s/data','XDG_STATE_HOME':'/s/state','XDG_RUNTIME_DIR':'/s/runtime','TMPDIR':'/s/tmp','PLAYWRIGHT_BROWSERS_PATH':'/ms-playwright','TEAMUP_REAL_BROWSER_MANAGER_BIN':'/inputs/teamup','TEAMUP_REAL_BROWSER_CORE_BIN':'/inputs/teamup-core','TEAMUP_REAL_BROWSER_WEBUI_BIN':'/inputs/teamup-webui','TEAMUP_BROWSER_HOST_BIN':'/inputs/teamup-fu-fixture-service','TEAMUP_REAL_BROWSER_SCRATCH_ROOT':'/s/rooms','TEAMUP_REAL_BROWSER_EVIDENCE_ROOT':'/evidence/cases','TEAMUP_REAL_BROWSER_PRODUCT_PLUGIN_ROOT':'/w/plugins/webui','TEAMUP_REAL_BROWSER_PRODUCT_HEAD':a.head,'SCENESETTLE_OUTPUT':'/evidence/results','SCENESETTLE_REPORT':'/evidence/results.json','SCENESETTLE_RUNS':os.environ.get('SCENESETTLE_RUNS','50'),'SCENESETTLE_HOLD':os.environ.get('SCENESETTLE_HOLD','500')}
cmd=['docker','run','--rm','--init','--name',name,'--network','host','--user',str(os.getuid())+':'+str(os.getgid()),'--cpus','4','--memory','8g','--shm-size','1g','-v',str(work)+':/w:ro','-v',str(a.node_modules)+':/w/plugins/webui/node_modules:ro','-v',str(a.binaries)+':/inputs:ro','-v',str(a.scratch)+':/s','-v',str(a.evidence)+':/evidence','-w','/w/plugins/webui']
for k,v in env.items():cmd+=['-e',k+'='+v]
cmd+=['mcr.microsoft.com/playwright:v1.63.0-noble','node','node_modules/@playwright/test/cli.js','test','--config','browser-tests/playwright.scenesettle.config.ts','--grep',a.grep]
if a.project:cmd+=['--project',a.project]
(a.evidence/'command.json').write_text(json.dumps(cmd,indent=2));hashes={f.name:hashlib.sha256(f.read_bytes()).hexdigest() for f in a.binaries.iterdir() if f.is_file()};start=time.time();samples=[];abort=None
with (a.evidence/'run.log').open('w') as log:
 process=subprocess.Popen(cmd,stdout=log,stderr=subprocess.STDOUT)
 while process.poll() is None:
  r=resources();samples.append(r)
  if not allowed(r):abort=r;subprocess.run(['docker','stop','--time','5',name]);break
  time.sleep(2)
 code=process.wait()
(a.evidence/'manifest.json').write_text(json.dumps(dict(head=a.head,binaries=hashes,wall_s=time.time()-start,exit=code,resources=samples,abort=abort,container=name),indent=2));raise SystemExit(code)
