import {expect,test,type Page} from './csp-test';
import {openPaired} from './auth-helpers';
import {control,trace,since,historyReads,messageReads,marker,seed,start,rows,shownIDs,attachments,attachmentAction,revealWithin,anchorOffset,summary,assertBadges,mock,paint} from './pagepaths-helpers';
import {observeArrivalFrames,awaitArrivalFrames} from './arrival-frame-observer';
import {cdp,elements,heapAfterGC,watchResponsiveness,responsiveness,p95} from './pagescale-helpers';
import {windowCount} from './conversation-window';
import {appendFileSync} from 'node:fs';
const wait=(ms:number)=>new Promise(resolve=>setTimeout(resolve,ms));
const note=(data:unknown)=>{if(process.env.PAGEPATHS_OUT)appendFileSync(process.env.PAGEPATHS_OUT,JSON.stringify(data)+'\n');};
const isSnapshot=(r:{path:string})=>r.path==='/api/v1/snapshot';
const isUnread=(r:{path:string})=>r.path.endsWith('/unread');
const isInbox=(r:{path:string})=>r.path.endsWith('/inbox');
const single=(ids:string[])=>ids.map(id=>`/api/v1/messages/${id}`);
test.afterEach(async({request},info)=>{
 const result=await trace(request);await info.attach('room-request-trace',{body:Buffer.from(JSON.stringify(result)),contentType:'application/json'});
 await request.post(`${mock}/test/reset`);
});

test('PAGEPATHS A-1 cursor_reset while reading 2000 pages back retains the anchor with bounded reads',async({page,request})=>{
 test.setTimeout(60000);await seed(request);await start(page);await attachments(page);await revealWithin(page,attachmentAction(page,1),'msg_path_0_1');
 const before=await anchorOffset(page,'msg_path_0_1');expect(before,'jump established the cursor-reset anchor').not.toBeNull();const mark=await marker(request);await control(request,{cursor_reset:true});await wait(2500);await paint(page);
 const reads=since(await trace(request),mark);expect.soft(reads.filter(isSnapshot)).toHaveLength(1);expect.soft(historyReads(reads).length).toBeLessThanOrEqual(3);
 expect.soft(await anchorOffset(page,'msg_path_0_1')).toBeCloseTo(before!,0);expect(await windowCount(page)).toBeLessThanOrEqual(300);
});

test('PAGEPATHS A-2 600 arrivals across a one-minute stream gap refresh only the latest window and summary',async({page,request})=>{
 test.setTimeout(100000);await seed(request);await start(page);await wait(2000);await control(request,{hold:true});
 const started=Date.now();let last='';for(let i=0;i<600;i++){
  const r=await control(request,{arrivals:1});last=r.ids[0];await wait(Math.max(0,started+(i+1)*100-Date.now()));
 }
 const mark=await marker(request);await control(request,{hold:false});
 await expect(page.locator('.connection')).toHaveAttribute('data-state','connected',{timeout:15000});
 await page.evaluate(async id=>{await new Promise<void>((resolve,reject)=>{const end=performance.now()+15000;const frame=()=>{if(document.querySelector(`#message-scroller li[data-message-id="${id}"]`))return resolve();if(performance.now()>end)return reject(Error('Latest gap arrival absent'));requestAnimationFrame(frame);};frame();});},last);
 await wait(1500);const reads=since(await trace(request),mark);expect.soft(reads.filter(isSnapshot)).toHaveLength(1);expect.soft(historyReads(reads).length).toBeLessThanOrEqual(2);expect.soft(reads.filter(isUnread)).toHaveLength(1);expect.soft(reads.filter(isInbox)).toEqual([]);
 await assertBadges(page,await summary(request));expect(await windowCount(page)).toBeLessThanOrEqual(300);
});

test('PAGEPATHS A-3 start uses one unread summary, no inbox, and its badges/first targets',async({page,request})=>{
 test.setTimeout(60000);await seed(request);await start(page);await wait(2500);
 const reads=await trace(request);expect.soft(reads.filter(isInbox)).toHaveLength(0);expect.soft(reads.filter(isUnread)).toHaveLength(1);
 const truth=await summary(request);expect(truth.total).toBe(50000);await assertBadges(page,truth);
 // The first channel's summary target is the same target the person's entry opens.
 const c=truth.channels[0];await revealWithin(page,page.getByRole('button',{name:new RegExp(`^Jump to first unread in # path-1: ${c.unread} unread messages`)}),c.first_unread_message_id);
});

test('PAGEPATHS A-4 3000 Seen updates in one minute only read the 40 shown distinct messages',async({page,request})=>{
 test.setTimeout(100000);await seed(request);await start(page);await wait(2000);const shown=(await shownIDs(page)).slice(-40),mark=await marker(request),started=Date.now();
 for(let i=0;i<60;i++){
  const ids=Array.from({length:50},(_,j)=>{const n=i*50+j;return n<40?shown[n]:`msg_path_0_${n+1}`;});
  await control(request,{ids,seen:true,agent_seen:true,seen_start:i*50,event_type:'message.read_state.updated'});await wait(Math.max(0,started+(i+1)*1000-Date.now()));
 }
 await wait(1500);const reads=since(await trace(request),mark),messages=messageReads(reads),allowed=new Set(single(shown));
 expect.soft(messages.every(r=>allowed.has(r.path)),'off-window events do not fetch their messages').toBe(true);
 expect.soft(messages.length).toBeLessThanOrEqual(40);expect.soft(reads.filter(isSnapshot).length).toBeLessThanOrEqual(1);
});

test('PAGEPATHS A-5 5000 replayed hints cause one refresh and no per-message storm',async({page,request})=>{
 test.setTimeout(60000);await seed(request);await start(page);await wait(2000);await page.locator('#message-scroller').evaluate(el=>{el.scrollTop=0;});await page.getByRole('button',{name:'Load older messages',exact:true}).click();await expect.poll(()=>windowCount(page)).toBeGreaterThan(40);const shown=await shownIDs(page),mark=await marker(request);
 await control(request,{ids:Array.from({length:5000},(_,i)=>i<shown.length?shown[i]:`msg_path_1_${i+1}`),event_type:'message.reactions.updated'});await wait(3000);
 const reads=since(await trace(request),mark);expect.soft(reads.filter(isSnapshot)).toHaveLength(1);expect.soft(historyReads(reads).length).toBeLessThanOrEqual(2);expect.soft(messageReads(reads)).toHaveLength(0);
});

test('PAGEPATHS A-6 thirty agents reconnect/status/Away within one minute cause member reads only',async({page,request})=>{
 test.setTimeout(100000);await seed(request);await start(page);await wait(2000);const mark=await marker(request),began=Date.now();
 for(let i=0;i<30;i++){await control(request,{member_events:3,member_start:i,human_away:i===15});await wait(Math.max(0,began+(i+1)*2000-Date.now()));}
 await wait(1500);const reads=since(await trace(request),mark);
 expect.soft(reads.filter(r=>isSnapshot(r)||isInbox(r)||isUnread(r)||r.path==='/api/v1/messages'||/^\/api\/v1\/messages\//.test(r.path))).toHaveLength(0);
 const members=reads.filter(r=>/^\/api\/v1\/members\/(mem_path_\d+|human_self)$/.test(r.path));expect.soft(members.length).toBeGreaterThanOrEqual(30);expect.soft(members.length).toBeLessThanOrEqual(91);
});

test('PAGEPATHS A-7 2000 attachment rows visited; file-bearing announcements alone refresh one page per 5s',async({page,request})=>{
 test.setTimeout(120000);await seed(request);await start(page);const list=await attachments(page);let reads=await trace(request);
 // Count traversed API rows, not retained DOM rows: the far end must drop at300.
 for(let i=0;i<39;i++){
  const before=reads.filter(r=>r.path==='/api/v1/attachments').length;
  await list.locator('.scroll-more').scrollIntoViewIfNeeded();await expect.poll(async()=> (await trace(request)).filter(r=>r.path==='/api/v1/attachments').length).toBeGreaterThan(before);
  await expect(list).not.toHaveAttribute('aria-busy','true');reads=await trace(request);
 }
 expect(new Set(reads.filter(r=>r.path==='/api/v1/attachments').flatMap(r=>r.ids??[])).size,'2000 attachment rows traversed').toBeGreaterThanOrEqual(2000);
 const mark=await marker(request);const plainStart=Date.now();for(let i=0;i<95;i++){await control(request,{arrivals:1});await wait(Math.max(0,plainStart+(i+1)*200-Date.now()));}await wait(1500);
 expect.soft(since(await trace(request),mark).filter(r=>r.path==='/api/v1/attachments')).toHaveLength(0);
 const fileMark=await marker(request);const fileStart=Date.now();for(let i=0;i<5;i++){await control(request,{arrivals:1,files:1});await wait(Math.max(0,fileStart+(i+1)*200-Date.now()));}await wait(6500);
 const refreshes=since(await trace(request),fileMark).filter(r=>r.path==='/api/v1/attachments');expect.soft(refreshes.length).toBeGreaterThanOrEqual(1);expect.soft(refreshes.length).toBeLessThanOrEqual(2);
 for(let i=1;i<refreshes.length;i++)expect.soft(refreshes[i].start-refreshes[i-1].start).toBeGreaterThanOrEqual(5000);
 for(const r of refreshes)expect.soft(new URLSearchParams(r.query).has('cursor')).toBe(false);
 expect(await list.locator('[data-attachment-id]').count()).toBeLessThanOrEqual(300);
});


test('PAGEPATHS A-12 unread burst refreshes open Attachments once; plain burst refreshes neither closed files nor Questions',async({page,request})=>{
 test.setTimeout(60000);await seed(request);await start(page);const list=await attachments(page);
 // The burst's new file must belong to the refreshed first page. Largest
 // first would leave its ten-byte file behind thousands of older files.
 await list.getByRole('combobox').selectOption('newest');
 await expect(list).not.toHaveAttribute('aria-busy','true');
 await expect(list.locator('[data-attachment-id]').first()).toHaveAttribute('data-attachment-id','att_path_10000');await wait(2000);
 const mark=await marker(request);const burst=await control(request,{arrivals:60,files:1});
 expect(burst.ids).toHaveLength(60);expect(burst.emission_ms,'fixture: sixty announcements emitted within 100ms').toBeLessThanOrEqual(100);
 await wait(6500);const reads=since(await trace(request),mark);
 const pages=reads.filter(r=>r.path==='/api/v1/attachments');expect.soft(pages).toHaveLength(1);
 for(const r of pages)expect.soft(new URLSearchParams(r.query).has('cursor')).toBe(false);
 const latest=historyReads(reads).filter(r=>r.status===200);expect(latest.length,'fixture: burst handled by a latest-page read').toBeGreaterThan(0);
 expect(latest.every(r=>!(r.ids??[]).includes(burst.ids[0])),'fixture: oldest file-bearing arrival outside read window').toBe(true);
 const fileID=burst.ids[0].replace('msg_live_path_','att_live_');await expect(list.locator(`[data-attachment-id="${fileID}"]`)).toBeVisible();
 await page.getByRole('dialog',{name:'Settings',exact:true}).getByRole('button',{name:'Close',exact:true}).click();
 const toggle=page.getByRole('button',{name:'Channels',exact:true});if(await toggle.isVisible()&&await toggle.getAttribute('aria-expanded')!=='true')await toggle.click();
 await page.getByRole('button',{name:/^Questions/}).click();await page.getByRole('button',{name:'Answered',exact:true}).click();await expect(page.locator('.question-row').first()).toBeVisible();await wait(2000);
 const plainMark=await marker(request);const plain=await control(request,{arrivals:60});expect(plain.ids).toHaveLength(60);expect(plain.emission_ms,'fixture: plain burst emitted within 100ms').toBeLessThanOrEqual(100);await wait(6500);
 const after=since(await trace(request),plainMark);expect.soft(after.filter(r=>r.path==='/api/v1/attachments')).toHaveLength(0);expect(after.filter(r=>r.path.endsWith('/question-batches'))).toHaveLength(0);
});

test('PAGEPATHS A-8 Answered newest first; only three question events refresh the first page',async({page,request})=>{
 test.setTimeout(60000);await seed(request);await start(page);
 const toggle=page.getByRole('button',{name:'Channels',exact:true});if(await toggle.isVisible()&&await toggle.getAttribute('aria-expanded')!=='true')await toggle.click();
 await page.getByRole('button',{name:/^Questions/}).click();await page.getByRole('button',{name:'Answered',exact:true}).click();await expect(page.locator('.question-row').first()).toBeVisible();
 expect.soft(await page.locator('.question-row').first().getAttribute('data-question-id')).toBe('msg_path_9_5000');
 const mark=await marker(request);await control(request,{arrivals:200});await wait(1500);
 expect.soft(since(await trace(request),mark).filter(r=>r.path.endsWith('/question-batches'))).toHaveLength(0);
 const questionMark=await marker(request);for(let i=0;i<3;i++){await control(request,{ids:[`msg_path_9_${5000-i}`],event_type:'message.question_batch.updated'});await wait(1200);}
 const pages=since(await trace(request),questionMark).filter(r=>r.path.endsWith('/question-batches')&&new URLSearchParams(r.query).get('state')==='answered');expect.soft(pages).toHaveLength(3);
 for(const r of pages){const q=new URLSearchParams(r.query);expect.soft(q.has('before_sequence')).toBe(true);expect.soft(q.has('after_sequence')).toBe(false);expect.soft(r.ids?.[0]).toBe('msg_path_9_5000');}
 expect(await page.locator('.question-row').count()).toBeLessThanOrEqual(300);
});

test('PAGEPATHS A-9 compressed 1500-arrival session bounds DOM/heap/clicks/requests with member churn',async({page,request})=>{
 test.setTimeout(8*60000);const room=await seed(request);const ids=Array.from({length:1500},(_,i)=>`msg_live_path_${room.through_sequence+(i+1)*2}`);
 await observeArrivalFrames(page,ids);await watchResponsiveness(page);await start(page);await wait(2000);const session=await cdp(page),mark=await marker(request),started=Date.now();
 let baseline:{elements:number;heap:number}|undefined;
 for(let i=0;i<1500;i++){
  const r=await control(request,{member_events:1,member_start:i%30,member_phase:Math.floor(i/30)%3,arrivals:1});expect(r.ids).toEqual([ids[i]]);
  if(i>=1000)await page.locator('#composer-text').click({position:{x:8,y:8}});
  if(i===299||i===1499){
   await awaitArrivalFrames(page,[ids[i]]);const sample={elements:await elements(page),heap:await heapAfterGC(session),rows:await rows(page).count()};note({case:'PAGEPATHS A-9',arrival:i+1,...sample});
   expect.soft(sample.rows).toBeLessThanOrEqual(300);
   if(!baseline)baseline=sample;else{expect.soft(sample.elements/baseline.elements).toBeLessThanOrEqual(1.2);expect.soft(sample.heap/baseline.heap).toBeLessThanOrEqual(1.5);}
  }
  await wait(Math.max(0,started+(i+1)*200-Date.now()));
 }
 const perf=await responsiveness(page);expect(perf.paints.length).toBeGreaterThanOrEqual(500);const click=p95(perf.paints.slice(-500).map(x=>x.ms)),reads=since(await trace(request),mark).filter(r=>r.path!=='/api/v1/events');
 note({case:'PAGEPATHS A-9',click_p95_ms:click,total_requests:reads.length});expect.soft(click).toBeLessThanOrEqual(100);expect(reads.length).toBeLessThanOrEqual(1500*3+1500);
 await session.detach();
});
