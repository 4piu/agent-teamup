// @vitest-environment jsdom
// Controlled React commit ordering; no browser scheduling or original-trace timing claim.
import {act} from "react";
import {createRoot, type Root} from "react-dom/client";
import {afterEach,beforeEach,expect,it,vi} from "vitest";
import {App} from "./app";
import {RoomController,type RoomTransport} from "./state";
import {BrowserPreferenceStore,BrowserStorageProvider} from "./browser-storage";
import type {Message,MessagePage,RoomSnapshot} from "./types";

let root:Root,host:HTMLDivElement,frames:FrameRequestCallback[];
beforeEach(()=>{
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT",true);
  vi.stubGlobal("matchMedia",()=>({matches:false,addEventListener(){},removeEventListener(){}}));
  vi.stubGlobal("ResizeObserver",class{observe(){}unobserve(){}disconnect(){}});
  frames=[];vi.stubGlobal("requestAnimationFrame",(fn:FrameRequestCallback)=>{frames.push(fn);return frames.length;});
  vi.stubGlobal("cancelAnimationFrame",vi.fn());
  host=document.createElement("div");document.body.append(host);root=createRoot(host);
});
afterEach(async()=>{await act(async()=>root.unmount());host.remove();vi.unstubAllGlobals();});
const message=(n:number):Message=>({id:`m${n}`,accepted_sequence:n,channel_id:"global",sender_member_id:"self",recipient_member_ids:[],priority:"normal",content:{format:"text/plain",text:`message ${n}`},created_at:"2026-11-04T00:00:00Z"});
async function mount(){
  let complete!:(page:MessagePage)=>void;
  const pending=new Promise<MessagePage>(resolve=>{complete=resolve;});
  const wire={fetchJSON:vi.fn(async(path:string)=>{
    if(path.startsWith("/api/v1/messages?"))return pending;
    return {revision:"r",entries:[{key:"display_name",running:"Focus investigation"},{key:"normal_delay_ms",running:0},{key:"low_delay_ms",running:0},{key:"max_attachment_bytes",running:4096},{key:"max_message_bytes",running:8192},{key:"max_message_attachments",running:3}],templates:{},plugins:{}};
  }),events:vi.fn(),later:vi.fn(),cancelLater:vi.fn(),now:()=>0} as unknown as RoomTransport;
  const controller=new RoomController(wire);
  vi.spyOn(controller,"setHumanStatus").mockResolvedValue(undefined as never);
  vi.spyOn(controller,"refreshQuestionCount").mockResolvedValue();
  const snapshot={project:{project_id:"focus"},through_sequence:80,members:[],channels:[{id:"global",name:"global",kind:"room",global:true,status:"active",revision:1}],instructions:[],cohorts:[],room_instructions:{room_id:"r",text:"",revision:1},caller:{role:"operator",member_id:"self"}} as unknown as RoomSnapshot;
  Object.assign(controller,{state:{connection:"connected",snapshot,selectedChannelID:"global",messages:Array.from({length:40},(_,i)=>message(i+41)),hasMore:true,olderCursor:40,loadingOlder:false}});
  const store=new BrowserPreferenceStore({projectID:"focus",publicPrefix:"/focus/"});
  await act(async()=>root.render(<BrowserStorageProvider store={store}><App controller={controller}/></BrowserStorageProvider>));
  const button=host.querySelector<HTMLButtonElement>(".load-older")!;
  button.focus();await act(async()=>button.click());
  frames=[];
  return {button,controller,complete:()=>complete({messages:Array.from({length:40},(_,i)=>message(i+1)),has_more:false,next_at_or_before_sequence:null})};
}

it.each(["commit-first","frame-first","other-focus","navigation"] as const)("A-9 actual App/controller ordering discriminator: %s",async order=>{
  const {button,controller,complete}=await mount();
  if(order==="commit-first")await act(async()=>complete());
  else {
    vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT",false);
    complete();
    for(let i=0;i<30&&!frames.some(fn=>fn.toString().includes("isConnected"));i++)await Promise.resolve();
  }
  const frame=frames.find(fn=>fn.toString().includes("isConnected"));
  expect(controller.current().messages).toHaveLength(80);
  // The page is added by one synchronous commit (MB-11b(2)): there is no interval between the controller's publication and React's commit
  // in which the button is still connected, so the later focus changes act on the committed page.
  if(order!=="commit-first")expect(button.isConnected).toBe(false);
  const other=host.querySelector<HTMLTextAreaElement>("#composer-text")!;
  if(order==="other-focus")other.focus();
  const navigation=[...host.querySelectorAll<HTMLButtonElement>("button")].find(button=>button.textContent==="For you")!;
  if(order==="navigation"){navigation.focus();await act(async()=>navigation.click());}
  frame?.(0);
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT",true);
  await act(async()=>{});
  if(order!=="navigation")expect(host.querySelector("#message-scroller ol")?.getAttribute("data-window-count")).toBe("80");
  expect(button.isConnected).toBe(false);
  if(order==="navigation")expect(document.activeElement).toBe(navigation);
  else if(order==="other-focus")expect(document.activeElement).toBe(other);
  else expect(document.activeElement).toBe(host.querySelector("#message-scroller"));
});

it("both pagers are disabled while either end reads, and only the reading one says Loading (MB-11)",async()=>{
  const {controller,complete}=await mount();
  await act(async()=>complete());
  const c=controller as unknown as {patch:(patch:object)=>void;newerOwner?:number;olderOwner?:number;channelRequest:number};
  await act(async()=>c.patch({hasMore:true,hasNewer:true}));
  const pagers=()=>({older:host.querySelector<HTMLButtonElement>(".load-older")!,newer:host.querySelector<HTMLButtonElement>(".load-newer")!});
  expect([pagers().older.disabled,pagers().newer.disabled]).toEqual([false,false]);
  c.newerOwner=c.channelRequest;await act(async()=>c.patch({}));
  expect([pagers().older.disabled,pagers().newer.disabled]).toEqual([true,true]);
  expect([pagers().older.textContent,pagers().newer.textContent]).toEqual(["Load older messages","Loading…"]);
  c.newerOwner=undefined;c.olderOwner=c.channelRequest;await act(async()=>c.patch({}));
  expect([pagers().older.disabled,pagers().newer.disabled]).toEqual([true,true]);
  expect([pagers().older.textContent,pagers().newer.textContent]).toEqual(["Loading…","Load newer messages"]);
  c.olderOwner=undefined;await act(async()=>c.patch({}));
  expect([pagers().older.disabled,pagers().newer.disabled]).toEqual([false,false]);
});
