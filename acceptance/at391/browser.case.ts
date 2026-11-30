// Staged by run.py beside existing fixtures in a disposable source archive.
import {test,expect} from '@playwright/test';
import {copyFileSync,cpSync,mkdirSync,readFileSync,writeFileSync,chmodSync,statSync,unlinkSync,existsSync} from 'node:fs';
import {join,resolve,dirname} from 'node:path';
import {fileURLToPath} from 'node:url';
import {WorkerviewRoom,type WVWorker} from './workerview-fixture';
const plugin=resolve(dirname(fileURLToPath(import.meta.url)),'..');
class AntigravityRoom extends WorkerviewRoom {
 teamup(...args:string[]):string {
  try{return super.teamup(...args);}catch(error){const e=error as any;throw new Error(`scratch CLI ${args.join(' ')} failed: stdout=${e.stdout?.toString()} stderr=${e.stderr?.toString()}`);}
 }
 async setup(plugin:string){
  await this.start(plugin);
  const op=await this.coreCall<any>('POST','/v1/sessions/operator',{connector_protocol:1,attach_human:true});expect(op.status).toBe(201);this.operator=op.body.session_handle;
  const repo=resolve(plugin,'../..'),bundle=join(this.root,'manager-bundle'),fake=join(this.root,'bin','agy');mkdirSync(bundle);
  cpSync(join(repo,'plugins/session-manager/schemas'),join(bundle,'schemas'),{recursive:true});
  for(const file of ['manifest.json','THIRD_PARTY_NOTICES.txt'])copyFileSync(join(repo,'plugins/session-manager',file),join(bundle,file));
  copyFileSync(process.env.WORKERVIEW_HOST_BIN!,join(bundle,'teamup-session-manager'));
  copyFileSync(join(repo,'acceptance/at391/fake-agy.mjs'),fake);chmodSync(fake,0o700);
  mkdirSync(join(this.project,'.teamup/config/plugins'),{recursive:true});
  writeFileSync(join(this.project,'.teamup/config/plugins/teamup.session-manager.json'),JSON.stringify({antigravity_binary:fake,claude_binary:'/bin/false',codex_binary:'/bin/false',copilot_binary:'/bin/false',opencode_binary:'/bin/false',teamup_binary:this.manager}),{mode:0o600});
  writeFileSync(join(this.project,'.teamup/config/templates.json'),JSON.stringify({at391:{adapter:'antigravity-acp',model:'gemini-3.8-flash-low'}}),{mode:0o600});
  this.teamup('install',bundle);this.teamup('config','reload');this.teamup('plugin','enable','teamup.session-manager','--json');
  await expect.poll(async()=>{const r=await this.coreCall<any>('GET','/v1/hosts',undefined,this.operator);this.hostID=r.body.hosts?.find((h:any)=>h.report?.adapters?.some((a:any)=>a.adapter==='antigravity-acp'&&a.available))?.host_id??'';return this.hostID;},{timeout:60000}).not.toBe('');
 }
 async create(name:string):Promise<WVWorker>{
  const r=await this.coreCall<any>('POST','/v1/workers',{kind:'create',args:{host:this.hostID,template:'at391',folder:this.project,model:'gemini-3.8-flash-low',effort:null,autocompact:'auto',display_name:name,description:'AT391 no-model scratch worker'},idempotency_key:'at391-create'},this.operator);
  expect(r.status,JSON.stringify(r.body)).toBe(201);await this.waitState(r.body.member_id,'running','idle');
  const conversation='7feb2913-9f4c-49f3-a328-1a8f1dc67fbd';return {member:r.body.member_id,name,conversation,history:join(this.profile,'home/.gemini/antigravity-cli/brain',conversation,'.system_generated/logs/transcript_full.jsonl')};
 }
}
let room:AntigravityRoom;
test.afterEach(async({},info)=>{if(room){writeFileSync(join(room.evidence,'case.json'),JSON.stringify({title:info.title,status:info.status,errors:info.errors.map(e=>e.message)},null,2));await room.cleanup();}});
test('A-5 Antigravity saved transcript and missing file through real host room page',async({page})=>{
 room=new AntigravityRoom('at391-route',plugin);await room.setup(plugin);const w=await room.create('AT391 history worker');
 mkdirSync(dirname(w.history),{recursive:true});const sample=readFileSync(resolve(plugin,'../../acceptance/at391/sample.jsonl'));writeFileSync(w.history,sample);
 const nativePath=join(room.profile,'home/at391-native.jsonl');
 const methods=()=>readFileSync(nativePath,'utf8').split('\n').filter(Boolean).map(l=>JSON.parse(l)).filter(v=>v.method);
 const before=methods();expect(before.some(v=>v.method==='session/new')).toBe(true);expect(before.some(v=>v.method==='session/load')).toBe(true);expect(before.some(v=>v.method==='session/prompt')).toBe(false);
 const state=(await room.member(w.member)).worker;const disk=statSync(w.history);const replies:any[]=[];
 page.on('response',async r=>{if(new URL(r.url()).pathname.endsWith(`/workers/${w.member}/conversation`)){try{replies.push({url:r.url(),status:r.status(),body:await r.json()});}catch{}}});
 try {
  await room.load(page);const view=await room.open(page,w);
  await expect.soft(view.getByText("[person's prompt]",{exact:true})).toBeVisible();
  await expect.soft(view.getByText('[landed Teamup mail]',{exact:true})).toBeVisible();
  await expect.soft(view.getByText('[assistant reply]',{exact:true})).toBeVisible();
  const groups=view.locator('.worker-conversation-group-button');
  for(let i=0;i<await groups.count();i++)if(await groups.nth(i).getAttribute('aria-expanded')==='false')await groups.nth(i).click();
  await expect.soft(view.getByText("printf '[redacted]'",{exact:true})).toBeVisible();
  const details=view.getByRole('button',{name:'Details',exact:true});await expect.soft(details).toHaveCount(3);
  if(await details.count()){await details.first().click();await expect.soft(view.getByText('[command output]',{exact:true})).toBeVisible();}
  // Also inspect the unmodified route answer, proving items passed the room long poll.
  await expect.soft.poll(()=>replies.some(r=>r.status===200&&r.body.items?.some((i:any)=>i.id==='s4:0'&&i.tool?.status==='done'&&i.tool?.output==='[command output]'))).toBe(true);
  await expect.soft(view.getByText('[system message]',{exact:true})).toHaveCount(0);
  expect.soft(readFileSync(w.history)).toEqual(sample);expect.soft(statSync(w.history).mtimeMs).toBe(disk.mtimeMs);
  await view.getByRole('button',{name:'Close',exact:true}).click();unlinkSync(w.history);
  const missing=await room.open(page,w);await expect.soft(missing.getByText('Antigravity has no saved history for this conversation.',{exact:true})).toBeVisible();
  expect.soft(existsSync(w.history)).toBe(false);const after=(await room.member(w.member)).worker;expect.soft({state:after.state,sub:after.sub_state}).toEqual({state:state.state,sub:state.sub_state});
  expect.soft(methods()).toEqual(before);
 }finally{writeFileSync(join(room.evidence,'route-responses.json'),JSON.stringify(replies,null,2));writeFileSync(join(room.evidence,'native-calls.json'),JSON.stringify(methods(),null,2));}
});
