import {openSettings as openRoomSettings} from "./phone-controls";
import {test,expect} from './s1s2-fixture';
import {pairFromTerminal} from './auth-helpers';
import {chooseRecipient,clearDefaultRecipients} from './composer-helpers';
import type {Page} from '@playwright/test';
import {writeFileSync} from 'node:fs';
import {join} from 'node:path';

const waiting='This browser already has 4 Teamup tabs open for this project. This tab connects by itself when one of them is closed.';
const untrusted='This browser is not trusted for this project. Pair it again from the project address.';
const delay=(ms:number)=>new Promise(done=>setTimeout(done,ms));
async function ready(page:Page){await expect(page.getByRole('textbox',{name:'Message',exact:true})).toBeEnabled({timeout:10000});await expect(page.locator('.connection')).toHaveAttribute('data-state','connected');}
async function access(page:Page){await openRoomSettings(page);await page.getByRole('tab',{name:'Access',exact:true}).click();return page.getByRole('region',{name:'Trusted browsers',exact:true});}
// Observe actual HTTP/1.1 browser traffic. No request interception, fabricated
// browser response, clock advancement or product instrumentation is used.
function traffic(page:Page){const rows:{at:number,path:string,method:string,done?:number,failed?:string}[]=[];const active=new Map<any,typeof rows[number]>();
 page.on('request',request=>{const row={at:Date.now(),path:new URL(request.url()).pathname,method:request.method()};rows.push(row);active.set(request,row);});
 page.on('requestfinished',request=>{const row=active.get(request);if(row)row.done=Date.now();active.delete(request);});
 page.on('requestfailed',request=>{const row=active.get(request);if(row){row.done=Date.now();row.failed=request.failure()?.errorText;}active.delete(request);});
 return {rows,active:()=>[...active.values()]};}
function record(info:any,name:string,value:unknown){return info.attach(name,{body:JSON.stringify(value,null,2),contentType:'application/json'});}

test('ONESTREAM A-1 four real desktop tabs receive; fifth waits and takes a released slot',async({context,page,room,agent},info)=>{
 test.skip(info.project.name!=='desktop','desktop journey');test.setTimeout(60000);
 const pages=[page];const logs=[traffic(page)];
 const session=await context.newCDPSession(page);const protocols:string[]=[];session.on('Network.responseReceived',event=>protocols.push(event.response.protocol));await session.send('Network.enable');
 const firstSnapshot=page.waitForResponse(r=>new URL(r.url()).pathname.endsWith('/api/v1/snapshot'));
 try{
  await pairFromTerminal(page,room.launchURL,()=>room.browserOutput,'ONESTREAM primary');await ready(page);
  const url=page.url();const response=await firstSnapshot;const snapshot=await response.json();
  for(let index=1;index<4;index++){
   const tab=await context.newPage();pages.push(tab);logs.push(traffic(tab));
   await tab.goto(url,{waitUntil:'domcontentloaded',timeout:10000});await ready(tab);
  }
  // Native protocol is observed from the initial navigation, without an
  // unrelated reload that would mix old/new document request lifetimes.
  expect(protocols).toContain('http/1.1');const human=snapshot.members.find((m:any)=>m.kind==='human');const channel=snapshot.channels.find((c:any)=>c.global);
  expect(human).toBeTruthy();expect(channel).toBeTruthy();
  const fifth=await context.newPage();pages.push(fifth);logs.push(traffic(fifth));await fifth.goto(url,{waitUntil:'domcontentloaded',timeout:10000});
  const overlay=fifth.getByRole('status').filter({hasText:waiting});await expect(overlay).toBeVisible();
  await expect(overlay.getByRole('heading',{name:'Too many Teamup tabs',exact:true})).toBeVisible();
  await expect(overlay.getByText(waiting,{exact:true})).toBeVisible();await expect(overlay.getByRole('button')).toHaveCount(0);
  await delay(250);expect(logs[4].rows.filter(r=>r.path.includes('/api/')||r.path.endsWith('browser-session:activate')||r.path.endsWith('browser-session:alive')),'waiting tab issues no activation or room requests').toEqual([]);
  const text='ONESTREAM peer message '+info.testId;const admitted=Date.now();
  const sent=await room.coreCall('POST','/v1/messages',{channel_id:channel.id,recipient_member_ids:[human.id],priority:'normal',content:{format:'text/plain',text}},agent.handle,{'Idempotency-Key':'onestream-a1'});expect(sent.status).toBe(201);
  await Promise.all(pages.slice(0,4).map(tab=>expect(tab.getByText(text,{exact:true})).toBeVisible({timeout:1000})));
  expect(Date.now()-admitted,'all four tabs receive within 1 s of admission').toBeLessThanOrEqual(1000);
  const streams=logs.slice(0,4).map(log=>log.active().filter(row=>row.path.includes('/api/')||row.path.endsWith('/browser-presence')));
  for(const active of streams){expect(active).toHaveLength(1);expect(active[0].path).toMatch(/\/api\/v1\/events$/);}
  const released=Date.now();await pages[1].close();await expect(fifth.getByText(text,{exact:true})).toBeVisible({timeout:2000});
  expect(Date.now()-released,'fifth tab becomes usable within 2 s of freeing slot').toBeLessThanOrEqual(2000);await ready(fifth);await expect(overlay).toHaveCount(0);
  await record(info,'four-tabs-and-slot-handoff',{head:process.env.TEAMUP_W6_PRODUCT_HEAD,admitted,receiveComplete:Date.now(),released,streams,traffic:logs.map(log=>log.rows),protocols});await session.detach();
 }finally{await record(info,'native-browser-traffic',logs.map(log=>({requests:log.rows,pending:log.active()})));for(const tab of pages.slice(1))await tab.close();}
});

test('ONESTREAM A-2 real activity pulses stop after the final 180 s lease',async({page,room},info)=>{
 test.skip(info.project.name!=='desktop','one real lease timing proof');test.setTimeout(270000);
 const pulses:number[]=[];const admissions:{at:number,before:string|null,after?:string|null,status?:number,error?:string}[]=[];
 const lastUse=()=>JSON.parse(room.teamup('server','status','--json')).last_use_at as string|null;
 const proxy=await room.protocolMismatchLauncher(false,async(request,response)=>{
  if(request.method==='POST'&&request.url==='/v1/activity'){
   const at=Date.now();pulses.push(at);const sample:{at:number,before:string|null,after?:string|null,status?:number,error?:string}={at,before:lastUse()};admissions.push(sample);
   // Observe after the real upstream response, without consuming a use intent.
   response.once('finish',()=>{try{sample.status=response.statusCode;sample.after=lastUse();}catch(error){sample.error=String(error);}});
  }
  return false;
 });
 try{
  const start=Date.now();await pairFromTerminal(page,proxy.launchURL,proxy.output,'ONESTREAM activity');await ready(page);const opened=Date.now();
  await delay(60000);const closed=Date.now();await page.close();
  const live=pulses.filter(t=>t>=opened&&t<=closed);expect(live.length,'activity at once and every ~3.3 s for a real minute').toBeGreaterThanOrEqual(17);
  expect(pulses[0]-start,'initial use begins during activation').toBeLessThan(10000);
  const gaps=live.slice(1).map((t,i)=>t-live[i]);for(const gap of gaps){expect(gap).toBeGreaterThan(2500);expect(gap).toBeLessThan(4500);}
  const liveAdmissions=admissions.filter(sample=>sample.at>=opened&&sample.at<=closed);
  expect(liveAdmissions.length).toBe(live.length);
  for(const sample of liveAdmissions){expect(sample.error).toBeUndefined();expect(sample.status).toBe(204);expect(sample.after,'each real pulse advances the room last use').toBeTruthy();expect(sample.after! > (sample.before??''),'successful use-and-wake admission: '+JSON.stringify(sample)).toBe(true);}
  // Observe beyond one complete pulse interval after the maximum lease bound.
  await delay(185000);const late=pulses.filter(t=>t>=closed+180000);expect(late,'no use/wake after the last lease can remain live').toEqual([]);
  await record(info,'real-lease-pulses',{start,opened,closed,pulses,gaps,admissions,observedUntil:Date.now()});
 }finally{writeFileSync(join(room.evidence,'activity.json'),JSON.stringify({pulses,admissions,observedUntil:Date.now()}));await proxy.close();}
});

test('ONESTREAM A-3 real external revoke denies the open tab within one second',async({page,browser,room},info)=>{
 const log=traffic(page);await pairFromTerminal(page,room.launchURL,()=>room.browserOutput,'ONESTREAM victim');await ready(page);
 const adminContext=await browser.newContext({viewport:page.viewportSize()!});
 try{const admin=await adminContext.newPage();await pairFromTerminal(admin,room.launchURL,()=>room.browserOutput,'ONESTREAM administrator');await ready(admin);const panel=await access(admin);
  await panel.locator('.trusted-browser-list > li').filter({has:admin.getByText('ONESTREAM victim',{exact:true})}).getByRole('button',{name:'Revoke',exact:true}).click();
  const receipt=admin.waitForResponse(r=>r.request().method()==='POST'&&/\/trusted-clients\/[^/]+:revoke$/.test(new URL(r.url()).pathname));
  await admin.getByRole('dialog',{name:'Revoke ONESTREAM victim?',exact:true}).getByRole('button',{name:'Revoke',exact:true}).click();expect((await receipt).status()).toBe(200);const revoked=Date.now();
  await expect(page.getByRole('dialog',{name:'Browser connection',exact:true}).getByText(untrusted,{exact:true})).toBeVisible({timeout:1000});const denied=Date.now();
  const ended=log.rows.filter(row=>row.path.endsWith('/api/v1/events')&&row.done!==undefined).at(-1)?.done;
  expect(ended,'revocation ends actual room stream').toBeDefined();expect(denied-ended!,'overlay within one second of stream ending').toBeLessThanOrEqual(1000);
  await expect(admin.getByRole('dialog',{name:'Browser connection',exact:true})).toHaveCount(0);await record(info,'revocation-timing',{revoked,ended,denied,traffic:log.rows});
 }finally{await adminContext.close();}
});

test('ONESTREAM A-4 two real phone tabs send and receive without overlays',async({page,context,room,agent},info)=>{
 test.skip(info.project.name!=='phone','phone journey');await pairFromTerminal(page,room.launchURL,()=>room.browserOutput,'ONESTREAM phone');await ready(page);const second=await context.newPage();
 try{await second.goto(page.url(),{waitUntil:'domcontentloaded'});await ready(second);
  void agent;await clearDefaultRecipients(page);await chooseRecipient(page,{label:'S1S2 Peer'});
  const sent=page.waitForResponse(r=>r.request().method()==='POST'&&new URL(r.url()).pathname.endsWith('/api/v1/messages'));
  const text='ONESTREAM phone send '+info.testId;await page.getByRole('textbox',{name:'Message',exact:true}).fill(text);await page.getByRole('button',{name:'Send message',exact:true}).click();
  expect((await sent).status(),'real composer admission').toBe(201);await expect(second.getByText(text,{exact:true})).toBeVisible({timeout:1000});
  for(const tab of [page,second]){await expect(tab.getByRole('dialog',{name:'Browser connection',exact:true})).toHaveCount(0);await ready(tab);}
  await record(info,'phone-send-receive',{text,viewport:page.viewportSize()});
 }finally{await second.close();}
});
