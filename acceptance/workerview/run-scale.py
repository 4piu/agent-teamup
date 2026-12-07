#!/usr/bin/env python3
"""Build the history reader from the exact candidate source and run it read-only.
No native application runs. No original history content is saved in evidence.
"""
import argparse, json, os, pathlib, shutil, subprocess, time
p=argparse.ArgumentParser()
p.add_argument('--head',required=True);p.add_argument('--scratch',type=pathlib.Path,required=True);p.add_argument('--evidence',type=pathlib.Path,required=True)
p.add_argument('--inputs',type=pathlib.Path,required=True,help='JSON array: App, Home, Subject, Folder, Path for the two probe histories')
a=p.parse_args();repo=pathlib.Path(__file__).resolve().parents[2];a.scratch=a.scratch.resolve();a.evidence=a.evidence.resolve()
assert not a.scratch.exists(), 'scratch must be new'
a.evidence.mkdir(parents=True,exist_ok=True);a.scratch.mkdir(parents=True,mode=0o700)
head=subprocess.check_output(['git','rev-parse',a.head],cwd=repo,text=True).strip()
inputs=json.loads(a.inputs.read_text());assert {x['App'] for x in inputs}=={'Claude Code','Codex'}
manifest={'head':head,'command':['go','build','-o','scale-reader','./cmd/workerview-scale'],'inputs_metadata':[],'started':time.time()}
try:
 source=a.scratch/'source';source.mkdir()
 archive=subprocess.Popen(['git','archive',head],cwd=repo,stdout=subprocess.PIPE)
 subprocess.run(['tar','-x','-C',str(source)],stdin=archive.stdout,check=True);archive.stdout.close();assert archive.wait()==0
 dest=source/'plugins/session-manager/cmd/workerview-scale';dest.mkdir()
 shutil.copyfile(repo/'acceptance/workerview/scale-reader.go.txt',dest/'main.go')
 env={k:v for k,v in os.environ.items() if not k.startswith(('TEAMUP_','OPENCODE','CLAUDE_CODE_'))}
 env.update(GOWORK='off',GOTOOLCHAIN='local',GOPROXY='off',GOSUMDB='off')
 binary=a.scratch/'scale-reader'
 cmd=['go','build','-o',str(binary),'./cmd/workerview-scale']
 with (a.evidence/'build.log').open('w') as f:
  f.write('command: '+repr(cmd)+'\ncommit: '+head+'\n');f.flush()
  build=subprocess.run(cmd,cwd=source/'plugins/session-manager',env=env,stdout=f,stderr=subprocess.STDOUT,timeout=120)
 manifest['build_exit']=build.returncode
 if build.returncode:raise SystemExit(build.returncode)
 for v in inputs:
  s=pathlib.Path(v['Path']).stat();manifest['inputs_metadata'].append({'app':v['App'],'path':v['Path'],'size':s.st_size,'mtime_ns':s.st_mtime_ns})
 result=subprocess.run([str(binary)],input=json.dumps(inputs),text=True,stdout=subprocess.PIPE,stderr=subprocess.PIPE,env=env,timeout=40)
 (a.evidence/'measurements.json').write_text(result.stdout);(a.evidence/'reader.stderr').write_text(result.stderr);manifest['run_exit']=result.returncode
 raise SystemExit(result.returncode)
finally:
 shutil.rmtree(a.scratch);manifest['scratch_removed']=not a.scratch.exists();manifest['finished']=time.time();manifest['Cleanup']='Source archive and helper binary removed; measurements retained through installation smoke.'
 (a.evidence/'manifest.json').write_text(json.dumps(manifest,indent=2))
