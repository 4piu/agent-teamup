import {expect,test} from './csp-test';
import {dirname,resolve} from 'node:path';
import {fileURLToPath} from 'node:url';
import {RealBrowserRoom} from './room-connection-real-fixture';
import {pairFromTerminalLaunch} from './settings-and-pairing-helpers';

const plugin=resolve(dirname(fileURLToPath(import.meta.url)),'..');
// A fresh private room per case isolates startup reads and unread state; both viewports may run in parallel.
test('real browser startup reads one successful unread summary and shows both channel counts',async({page},info)=>{
 test.setTimeout(180000);
 const room=new RealBrowserRoom(`pagepaths-unread-${info.project.name}-${info.workerIndex}`,plugin);
 let releaseSeen!:()=>void;const seenGate=new Promise<void>(done=>{releaseSeen=done;});
 try{
  await room.start(plugin);
  const human=await room.coreCall<any>('POST','/v1/sessions/operator',{connector_protocol:1,attach_human:true});expect(human.status).toBe(201);
  const snapshot=await room.coreCall<any>('GET','/v1/snapshot',undefined,human.body.session_handle);expect(snapshot.status).toBe(200);
  const self=snapshot.body.caller.member_id,global=snapshot.body.channels.find((c:any)=>c.global);
  const second=await room.coreCall<any>('POST','/v1/channels',{name:'unread-second',description:'unread count'},human.body.session_handle,{'Idempotency-Key':'unread-second-channel'});expect(second.status).toBe(201);
  const identity={connector_protocol:1,adapter_id:'fixture.local',adapter_version:'1',subject_namespace:'fixture',subject_value:'unread-count-sender',display_name:'sender'};
  const joined=await room.coreCall<any>('POST','/v1/sessions/agent:join',{...identity,idempotency_key:'unread-replay-sender'});expect(joined.status).toBe(200);
  const sender=await room.coreCall<any>('POST','/v1/sessions/agent',identity);expect(sender.status).toBe(201);
  for(const [channel,count] of [[global.id,2],[second.body.id,3]] as const)for(let n=0;n<count;n++){
   const sent=await room.coreCall<any>('POST','/v1/messages',{channel_id:channel,recipient_member_ids:[self],priority:'normal',content:{format:'text/plain',text:`Unread ${channel} ${n}`},reply_to_message_id:null,selector_provenance:null},sender.body.session_handle,{'Idempotency-Key':`a3r-${channel}-${n}`});expect(sent.status).toBe(201);
  }
  const reference=await room.coreCall<any>('GET',`/v1/members/${self}/unread`,undefined,human.body.session_handle);expect(reference.status).toBe(200);
  expect(reference.body.channels.map((c:any)=>({id:c.channel_id,count:c.unread})).sort((a:any,b:any)=>a.id.localeCompare(b.id))).toEqual([{id:global.id,count:2},{id:second.body.id,count:3}].sort((a,b)=>a.id.localeCompare(b.id)));
  // Hold automatic Seen so the startup badges can be compared with the room's pre-display summary.
  await page.route('**/api/v1/members/*/inbox:seen',async route=>{await seenGate;try{await route.continue();}catch{/* Teardown can close an outstanding Seen write. */}});
  const reads:string[]=[];page.on('request',request=>{if(request.method()==='GET'&&new URL(request.url()).pathname.endsWith(`/api/v1/members/${self}/unread`))reads.push(request.url());});
  const summaryResponse=page.waitForResponse(response=>response.request().method()==='GET'&&new URL(response.url()).pathname.endsWith(`/api/v1/members/${self}/unread`));
  await pairFromTerminalLaunch(page,room.launchURL,()=>room.browserOutput);
  const response=await summaryResponse;expect(response.status()).toBe(200);const summary=await response.json();expect(summary).toMatchObject({total:reference.body.total,urgent:reference.body.urgent,channels:reference.body.channels});
  await expect(page.locator('.connection')).toHaveAttribute('data-state','connected');
  if(page.viewportSize()!.width<640)await page.getByRole('button',{name:'Channels',exact:true}).click();
  for(const channel of [global,second.body]){
   const count=reference.body.channels.find((c:any)=>c.channel_id===channel.id).unread;
   await expect(page.getByRole('button',{name:`Jump to first unread in # ${channel.name}: ${count} unread messages`,exact:true})).toBeVisible();
  }
  expect(reads,'one browser unread-summary read at startup').toHaveLength(1);
  await info.attach('real-unread-summary',{body:Buffer.from(JSON.stringify({product:process.env.TEAMUP_REAL_BROWSER_PRODUCT_HEAD,browser_status:response.status(),browser_reads:reads.length,room_summary:reference.body,browser_summary:summary})),contentType:'application/json'});
 }finally{releaseSeen();await page.close();await room.cleanup();}
});
