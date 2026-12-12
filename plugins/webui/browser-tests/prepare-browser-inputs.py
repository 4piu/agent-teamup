from pathlib import Path
import os,subprocess,json,shutil,hashlib
import sys
W=Path(sys.argv[1]).resolve();P=W/'plugins/webui';S=Path(sys.argv[2]).resolve();I=S/'inputs';O=P/'test-results'
env={k:v for k,v in os.environ.items() if not k.startswith('TEAMUP_')};env.update(CGO_ENABLED='0',GOMAXPROCS='2',GOTMPDIR=str(S/'tmp'))
(I/'session-manager').mkdir(exist_ok=True)
(I/'assets-missing.go').write_text('package webui\nimport "embed"\nvar assets embed.FS\n')
(I/'assetless-overlay.json').write_text(json.dumps({'Replace':{str(P/'assets.go'):str(I/'assets-missing.go')}}))
builds=[(W,'fake-claude','./acceptance/followup/fake-claude',['-tags=acceptance']),(W,'teamup','./cmd/teamup',[]),(W,'teamup-core','./cmd/teamup-core',[]),(P,'teamup-webui','./cmd/teamup-webui',[]),(W,'teamup-fu-fixture-service','./acceptance/followup/fixture-service',['-tags=acceptance']),(W/'plugins/session-manager','session-manager/teamup-session-manager','./cmd/teamup-session-manager',[]),(P,'clock-webui','./browser-tests/plainwords-clock',[]),(P,'missing-webui','./cmd/teamup-webui',['-overlay',str(I/'assetless-overlay.json')])]
with (O/'build.log').open('w') as log:
 for cwd,target,source,flags in builds:
  cmd=['go','build','-p=2',*flags,'-o',str(I/target),source];log.write(repr(cmd)+'\n');log.flush();subprocess.run(cmd,cwd=cwd,env=env,stdout=log,stderr=subprocess.STDOUT,check=True)
 cmd=['go','test','-c','-p=2','-tags=acceptance','-o',str(I/'plainwords-host-test'),'./internal/worker'];log.write(repr(cmd)+'\n');log.flush();subprocess.run(cmd,cwd=W/'plugins/session-manager',env=env,stdout=log,stderr=subprocess.STDOUT,check=True)
for name in ['manifest.json','THIRD_PARTY_NOTICES.txt','schemas','config-defaults']:
 src=W/'plugins/session-manager'/name;dst=I/'session-manager'/name
 if src.is_dir():shutil.copytree(src,dst,dirs_exist_ok=True)
 else:shutil.copy2(src,dst)
(O/'input-hashes.json').write_text(json.dumps({str(p.relative_to(I)):hashlib.sha256(p.read_bytes()).hexdigest() for p in I.rglob('*') if p.is_file()},indent=2))
print('Exact-candidate fixture inputs built',flush=True)
