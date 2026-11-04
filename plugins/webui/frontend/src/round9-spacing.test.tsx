// @vitest-environment jsdom
// PAGEPATHS review round 9: a timer left armed by an already-served trigger adds no refresh.
import {act} from "react";
import {createRoot} from "react-dom/client";
import {beforeEach,afterEach,it,expect,vi} from "vitest";
import {AttachmentList} from "./attachments";
import {BrowserResources} from "./browser-resources";
beforeEach(()=>{vi.useFakeTimers({toFake:["Date","setTimeout","clearTimeout"]});vi.setSystemTime(100000);(globalThis as any).IS_REACT_ACT_ENVIRONMENT=true;});
afterEach(()=>{vi.useRealTimers();});
const page=()=>({attachments:[],next_cursor:null,total_count:0,total_bytes:0});
async function harness(){
 const starts:number[]=[],pending:Array<(x:unknown)=>void>=[];
 const list=()=>new Promise(resolve=>{starts.push(Date.now());pending.push(resolve);});
 const el=document.createElement("div");document.body.append(el);const root=createRoot(el);
 let rev=0;
 const render=async()=>act(async()=>{root.render(<BrowserResources tabID={"a".repeat(32)} loadID={"b".repeat(32)} base={"/public/c/"+"a".repeat(43)+"/"}><AttachmentList room={{connection:"connected",attachmentRevision:rev,snapshot:{caller:{role:"operator"},members:[],channels:[]}} as any} controller={{listAttachments:list} as any} showMessage={async()=>true}/></BrowserResources>);await vi.advanceTimersByTimeAsync(0);});
 const answer=async()=>act(async()=>{pending.shift()!(page());await vi.advanceTimersByTimeAsync(0);});
 const advance=async(ms:number)=>act(async()=>{await vi.advanceTimersByTimeAsync(ms);});
 const trigger=async()=>{rev++;await render();};
 const close=async()=>{await act(async()=>root.unmount());el.remove();};
 await render();await answer();return {starts,answer,advance,trigger,close};
}
it.each(["during-request","after-response"])("delayed response anchors spacing for %s triggers",async(order)=>{
 const h=await harness();try{
  await h.trigger();expect(h.starts).toHaveLength(2);
  await h.advance(3000);
  if(order==="during-request"){await h.trigger();await h.trigger();expect(h.starts).toHaveLength(2);}
  const ended=Date.now();await h.answer();
  if(order==="after-response"){await h.advance(2000);await h.trigger();await h.trigger();expect(h.starts).toHaveLength(2);await h.advance(2999);}else await h.advance(4999);
  expect(h.starts).toHaveLength(2);await h.advance(1);expect(h.starts).toHaveLength(3);expect(h.starts[2]).toBe(ended+5000);
  await h.answer();await h.advance(10000);expect(h.starts).toHaveLength(3);
 }finally{await h.close();}
});
it("round 9: a delayed cooldown callback does not add a refresh after its triggers have been handled",async()=>{
 const originalSetTimeout=globalThis.setTimeout;
 const timer=vi.spyOn(globalThis,"setTimeout").mockImplementation(((fn:any,ms?:number,...args:any[])=>originalSetTimeout(fn,ms===4000?7000:ms,...args)) as any);
 const h=await harness();try{
  await h.trigger();await h.advance(1000);await h.answer();
  await h.advance(1000);await h.trigger(); // cooldown timer would normally fire 4 s later
  // Browser timer scheduling is delayed, as when a tab is throttled; an arrival is processed first.
  await h.advance(5000);await h.trigger();expect(h.starts).toHaveLength(3);
  await h.advance(2000); // previously queued callback now runs while the new refresh is in flight
  expect(h.starts).toHaveLength(3);
  await h.answer();await h.advance(5000);
  expect(h.starts).toHaveLength(3);
 }finally{await h.close();timer.mockRestore();}
});
