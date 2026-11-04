// @vitest-environment jsdom
import {act} from 'react';
import {createRoot} from 'react-dom/client';
import {it,expect} from 'vitest';
import {AttachmentList} from './attachments';
import {BrowserResources} from './browser-resources';
import {settle} from './paths-fixture';
it('round 3: reconnect keeps deeper attachment rows and reads one merged first page',async()=>{
 (globalThis as any).IS_REACT_ACT_ENVIRONMENT=true;
 let observerCallback:((x:any)=>void)|undefined; (globalThis as any).IntersectionObserver=class { constructor(cb:any){observerCallback=cb;} observe(){} disconnect(){} };
 const el=document.createElement('div');document.body.append(el);const root=createRoot(el);let calls=0;
 const entry=(n:number)=>({id:`att_${n}`,file_name:`file-${n}.txt`,media_type:'text/plain',size_bytes:1,sha256:'a'.repeat(64),removed:false,created_at:'2026-01-01T00:00:00Z',message_id:`msg_${n}`,channel_id:'chn_a'});
 const controller={listAttachments:async(_o:any,_c:any,cursor:any)=>{calls++;return {attachments:Array.from({length:50},(_,i)=>entry((cursor?50:0)+i+1)),next_cursor:cursor?'c100':'c50',total_count:1000,total_bytes:1000};}} as any;
 const render=async(connection:string,revision=0)=>act(async()=>{root.render(<BrowserResources tabID={'a'.repeat(32)} loadID={'b'.repeat(32)} base={'/public/c/'+'a'.repeat(43)+'/'}><AttachmentList room={{connection,attachmentRevision:revision,snapshot:{caller:{role:'operator'},members:[],channels:[]}} as any} controller={controller} showMessage={async()=>true}/></BrowserResources>);await settle();});
 try{
 await render('connected');expect(observerCallback).toBeTruthy();await act(async()=>{observerCallback!([{isIntersecting:true}]);await settle();});expect(el.textContent).toContain('file-100.txt');
 const mark=calls;await render('lost');await render('connected',1);
 expect.soft(el.textContent).toContain('file-100.txt');expect(calls-mark).toBe(1);
 }finally{await act(async()=>root.unmount());el.remove();}
});
