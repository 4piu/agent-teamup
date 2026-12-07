#!/usr/bin/env python3
"""Verify the scripted app produces the required worker events without a model or UI."""
import json, os, pathlib, select, shutil, subprocess, sys, time
binary,root,evidence=map(pathlib.Path,sys.argv[1:]);root.mkdir();(root/'bin').mkdir();shutil.copy(binary,root/'bin/claude');(root/'home').mkdir();(root/'work').mkdir()
env={k:v for k,v in os.environ.items() if not k.startswith(('TEAMUP_','CLAUDE_','CODEX_','OPENCODE'))};env['HOME']=str(root/'home')
session='11111111-1111-4111-8111-111111111111';frames=[];p=None
try:
 p=subprocess.Popen([str(root/'bin/claude'),'--session-id',session],cwd=root/'work',env=env,stdin=subprocess.PIPE,stdout=subprocess.PIPE,stderr=subprocess.PIPE,text=True,bufsize=1)
 p.stdin.write(json.dumps({'type':'user','uuid':'wv-smoke','message':{'role':'user','content':'(WORKERVIEW)'}})+'\n');p.stdin.flush()
 # Binary stdout is line buffered by the Go encoder. A reader thread avoids
 # Python TextIOWrapper's buffered-data/select mismatch.
 import queue,threading
 q=queue.Queue()
 def collect():
  for line in p.stdout:q.put(json.loads(line))
 threading.Thread(target=collect,daemon=True).start()
 deadline=time.time()+15
 while time.time()<deadline:
  f=q.get(timeout=max(.1,deadline-time.time()));frames.append(f)
  tools=f.get('message',{}).get('content',[])
  if isinstance(tools,list):
   for b in tools:
    if b.get('name')=='Bash':
     (root/'bin/records/workerview--edit').write_text('')
    if b.get('name')=='Write':
     (root/'bin/records/workerview--finish').write_text('')
  if f.get('type')=='result':break
 assert frames[-1].get('type')=='result'
 p.stdin.close();assert p.wait(timeout=5)==0
 assert (root/'work/workerview.txt').read_text()=='WORKERVIEW_EDIT'
 files=list((root/'home/.claude/projects').glob('*/*.jsonl'));assert len(files)==1
 history=[json.loads(x) for x in files[0].read_text().splitlines()]
 calls=[b for f in history for b in (f.get('message',{}).get('content',[]) if isinstance(f.get('message',{}).get('content'),list) else []) if b.get('type')=='tool_use']
 results=[b for f in history for b in (f.get('message',{}).get('content',[]) if isinstance(f.get('message',{}).get('content'),list) else []) if b.get('type')=='tool_result']
 assert [c['name'] for c in calls]==['Bash','Write']
 assert {r['tool_use_id'] for r in results}=={c['id'] for c in calls}
 assert results[0]['content']=='WORKERVIEW_SHELL' and not results[0]['is_error'] and not results[1]['is_error']
 evidence.write_text(json.dumps({'frames':frames,'history':history,'shell_actual_output':results[0]['content'],'edit_actual_content':'WORKERVIEW_EDIT','native_process_exit':p.returncode},indent=2))
finally:
 if p and p.poll() is None:p.kill();p.wait(timeout=5)
 shutil.rmtree(root)
