#!/usr/bin/env python3
"""A-1..A-4 at the public adapter seam. Called with an exact-head helper binary."""
import json, os, pathlib, subprocess, sys
binary, home, sample, evidence = map(pathlib.Path, sys.argv[1:])
root=home/'.gemini/antigravity-cli/brain/7feb2913-9f4c-49f3-a328-1a8f1dc67fbd/.system_generated/logs'
root.mkdir(parents=True); path=root/'transcript_full.jsonl'
env={k:v for k,v in os.environ.items() if not k.startswith(('TEAMUP_', 'CLAUDE_CODE_', 'OPENCODE'))};env['HOME']=str(home)
proc=subprocess.Popen([str(binary),str(home)],env=env,stdin=subprocess.PIPE,stdout=subprocess.PIPE,text=True)
results=[]
def read(**query):
 proc.stdin.write(json.dumps(query)+'\n');proc.stdin.flush();reply=json.loads(proc.stdout.readline());assert not reply['error'],reply['error'];return reply['page']
def row(kind,step,**extra):return dict(type=kind,source='MODEL',status='DONE',step_index=step,created_at='2026-11-30T15:00:00Z',**extra)
def write(rows):path.write_text(''.join(json.dumps(r,separators=(',',':'))+'\n' for r in rows))
def tool(step):return row('PLANNER_RESPONSE',step,tool_calls=[{'name':'run_command','args':{'CommandLine':f'echo {step}'}},{'name':'read_file','args':{'path':str(step)}}])
def ids(p):return [i['id'] for i in p['items']]
def a1():
 path.write_bytes(sample.read_bytes());p=read();items=p['items'];assert ids(p)==['s1','s2','s3','s4:0','s4:1','s8:0'],p
 assert [(i['kind'],i.get('text')) for i in items[:3]]==[('prompt',"[person's prompt]"),('prompt','[landed Teamup mail]'),('reply','[assistant reply]')]
 rows=[json.loads(l) for l in sample.read_text().splitlines()];calls=rows[4]['tool_calls']
 for i,n in enumerate([3,4,5]):
  t=items[n]['tool'];call=calls[i] if i<2 else rows[8]['tool_calls'][0]
  assert items[n]['kind']=='tool';assert t['name']==call['name'],t
  assert t['summary']==("printf '[redacted]'" if i==0 else 'mcp_teamup_read_instructions'),t
  assert json.loads(t['input'])==call['args'];assert t['input']==json.dumps(json.loads(t['input']),separators=(',',':'),ensure_ascii=False)
  assert t['status']==['done','failed','running'][i];assert t['output']==['[command output]','[tool error]',''][i]
  assert items[n]['at']==rows[4 if i<2 else 8]['created_at']
 assert p['conversation']=='7feb2913-9f4c-49f3-a328-1a8f1dc67fbd'
 # Malformed/non-object/missing-type and unknown statuses must not hide valid rows.
 with path.open('a') as f:f.write('bad json\n[]\n{"content":"ignored"}\n'+json.dumps(row('USER_INPUT',9,content='valid tail',status_unused='ignored')).replace('"DONE"','"NEW_STATUS"')+'\n')
 assert ids(read())[-1]=='s9'
def a2():
 rows=[];expected=[]
 for n in range(40):
  s=n*4;rows += [row('USER_INPUT',s,content=f'prompt {n}'),tool(s+1),row('GENERIC',s+2,content=f'shell {n}'),row('GENERIC',s+3,content=f'read {n}')];expected += [f's{s}',f's{s+1}:0',f's{s+1}:1']
 write(rows);p=read();collected=[];cursors=set()
 while True:
  assert len(p['items'])<=100;assert len(json.dumps(p['items'],separators=(',',':')).encode())<=192*1024
  pageids=ids(p);assert pageids
  for item in p['items']:
   if item['kind']=='tool':
    assert item['tool']['name'] and item['tool']['status']=='done';stem=item['id'].split(':')[0];assert stem+':0' in pageids and stem+':1' in pageids
  collected=pageids+collected
  if p['older'] is None:break
  assert p['older'] not in cursors;cursors.add(p['older']);p=read(Before=p['older'])
 assert collected==expected and len(set(collected))==120,(len(collected),collected)
def a2_gap():
 # Each result line fits individually; the complete group exceeds 8 MiB.
 write([row('PLANNER_RESPONSE',50,tool_calls=[{'name':'read_file','args':{'path':str(n)}} for n in range(3)])]+[row('GENERIC',51+n,content='x'*(3*1024*1024)) for n in range(3)])
 p=read();assert ids(p)==['s50'];assert p['items'][0]['kind']=='gap';assert p['items'][0]['text']=='Part of the conversation was too large to show (9.0 MB).',p
 assert p['older'] is None

def a2_continuation():
 write([row('PLANNER_RESPONSE',60,tool_calls=[{'name':'read_file','args':{'path':str(n)}} for n in range(120)])]+[row('GENERIC',61+n,content=('output '+str(n)+' ')*400) for n in range(120)])
 p=read();collected=[];cursors=set()
 while True:
  assert 0<len(p['items'])<=100;assert len(json.dumps(p['items'],separators=(',',':')).encode())<=192*1024
  for item in p['items']:assert item['tool']['status']=='done' and item['tool']['name']=='read_file'
  collected=ids(p)+collected
  if p['older'] is None:break
  assert p['older'] not in cursors;cursors.add(p['older']);p=read(Before=p['older'])
 assert collected==[f's60:{n}' for n in range(120)],collected

def a3():
 write([row('USER_INPUT',1,content='before'),tool(2)]);p=read();assert [(i['id'],i['tool']['status']) for i in p['items'] if i['kind']=='tool']==[('s2:0','running'),('s2:1','running')]
 with path.open('a') as f:f.write(json.dumps(row('GENERIC',3,content='first result'))+'\n')
 q=read(After=p['newer']);assert ids(q)==['s2:0','s2:1'];assert [i['tool']['status'] for i in q['items']]==['done','running'];assert q['items'][0]['tool']['output']=='first result'
 with path.open('a') as f:f.write(json.dumps(row('GENERIC',4,content='second result'))+'\n')
 q=read(After=q['newer']);assert ids(q)==['s2:0','s2:1'];assert [i['tool']['status'] for i in q['items']]==['done','done']
def a4():
 for mode in ['past EOF','not line start']:
  write([row('USER_INPUT',i,content='old '+('x'*100)) for i in range(20)]);p=read()
  if mode=='past EOF':write([row('USER_INPUT',99,content='replacement')])
  else:
   # Offset equals the old EOF but lies inside the new, longer second row.
   write([row('USER_INPUT',98,content='new'),row('USER_INPUT',99,content='x'*5000)])
  q=read(After=p['newer']);assert q['replaced'] is True,(mode,q);assert ids(q)[-1]=='s99'
try:
 for name,case in [('A-1',a1),('A-2/paging',a2),('A-2/large-group-gap',a2_gap),('A-2/item-continuation',a2_continuation),('A-3',a3),('A-4',a4)]:
  try:case();result={'case':name,'status':'PASS'}
  except Exception as e:result={'case':name,'status':'FAIL','error':str(e)}
  results.append(result);print(json.dumps(result),flush=True)
finally:
 proc.stdin.close();proc.wait(timeout=5);evidence.write_text(json.dumps(results,indent=2))
sys.exit(any(r['status']!='PASS' for r in results))
