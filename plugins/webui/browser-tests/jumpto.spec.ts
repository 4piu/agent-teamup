import {expect,test,type Page} from './csp-test';
import {anchorOffset,attachmentAction,attachments,seed,start,revealWithin,marker,trace,since,historyReads,messageReads,shownIDs,mock,paint,openDrawer,control} from './pagepaths-helpers';
import {observeArrivalFrames,awaitArrivalFrames} from './arrival-frame-observer';
import {topAligned} from './readscroll-fixture';
import {openSettings, toggleChoiceAtPaintedCenter} from './phone-controls';
import {expectWindowCount,firstVisibleArticle,windowCount} from './conversation-window';
import {batchReadsMessage} from './message-batch-route';

async function scrollNewerToFoot(page: Page) {
 const scroller = page.locator('#message-scroller');
 const seen: string[] = [];
 await scroller.hover();
 for (let step = 0; step < 250; step++) {
  const view = await scroller.evaluate(element => {
   const box = element.getBoundingClientRect();
   const visible = [...element.querySelectorAll<HTMLElement>('li[data-message-id]')].filter(row => {
    const rect = row.getBoundingClientRect();
    return rect.bottom > box.top && rect.top < box.bottom;
   });
   return {
    ids: visible.map(row => row.dataset.messageId!),
    top: element.scrollTop,
    remaining: element.scrollHeight - element.clientHeight - element.scrollTop,
    stepSize: Math.floor(element.clientHeight / 2)
   };
  });
  expect(view.ids.length).toBeGreaterThan(0);
  expect(new Set(view.ids).size).toBe(view.ids.length);
  const overlapStart = seen.indexOf(view.ids[0]);
  if (seen.length) expect(overlapStart, 'consecutive viewport samples overlap').toBeGreaterThanOrEqual(0);
  const overlap = seen.length ? seen.length - overlapStart : 0;
  expect(view.ids.slice(0, overlap)).toEqual(seen.slice(seen.length - overlap));
  seen.push(...view.ids.slice(overlap));
  if (view.remaining <= 1) return seen;
  await page.mouse.wheel(0, view.stepSize);
  // A virtual list's pixel offsets can change as its rows are measured.
  await expect.poll(() => scroller.evaluate(element => element.scrollTop)).not.toBe(view.top);
  await paint(page);
 }
 throw new Error('scrolling did not reach the foot of the loaded conversation');
}

// JUMPTO 41186bd: real browser uses committed shipping assets and the shared
// room-API fixture. Both desktop and phone projects exercise each journey.
test.afterEach(async({request})=>{await request.post(`${mock}/test/reset`);});
for(const [label,n]of [['oldest',1],['20 pages',4500],['2 pages',6250]]as const){
 test(`JUMPTO A-1 ${label}: attachment jump is three reads, parallel pages, focused within 2s`,async({page,request})=>{
  test.setTimeout(60000);await seed(request,true);await start(page);await attachments(page);
  // Hold the two bounded page requests until both have started. A serial
  // implementation cannot finish the first within the reveal deadline.
  let starts=0,release!:()=>void;const both=new Promise<void>(resolve=>{release=resolve;});
  await page.route('**/api/v1/messages?**',async route=>{
   const q=new URL(route.request().url()).searchParams;
   const matches=q.get('limit')==='60'&&q.get('at_or_before_sequence')===String(100+n)||q.get('limit')==='100'&&q.get('after_sequence')===String(100+n);
   if(matches){starts++;if(starts===2)release();await Promise.race([both,new Promise(done=>setTimeout(done,2500))]);}
   await route.continue();
  });
  const mark=await marker(request);
  await revealWithin(page,await attachmentAction(page,n),`msg_path_0_${n}`);
  const reads=since(await trace(request),mark).filter(r=>r.method==='GET'&&(r.path==='/api/v1/messages'||r.path.startsWith('/api/v1/messages/')));
  expect(reads).toHaveLength(3);expect(messageReads(reads).map(r=>r.path)).toEqual([`/api/v1/messages/msg_path_0_${n}`]);
  const pages=historyReads(reads);expect(pages).toHaveLength(2);expect(starts,'both bounded pages started before either was released').toBe(2);
  const older=pages.find(r=>new URLSearchParams(r.query).has('at_or_before_sequence'))!,newer=pages.find(r=>new URLSearchParams(r.query).has('after_sequence'))!;
  expect(new URLSearchParams(older.query).get('limit')).toBe('60');expect(new URLSearchParams(newer.query).get('limit')).toBe('100');
  expect(new URLSearchParams(older.query).get('at_or_before_sequence')).toBe(String(100+n));expect(new URLSearchParams(newer.query).get('after_sequence')).toBe(String(100+n));
  expect(await windowCount(page)).toBeLessThanOrEqual(160);
 });
}
test('JUMPTO A-2 newer pages, latest and live arrival preserve order without gaps or duplicates',async({page,request})=>{
 test.setTimeout(60000);await seed(request,true);const next=6601;await observeArrivalFrames(page,[`msg_live_path_${next}`]);await start(page);
 // This journey exercises three manual loads. Leave the next read for the
 // button so the user can scroll all the way through each returned page.
 await openSettings(page);
 const settings = page.getByRole('dialog', {name: 'Settings'});
 const autoLoad = settings.getByRole('checkbox', {name: 'Load on scroll', exact: true});
 await expect(autoLoad).toBeChecked();
 await toggleChoiceAtPaintedCenter(page, autoLoad);
 await expect(autoLoad).not.toBeChecked();
 await settings.getByRole('button', {name: 'Close', exact: true}).click();
 await expect(settings).toHaveCount(0);
 await attachments(page);await revealWithin(page,await attachmentAction(page,1),'msg_path_0_1');
 for(let i=0;i<3;i++){
  const before=await windowCount(page);const button=page.getByRole('button',{name:'Load newer messages',exact:true});await button.scrollIntoViewIfNeeded();
  await paint(page);
  const anchor = await firstVisibleArticle(page);
  const offset = await anchorOffset(page, anchor.id);
  expect(offset).not.toBeNull();
  const response=page.waitForResponse(r=>{const url=new URL(r.url());return url.pathname.endsWith('/api/v1/messages')&&url.searchParams.has('after_sequence')&&r.request().method()==='GET';});
  await button.click();
  const body=await(await response).json()as{messages:Array<{id:string}>};
  const returned = body.messages.map(message => message.id);
  await expectWindowCount(page, Math.min(300, before + 100));
  await paint(page);
  const after = await anchorOffset(page, anchor.id);
  expect(after, 'the reading anchor remains mounted after Load newer').not.toBeNull();
  expect(Math.abs(after! - offset!), 'Load newer preserves the reading offset').toBeLessThanOrEqual(4);
  const ids = await scrollNewerToFoot(page);
  expect(ids.slice(-returned.length)).toEqual(returned);
  const numbers=ids.map(id=>Number(id.split('_').at(-1)));expect(new Set(ids).size).toBe(ids.length);expect(numbers).toEqual(Array.from({length:numbers.length},(_,j)=>numbers[0]+j));
  expect(await windowCount(page)).toBe(Math.min(300,before+100));
 }
 await page.getByRole('button',{name:/^Jump to latest/}).click();await expect(page.locator('[data-message-id="msg_path_0_6500"]')).toBeVisible();
 await control(request,{arrivals:1});await awaitArrivalFrames(page,[`msg_live_path_${next}`]);
});
test('JUMPTO A-3 first unread 2000 messages back is top-aligned and focused without changing its badge until Seen',async({page,request})=>{
 test.setTimeout(60000);await seed(request,true);
 // Mark a target and two neighbours unread, all far from the initially shown latest.
 for(const n of[4500,4501,4502])await request.post(`${mock}/test/update-read-state`,{data:{id:`msg_path_0_${n}`,read_state:[{member_id:'human_self',seen_at:null,reply_state:null,replied_at:null}]}});
 let releaseSeen!:()=>void;const seenGate=new Promise<void>(resolve=>{releaseSeen=resolve;});
 await page.route(url=>url.pathname.endsWith('/inbox:seen'),async route=>{await seenGate;try{await route.continue();}catch{/* Page teardown may close a held request. */}});
 try{
 await start(page);await openDrawer(page);const action=page.getByRole('button',{name:/^Jump to first unread in # global: 3 unread messages/});await expect(action).toBeVisible();
 await revealWithin(page,action,'msg_path_0_4500');await openDrawer(page);await expect(action).toBeVisible();
 await topAligned(page,'msg_path_0_4500');
 }finally{releaseSeen();}
});
test('JUMPTO A-4 target 404 and page 500 leave the original window intact with visible refusal',async({page,request})=>{
 test.setTimeout(60000);await seed(request,true);await start(page);const before=await shownIDs(page);await attachments(page);
 const missingTarget=(url:URL)=>batchReadsMessage(url,'msg_path_0_1');
 await page.route(missingTarget,r=>r.fulfill({json:{messages:[],missing_message_ids:['msg_path_0_1']}}));
 await (await attachmentAction(page,1)).click();await expect(page.getByRole('alert').filter({hasText:"This message isn't available."})).toBeVisible();expect(await shownIDs(page)).toEqual(before);
 await page.unroute(missingTarget);
 await page.route('**/api/v1/messages?**',r=>new URL(r.request().url()).searchParams.has('at_or_before_sequence')?r.fulfill({status:500,contentType:'application/json',body:JSON.stringify({error:{code:'internal',message:'Injected history failure.'}})}):r.continue());
 await (await attachmentAction(page,1)).click();const failedRow=page.locator('[data-attachment-id="att_path_1"]');await expect(failedRow.getByRole('alert')).toHaveText("Couldn't open the message.");await expect(failedRow.getByRole('button',{name:'Retry',exact:true})).toBeVisible();expect(await shownIDs(page)).toEqual(before);
});
test('JUMPTO A-5 a target already shown reveals with zero room reads',async({page,request})=>{
 await seed(request,true);await start(page);await attachments(page);const mark=await marker(request);await revealWithin(page,await attachmentAction(page,6500),'msg_path_0_6500');await paint(page);
 expect(since(await trace(request),mark).filter(r=>r.method==='GET'&&r.path.startsWith('/api/')&&r.path!=='/api/v1/events')).toEqual([]);
});
