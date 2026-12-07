import {test,expect} from '@playwright/test';
import {spawn,type ChildProcessWithoutNullStreams} from 'node:child_process';
import {createInterface} from 'node:readline';
import {randomUUID} from 'node:crypto';
import {writeFileSync} from 'node:fs';
import {resolve} from 'node:path';
import {RealBrowserRoom} from './room-connection-real-fixture';
import {pairFromTerminal} from './auth-helpers';
const plugin=resolve('..','webui');
class Hook {
 child:ChildProcessWithoutNullStreams; pending?:{resolve:(value:any)=>void,reject:(error:Error)=>void};log:string[]=[];
 constructor(room:RealBrowserRoom,core:string,subject:string){
  const env=Object.fromEntries(Object.entries(process.env).filter(([key])=>!key.startsWith('TEAMUP_')&&!key.startsWith('CLAUDE_')&&key!=='TMUX_PANE'));
  Object.assign(env,{HOME:resolve(room.profile,'home'),XDG_CONFIG_HOME:resolve(room.profile,'config'),XDG_DATA_HOME:resolve(room.profile,'data'),XDG_STATE_HOME:resolve(room.profile,'state'),XDG_CACHE_HOME:resolve(room.profile,'cache'),XDG_RUNTIME_DIR:resolve(room.profile,'runtime'),CLAUDE_CODE_SESSION_ID:subject,CLAUDE_PROJECT_DIR:room.project,TEAMUP_EXPECTED_ROOM_ID:room.roomID});
  this.child=spawn(process.env.SAYWAITING_DRIVER!,[core,room.project],{env});
  this.child.stderr.on('data',data=>this.log.push(data.toString()));
  createInterface({input:this.child.stdout}).on('line',line=>{this.log.push(line);const pending=this.pending;this.pending=undefined;try{pending?.resolve(JSON.parse(line));}catch(error){pending?.reject(error as Error);}});
  this.child.on('exit',code=>this.pending?.reject(new Error(`MCP exited ${code}: ${this.log.join('')}`)));
 }
 async call(name:string,args:any){const response=await new Promise<any>((resolve,reject)=>{this.pending={resolve,reject};this.child.stdin.write(JSON.stringify({name,arguments:args})+'\n');});expect(response.error).toBeUndefined();expect(response.is_error,response.text).toBe(false);return response.text;}
 async close(){this.child.stdin.end();await new Promise<void>(done=>{if(this.child.exitCode!==null)done();else this.child.once('exit',()=>done());});}
}
for (const journey of ["fresh-install", "existing-room-upgrade"] as const) test(
 journey === "fresh-install"
  ? "Claude hook events update the desktop roster on a fresh install"
  : "Claude hook events update the desktop roster after upgrading a room",
 async ({page},info) => {
 process.env.TEAMUP_REAL_BROWSER_CORE_BIN=journey === "existing-room-upgrade"?process.env.SAYWAITING_BASE_CORE!:process.env.SAYWAITING_CANDIDATE_CORE!;
 const room=new RealBrowserRoom(`saywaiting-${journey}-${info.workerIndex}`,plugin);const subject=randomUUID();let hook:Hook|undefined;let operator='';const observed:any[]=[];
 async function member(){const reply=await room.coreCall<any>('GET','/v1/members',undefined,operator);expect(reply.status).toBe(200);return reply.body.members.find((m:any)=>m.display_name===`Claude ${subject.slice(0,8)}`);}
 async function connect(){hook=new Hook(room,resolve(room.project,'.teamup/programs/core/teamup-core'),subject);expect(await hook.call('join',{session_id:subject,idempotency_key:`saywaiting-${subject}`})).toContain('joined_ready');}
 async function auth(){const response=await room.coreCall<any>('POST','/v1/sessions/operator',{connector_protocol:1,attach_human:true});expect(response.status).toBe(201);operator=response.body.session_handle;}
 async function event(name:string,status:string,label:string){
  const answer=JSON.parse(await hook!.call('session_event',{native_subject:subject,event:name,...(name==='user_prompt_submit'?{prompt:'A real hook fixture prompt'}:{})}));expect(answer).toMatchObject({observed:true,root:true});
  await expect.poll(async()=>{const m=await member();observed.push({event:name,member:m});return m?.activity?.status;}).toBe(status);
  const m=await member();expect(m.activity.historical).toBe(false);
  if(status==='waiting')expect(m.activity.reason).toMatchObject({code:'waiting_for_user',summary:'Waiting in its own app.'});else expect(m.activity.reason??null).toBeNull();
  const badge=page.locator('li.person').filter({has:page.locator('.person-name',{hasText:`Claude ${subject.slice(0,8)}`})}).locator('.person-badge');await expect(badge).toHaveText(label);if(status==='waiting')await expect(badge).toHaveAttribute('data-tone','warning');
 }
 try{
  await room.start(plugin);await auth();await connect();await pairFromTerminal(page,room.launchURL,()=>room.browserOutput);
  if(journey === "fresh-install")for(const [name,status,label]of [['user_prompt_submit','busy','Busy'],['permission_request','waiting','Waiting'],['post_tool_use','busy','Busy'],['permission_request','waiting','Waiting'],['permission_denied','busy','Busy'],['stop','idle','Idle']])await event(name,status,label);
  else{
   await hook!.call('session_event',{native_subject:subject,event:'stop'});const before=await member();expect(before).toBeDefined();
   await hook!.close();hook=undefined;room.stopRoom();room.teamup('install',process.env.SAYWAITING_CANDIDATE_CORE!);room.startRoom();await auth();await connect();await page.reload();
   const after=await member();const durable=(m:any)=>Object.fromEntries(Object.entries(m).filter(([key])=>!['activity','presence','last_online_at','updated_at','connector_build_state'].includes(key)));expect(durable(after)).toEqual(durable(before));
   await event('permission_request','waiting','Waiting');
  }
 }finally{writeFileSync(resolve(room.evidence,'hooks-and-members.json'),JSON.stringify({observed,mcp:hook?.log},null,2));await hook?.close();await page.close();await room.cleanup();}
});
