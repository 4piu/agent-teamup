import {openSettings as openRoomSettings} from "./phone-controls";
import {attachmentRowAction} from "./attachment-row-actions";
import {expect, type APIRequestContext, type Locator, type Page} from '@playwright/test';
import {openPaired} from './auth-helpers';
import {mock, paint, rows, expectConnected} from './pagescale-helpers';
export {mock, paint, rows};
export type ReadTrace={id:number;method:string;path:string;query:string;start:number;end?:number;status?:number;ids?:string[]};
export async function control(request:APIRequestContext, data:Record<string,unknown>){const r=await request.post(`${mock}/test/pagepaths/action`,{data});expect(r.ok()).toBe(true);return r.json();}
export async function trace(request:APIRequestContext):Promise<ReadTrace[]>{return (await(await request.get(`${mock}/test/read-trace`)).json()).trace;}
export const since=(all:ReadTrace[],mark:number)=>all.filter(r=>r.id>mark);
export const historyReads=(all:ReadTrace[])=>all.filter(r=>r.path==='/api/v1/messages'&&new URLSearchParams(r.query).has('channel_id'));
export const messageReads=(all:ReadTrace[])=>all.flatMap(r=>{
  if(r.method!=='GET')return [];
  if(/^\/api\/v1\/messages\/[^/]+$/.test(r.path))return [r];
  if(r.path!=='/api/v1/messages:batch-get')return [];
  return (new URLSearchParams(r.query).get('message_ids')??'').split(',').filter(Boolean)
    .map(id=>({...r,path:`/api/v1/messages/${id}`}));
});
export async function marker(request:APIRequestContext){return Math.max(0,...(await trace(request)).map(r=>r.id));}
export async function seed(request:APIRequestContext,jumpOnly=false){
  expect((await request.post(`${mock}/test/reset`)).ok()).toBe(true);
  const r=await request.post(`${mock}/test/pagepaths/seed`,{data:{jump_only:jumpOnly}});expect(r.ok()).toBe(true);return r.json();
}
export async function start(page:Page){await openPaired(page);await expectConnected(page);await expect(rows(page).first()).toBeVisible();await paint(page);}
export async function attachments(page:Page){
  await openRoomSettings(page);
  const panel=page.getByRole('dialog',{name:'Settings',exact:true});
  await panel.getByRole('tab',{name:'Attachments',exact:true}).click();
  const list=panel.getByRole('region',{name:'Room attachments'});
  await expect(list).not.toHaveAttribute('aria-busy','true');await expect(list.locator('[data-attachment-id]').first()).toBeVisible();return list;
}
export const attachmentAction=(page:Page,n:number)=>attachmentRowAction(page.locator(`[data-attachment-id="att_path_${n}"]`),`path-${n}.log`,'Go to message');
export const shownIDs=(page:Page)=>rows(page).evaluateAll(items=>items.map(el=>el.getAttribute('data-message-id')!));
export const anchorOffset=(page:Page,id:string)=>page.evaluate(id=>{const row=document.querySelector(`li[data-message-id="${id}"]`),box=document.querySelector('#message-scroller');return row&&box?row.getBoundingClientRect().top-box.getBoundingClientRect().top:null;},id);

/** Activation -> focused, revealed row is measured inside the page. No absent
 * locator assertion or Playwright accessibility snapshot runs in the span. */
export async function revealWithin(page:Page, action:Locator, id:string, deadline=2000){
  await page.evaluate(({id,deadline})=>{
    const w=window as unknown as {__jumpProbe:Promise<{ms:number;focused:boolean;visible:boolean}>};
    w.__jumpProbe=new Promise(resolve=>document.addEventListener('click',()=>{
      const start=performance.now();const frame=()=>{
        const row=document.querySelector<HTMLElement>(`#message-scroller li[data-message-id="${id}"]`),box=document.querySelector('#message-scroller');
        const a=row?.getBoundingClientRect(),b=box?.getBoundingClientRect();
        const focused=!!row?.contains(document.activeElement),visible=!!a&&!!b&&a.height>0&&a.bottom>b.top&&a.top<b.bottom;
        const ms=performance.now()-start;
        if(focused&&visible||ms>=deadline)return resolve({ms,focused,visible});requestAnimationFrame(frame);
      };requestAnimationFrame(frame);
    },{capture:true,once:true}));
  },{id,deadline});
  await action.click();
  const measured=await page.evaluate(()=>(window as unknown as {__jumpProbe:Promise<{ms:number;focused:boolean;visible:boolean}>}).__jumpProbe);
  expect.soft(measured.focused,`${id} focused`).toBe(true);expect.soft(measured.visible,`${id} revealed`).toBe(true);expect.soft(measured.ms,`${id} activation to reveal`).toBeLessThanOrEqual(deadline);
  return measured;
}
export async function openDrawer(page:Page){const toggle=page.getByRole('button',{name:'Channels',exact:true});if(await toggle.isVisible()&&await toggle.getAttribute('aria-expanded')!=='true')await toggle.click();}
export async function summary(request:APIRequestContext){return (await(await request.get(`${mock}/test/pagepaths/unread`)).json());}
export async function assertBadges(page:Page,expected:{channels:Array<{channel_id:string;unread:number;first_unread_message_id:string}>}){
  await openDrawer(page);
  for(const c of expected.channels){const name=c.channel_id==='chn_global'?'global':c.channel_id.replace('chn_path_','path-');await expect(page.getByRole('button',{name:new RegExp(`^Jump to first unread in # ${name}: ${c.unread} unread messages`)})).toBeVisible();}
}
