import {openPhoneSearch} from "./phone-controls";
import {openSettings as openRoomSettings} from "./phone-controls";
import {test,expect,openRoom} from './s1s2-fixture';
import {clearDefaultRecipients,chooseRecipient} from './composer-helpers';
import type {Page,Locator} from '@playwright/test';

async function fallback(control:Locator){return control.evaluateHandle(element=>{
 const visible=(node:HTMLElement)=>node.tabIndex>=0&&!node.matches(':disabled,[aria-disabled="true"]')&&!node.closest('[inert]')&&!!node.getClientRects().length&&getComputedStyle(node).visibility!=='hidden';
 // P-9 (Alice, 2026-11-30): a sideways layout scroller is not a focus region.
 const region=element.closest<HTMLElement>('dialog[open],[role="dialog"],[aria-modal="true"],[data-focus-region]')??element.ownerDocument.querySelector<HTMLElement>("main");
 if(!region)throw new Error('focused control has no contract region');
 const controls=[...region.querySelectorAll<HTMLElement>('button,input,select,textarea,a[href],[tabindex]')].filter(visible);const index=controls.indexOf(element as HTMLElement);
 return {region,expected:controls.slice(index+1).find(node=>!element.contains(node))??controls.slice(0,index).reverse().find(node=>!element.contains(node))??region};
 });}
async function sameFrameRemoval(page:Page,control:Locator,action:()=>Promise<unknown>){
 await control.focus();const target=await fallback(control);const expected=(await target.getProperty('expected')).asElement()!;
 await control.evaluate(element=>{(window as any).__keepplaceFrames=[];const observer=new MutationObserver(()=>{if(!element.isConnected){observer.disconnect();requestAnimationFrame(()=>{(window as any).__keepplaceFrames.push({body:document.activeElement===document.body,active:(document.activeElement as HTMLElement)?.outerHTML.slice(0,400)});});}});observer.observe(document,{subtree:true,childList:true});});
 await action();await page.evaluate(()=>new Promise(requestAnimationFrame));
 expect(await expected.evaluate(node=>node===document.activeElement),'pre-action document-order fallback owns focus').toBe(true);
 expect(await page.evaluate(()=>document.activeElement===document.body)).toBe(false);
 expect(await page.evaluate(()=>(window as any).__keepplaceFrames.some((entry:any)=>entry.body)),'first frame after removal never focuses body').toBe(false);
}
async function activate(page:Page,tab:string){const channels=page.getByRole('button',{name:'Channels',exact:true});if(await channels.isVisible()&&await channels.getAttribute('aria-expanded')!=='true')await channels.click();await page.getByRole('button',{name:tab,exact:true}).click();}
async function addressed(page:Page){await clearDefaultRecipients(page);await chooseRecipient(page,{label:'S1S2 Peer'});}

test('KEEPPLACE A-1 recipient middle last and only removal follows pre-action document order',async({page,room,agent})=>{
 const handles:string[]=[];
 try{
  for(let i=1;i<=2;i++){const identity={connector_protocol:1,adapter_id:'fixture.local',adapter_version:'1',subject_namespace:'fixture',subject_value:`keepplace-extra-${i}`,display_name:`KEEPPLACE Extra ${i}`};expect((await room.coreCall<any>('POST','/v1/sessions/agent:join',{...identity,idempotency_key:`keepplace-extra-${i}`})).status).toBe(200);const attached=await room.coreCall<any>('POST','/v1/sessions/agent',identity);expect(attached.status).toBe(201);handles.push(attached.body.session_handle);}
  await openRoom(page,room);await clearDefaultRecipients(page);for(const label of ['S1S2 Peer','KEEPPLACE Extra 1','KEEPPLACE Extra 2'])await chooseRecipient(page,{label});
  for(const label of ['KEEPPLACE Extra 1','KEEPPLACE Extra 2','S1S2 Peer']){const remove=page.getByRole('button',{name:`Remove ${label}`,exact:true});await sameFrameRemoval(page,remove,()=>remove.press('Enter'));}
 }finally{for(const handle of handles)expect((await room.coreCall('DELETE','/v1/session',undefined,handle)).status).toBe(204);}
 void agent;
});

test('KEEPPLACE A-2 draft attachment removal hands focus to the remaining chip',async({page,room,agent})=>{
 void agent;await openRoom(page,room);await page.locator('input[type="file"]').first().setInputFiles([{name:'first.txt',mimeType:'text/plain',buffer:Buffer.from('first')},{name:'second.txt',mimeType:'text/plain',buffer:Buffer.from('second')}]);
 const remove=page.getByRole('button',{name:'Remove draft attachment first.txt',exact:true});await sameFrameRemoval(page,remove,()=>remove.press('Enter'));
});

test('KEEPPLACE A-3a refused channel save notice Dismiss preserves keyboard place',async({page,room,agent})=>{
 void agent;await openRoom(page,room);
 await page.route(url=>/\/api\/v1\/channels\/[^/]+$/.test(url.pathname),route=>route.request().method()==='PATCH'?route.fulfill({status:403,json:{error:{code:'forbidden',message:'KEEPPLACE controlled refusal'}}}):route.continue());
 await page.getByRole('button',{name:'Edit channel',exact:true}).click();const form=page.locator('.channel-settings');await form.getByRole('textbox',{name:'Description',exact:true}).fill('KEEPPLACE channel draft');await form.getByRole('button',{name:'Save',exact:true}).click();
 const dismiss=page.getByRole('button',{name:'Dismiss error',exact:true});await expect(dismiss).toBeVisible();await sameFrameRemoval(page,dismiss,()=>dismiss.press('Enter'));
});

test('KEEPPLACE A-3b successful Mentions retry hands focus on when shared notice leaves',async({page,room,agent})=>{
 void agent;await openRoom(page,room);let fail=true;
 await page.route(url=>url.pathname.endsWith('/api/v1/messages')&&url.searchParams.has('mentions_member_id'),route=>fail?route.fulfill({status:500,json:{error:{code:'internal',message:'KEEPPLACE mentions refusal'}}}):route.continue());
 await activate(page,'Mentions');const notice=page.getByRole('alert').filter({hasText:'Couldn’t load mentions'});const retry=notice.getByRole('button',{name:'Retry',exact:true});await expect(retry).toBeVisible();fail=false;await sameFrameRemoval(page,retry,()=>retry.press('Enter'));
});

test('KEEPPLACE A-4 newer paging lends focus to pane and keeps it when final button leaves',async({page,room,agent},info)=>{
 test.setTimeout(90000);const session=await room.coreCall<any>('POST','/v1/sessions/operator',{connector_protocol:1,attach_human:true});expect(session.status).toBe(201);const handle=session.body.session_handle;const snapshot=await room.coreCall<any>('GET','/v1/snapshot',undefined,handle);const channel=snapshot.body.channels.find((v:any)=>v.global);let first='';
 for(let i=0;i<201;i++){const r=await room.coreCall<any>('POST','/v1/messages',{channel_id:channel.id,recipient_member_ids:[agent.id],priority:'normal',content:{format:'text/plain',text:`KEEPPLACE history ${i}`}},handle,{'Idempotency-Key':`keepplace-${i}`});expect(r.status).toBe(201);if(!i)first=r.body.message.id;}
 await openRoom(page,room);await openPhoneSearch(page); const search=page.getByRole('combobox',{name:'Search messages',exact:true});await search.fill('KEEPPLACE history 0');await search.press('Enter');const result=page.locator('.search-result').filter({hasText:'KEEPPLACE history 0'}).first();await result.locator('.ui-list-primary').click();
 await expect(page.getByRole('button',{name:'Load newer messages',exact:true})).toBeVisible();const pane=page.locator('#message-scroller');let reads=0;
 for(let i=0;i<5&&await page.getByRole('button',{name:'Load newer messages',exact:true}).count();i++){
  let release!:()=>void;const held=new Promise<void>(done=>{release=done;});let entered=false;
  await page.route(url=>url.pathname.endsWith('/api/v1/messages')&&url.searchParams.has('after_sequence'),async route=>{entered=true;await held;await route.continue();});
  const button=page.getByRole('button',{name:'Load newer messages',exact:true});await button.focus();await button.press('Enter');
  try{await expect.poll(()=>entered).toBe(true);await expect(pane).toBeFocused();release();reads++;await expect.poll(()=>page.getByRole('button',{name:'Loading…',exact:true}).count()).toBe(0);if(await button.count())await expect(button).toBeFocused();else await expect(pane).toBeFocused();}finally{release();await page.unrouteAll({behavior:'wait'});}
 }
 expect(reads).toBeGreaterThan(0);await expect(page.getByRole('button',{name:'Load newer messages',exact:true})).toHaveCount(0);await expect(pane).toBeFocused();void first;
});

test('KEEPPLACE A-5 named send focus returns to composer text box',async({page,room,agent})=>{
 void agent;await openRoom(page,room);await addressed(page);const box=page.getByRole('textbox',{name:'Message',exact:true});await box.fill('KEEPPLACE actual keyboard send');const sent=page.waitForResponse(r=>r.request().method()==='POST'&&new URL(r.url()).pathname.endsWith('/api/v1/messages'));const send=page.getByRole('button',{name:'Send message',exact:true});await send.focus();await send.press('Enter');expect((await sent).status()).toBe(201);await expect(box).toBeFocused();
});

test('KEEPPLACE A-6 disabled Settings Save lends focus to dialog and takes it back on refusal',async({page,room})=>{
 await openRoom(page,room);await openRoomSettings(page);const dialog=page.getByRole('dialog',{name:'Settings',exact:true});await dialog.getByRole('tab',{name:'Access',exact:true}).click();const browsers=dialog.getByRole('region',{name:'Trusted browsers',exact:true});const firstBrowser=browsers.locator('.trusted-browser-list > li').first();const browserName=await firstBrowser.locator('.trusted-browser-name').innerText();await firstBrowser.getByRole('button',{name:`Rename ${browserName}`,exact:true}).click();const name=browsers.getByRole('textbox').first();await name.fill('KEEPPLACE changed name');const save=browsers.getByRole('button',{name:'Save',exact:true});
 let release!:()=>void;const held=new Promise<void>(done=>{release=done;});let entered=false;
 await page.route(url=>/\/trusted-clients\/[^/]+$/.test(url.pathname),async route=>{if(route.request().method()!=='PUT')return route.continue();entered=true;await held;await route.fulfill({status:503,json:{error:{code:'unavailable',message:'KEEPPLACE controlled failed save'}}});});
 try{await save.focus();await save.press('Enter');await expect.poll(()=>entered).toBe(true);await expect(save).toBeDisabled();await expect(dialog).toBeFocused();release();await expect(save).toBeEnabled();await expect(save).toBeFocused();await page.keyboard.press('Tab');expect(await dialog.evaluate(node=>node.contains(document.activeElement))).toBe(true);}finally{release();await page.unrouteAll({behavior:'wait'});}
});
