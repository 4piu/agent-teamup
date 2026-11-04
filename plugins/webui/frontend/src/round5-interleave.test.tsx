// @vitest-environment jsdom
// PAGEPATHS review round 5: a refresh and an older page read complete in either order without losing rows or fresh totals.
import {act} from 'react';
import {createRoot} from 'react-dom/client';
import {it,expect} from 'vitest';
import {AttachmentList} from './attachments';
import {BrowserResources} from './browser-resources';
import {settle} from './paths-fixture';
const entry=(n:number,channel='chn_a')=>({id:`att_${channel}_${n}`,file_name:`${channel}-file-${n}.txt`,media_type:'text/plain',size_bytes:1,sha256:'a'.repeat(64),removed:false,created_at:'2026-01-01T00:00:00Z',message_id:`msg_${n}`,channel_id:channel});
const page=(offset:number,channel='chn_a')=>({attachments:Array.from({length:50},(_,i)=>entry(offset+i+1,channel)),next_cursor:`c${offset+50}`,total_count:1000,total_bytes:1000});
async function harness(list:any){
 (globalThis as any).IS_REACT_ACT_ENVIRONMENT=true;
 let observe:((x:any)=>void)|undefined;(globalThis as any).IntersectionObserver=class{constructor(cb:any){observe=cb;}observe(){}disconnect(){}};
 const el=document.createElement('div');document.body.append(el);const root=createRoot(el);
 const render=async(connection:string,revision=0,channelID?:string)=>act(async()=>{root.render(<BrowserResources tabID={'a'.repeat(32)} loadID={'b'.repeat(32)} base={'/public/c/'+'a'.repeat(43)+'/'}><AttachmentList channelID={channelID} room={{connection,attachmentRevision:revision,snapshot:{caller:{role:'operator'},members:[],channels:[]}} as any} controller={{listAttachments:list} as any} showMessage={async()=>true}/></BrowserResources>);await settle();});
 return {el,render,more:async()=>act(async()=>{observe!([{isIntersecting:true}]);await settle();}),close:async()=>{await act(async()=>root.unmount());el.remove();}};
}
it('round 5: an in-flight attachment next page does not leave paging stuck across reconnect',async()=>{
 let finish!:(x:any)=>void;
 const h=await harness(async(_order:any,_channel:any,cursor:any)=>cursor?new Promise(r=>{finish=r;}):page(0));
 try{
 await h.render('connected');await h.more();expect(h.el.querySelector('section')!.getAttribute('aria-busy')).toBe('true');
 await h.render('lost');await h.render('connected',1);
 await act(async()=>{finish(page(50));await settle();});
 expect.soft(h.el.textContent).toContain('chn_a-file-50.txt');
 expect(h.el.querySelector('section')!.getAttribute('aria-busy')).toBe('false');
 }finally{await h.close();}
});
it('round 5: changing channel then reconnecting before its first page returns must show that channel',async()=>{
 let finish!:(x:any)=>void;
 const h=await harness(async(_order:any,channel:any)=>channel==='chn_b'?new Promise(r=>{finish=r;}):page(0,'chn_a'));
 try{
 await h.render('connected',0,'chn_a');await h.render('connected',0,'chn_b');await h.render('lost',0,'chn_b');
 await act(async()=>{finish(page(0,'chn_b'));await settle();});
 expect.soft(h.el.textContent).toContain('chn_b-file-1.txt');expect.soft(h.el.textContent).not.toContain('chn_a-file-1.txt');
 expect(h.el.querySelector('section')!.getAttribute('aria-busy')).toBe('false');
 }finally{await h.close();}
});
for(const order of ['refresh-first','page-first'] as const)it(`round 5: ${order}: reconnect first-page additions survive completion of an older next-page read`,async()=>{
 let finish!:(x:any)=>void;let heads=0;
 const fresh={...page(0),attachments:[{...entry(1001),size_bytes:2},...page(0).attachments.slice(0,49)],total_count:1001,total_bytes:1002};
 const h=await harness(async(_order:any,_channel:any,cursor:any)=>cursor?new Promise(r=>{finish=r;}):++heads===1?page(0):fresh);
 try{
 await h.render('connected');await h.more();
 if(order==='page-first')await act(async()=>{finish(page(50));await settle();});
 await h.render('lost');await h.render('connected',1);
 expect(h.el.textContent).toContain('chn_a-file-1001.txt');
 if(order==='refresh-first')await act(async()=>{finish(page(50));await settle();});
 expect.soft(h.el.textContent).toContain('chn_a-file-100.txt');
 expect.soft(h.el.textContent).toContain('chn_a-file-1001.txt');
 expect.soft(h.el.textContent).toContain('1001 files');
 expect(h.el.querySelector('section')!.getAttribute('aria-busy')).toBe('false');
 }finally{await h.close();}
});
