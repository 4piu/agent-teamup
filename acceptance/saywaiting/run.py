import concurrent.futures,json,os,subprocess,sys,tempfile,time,shutil,hashlib
from pathlib import Path
repo=Path(__file__).resolve().parents[2]
work=repo.parents[1]
stamp=time.strftime('%Y%m%dT%H%M%SZ',time.gmtime())
logs=work/'logs/saywaiting'/stamp;logs.mkdir(parents=True)
scratch=Path(tempfile.mkdtemp(prefix='sw-',dir='/var/tmp'))
for name in ['bin','tmp','home','rooms']: (scratch/name).mkdir()
env={k:v for k,v in os.environ.items() if not k.startswith(('TEAMUP_','XDG_','CLAUDE_','CODEX_'))}
env.update(CGO_ENABLED='0',GOMAXPROCS='2',GOTMPDIR=str(scratch/'tmp'))
head=subprocess.check_output(['git','rev-parse','HEAD'],cwd=repo,text=True).strip()
assert not subprocess.check_output(['git','status','--porcelain'],cwd=repo,text=True).strip()
container='saywaiting-'+stamp.lower()
manifest={'head':head,'logs':str(logs),'scratch':str(scratch),'retries':0,'case_parallelism':2}
image='mcr.microsoft.com/playwright:v1.63.0-noble'
deps=work.parent/'agent-teamup/plugins/webui/node_modules'
target=repo/'plugins/webui/node_modules';created=False
try:
 mem=int(next(x.split()[1] for x in Path('/proc/meminfo').read_text().splitlines() if x.startswith('MemAvailable:')))*1024
 manifest['preflight']={'memory_available':mem,'load':os.getloadavg()[0],'disk_available':shutil.disk_usage(scratch).free}
 assert mem>=4_000_000_000 and os.getloadavg()[0]<12 and shutil.disk_usage(scratch).free>=5_000_000_000
 assert (deps/'@playwright/test/package.json').exists()
 assert (deps.parent/'package-lock.json').read_bytes()==(target.parent/'package-lock.json').read_bytes()
 if not target.exists():target.mkdir();created=True
 manifest['asset_hashes']={p.name:hashlib.sha256(p.read_bytes()).hexdigest() for p in (repo/'plugins/webui/assets').iterdir() if p.is_file()}
 with (logs/'build.log').open('w') as out:
  for cwd,pkg,name in [(repo,'./cmd/teamup','teamup'),(repo,'./cmd/teamup-core','teamup-core'),(repo/'plugins/webui','./cmd/teamup-webui','teamup-webui'),(repo,'./acceptance/saywaiting/driver','hook-driver')]:
   cmd=['go','build','-p=2','-o',str(scratch/'bin'/name),pkg];out.write(json.dumps(cmd)+'\n');out.flush();subprocess.run(cmd,cwd=cwd,env=env,stdout=out,stderr=subprocess.STDOUT,check=True)
 # Baseline core for the existing-room install arm comes from an exact archive.
 base=scratch/'base';base.mkdir()
 archive=subprocess.Popen(['git','archive','16549d72a6ed3b6e7861a75059326ffae2827ab3'],cwd=repo,stdout=subprocess.PIPE)
 subprocess.run(['tar','-x','-C',str(base)],stdin=archive.stdout,check=True);archive.stdout.close();assert archive.wait()==0
 with (logs/'base-build.log').open('w') as out:subprocess.run(['go','build','-p=2','-o',str(scratch/'bin/base-core'),'./cmd/teamup-core'],cwd=base,env=env,stdout=out,stderr=subprocess.STDOUT,check=True)
 manifest['binary_hashes']={p.name:hashlib.sha256(p.read_bytes()).hexdigest() for p in (scratch/'bin').iterdir()}
 inner='''import os,subprocess
os.umask(0o077)
e=dict(os.environ,TEAMUP_REAL_BROWSER_SCRATCH_ROOT='/s/rooms',TEAMUP_REAL_BROWSER_EVIDENCE_ROOT='/e/rooms',TEAMUP_REAL_BROWSER_OUTPUT_DIR='/e/test-results',PLAYWRIGHT_JSON_OUTPUT_FILE='/e/report.json')
os.mkdir('/e/rooms')
raise SystemExit(subprocess.run(['node','node_modules/@playwright/test/cli.js','test','--config','browser-tests/playwright.saywaiting.config.ts','--reporter=line,json'],env=e).returncode)
'''
 (scratch/'inner.py').write_text(inner)
 runtime={'HOME':'/s/home','TMPDIR':'/s/tmp','PLAYWRIGHT_BROWSERS_PATH':'/ms-playwright','TEAMUP_REAL_BROWSER_MANAGER_BIN':'/s/bin/teamup','TEAMUP_REAL_BROWSER_CORE_BIN':'/s/bin/teamup-core','TEAMUP_REAL_BROWSER_WEBUI_BIN':'/s/bin/teamup-webui','SAYWAITING_DRIVER':'/s/bin/hook-driver','SAYWAITING_BASE_CORE':'/s/bin/base-core','SAYWAITING_CANDIDATE_CORE':'/s/bin/teamup-core','TEAMUP_REAL_BROWSER_PRODUCT_PLUGIN_ROOT':'/w/plugins/webui','TEAMUP_REAL_BROWSER_PRODUCT_HEAD':head}
 cmd=['docker','run','--init','--name',container,'--network','none','--cpus','4','--memory','6g','--shm-size','1g','--user',f'{os.getuid()}:{os.getgid()}','-v',f'{repo}:/w:ro','-v',f'{deps.resolve()}:/w/plugins/webui/node_modules:ro','-v',f'{scratch}:/s','-v',f'{logs}:/e','-w','/w/plugins/webui']
 for k,v in runtime.items():cmd+=['-e',k+'='+v]
 cmd+=[image,'python3','/s/inner.py'];manifest['command']=cmd
 with (logs/'container.log').open('w') as out:
  child=subprocess.Popen(cmd,stdout=out,stderr=subprocess.STDOUT);peak=0;samples=[]
  while child.poll() is None:
   stats=subprocess.run(['docker','exec',container,'cat','/sys/fs/cgroup/memory.peak'],capture_output=True,text=True)
   if stats.returncode==0:peak=max(peak,int(stats.stdout.strip()))
   mem=int(next(x.split()[1] for x in Path('/proc/meminfo').read_text().splitlines() if x.startswith('MemAvailable:')))*1024
   samples.append({'at':time.time(),'load':os.getloadavg()[0],'memory_available':mem})
   if mem<4_000_000_000 or os.getloadavg()[0]>=12:
    manifest['setup_failure']='resource floor during run';subprocess.run(['docker','stop','--time','10',container],stdout=subprocess.DEVNULL)
   time.sleep(1)
  manifest['exit']=child.returncode
 state=json.loads(subprocess.check_output(['docker','inspect',container],text=True))[0]['State']
 manifest['resources']=samples;manifest['memory']={'peak':peak,'limit':6*1024**3,'oom':state['OOMKilled']}
 if state['OOMKilled'] or peak>=.85*6*1024**3:manifest['setup_failure']='container memory margin'
except Exception as e:
 manifest['setup_failure']=repr(e)
finally:
 subprocess.run(['docker','rm','-f',container],stdout=subprocess.DEVNULL,stderr=subprocess.DEVNULL)
 shutil.rmtree(scratch)
 if created:target.rmdir()
 manifest['cleanup']={'scratch_removed':not scratch.exists(),'container_removed':not subprocess.check_output(['docker','ps','-aq','--filter','name=^'+container+'$'],text=True).strip()}
 (logs/'manifest.json').write_text(json.dumps(manifest,indent=2))
 print(json.dumps({'logs':str(logs),'exit':manifest.get('exit'),'setup_failure':manifest.get('setup_failure')}),flush=True)
sys.exit(0 if manifest.get('exit')==0 and not manifest.get('setup_failure') else 1)
