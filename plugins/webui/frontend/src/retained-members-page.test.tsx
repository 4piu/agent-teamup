// @vitest-environment jsdom
import {act} from "react";
import {createRoot, type Root} from "react-dom/client";
import {afterEach, beforeEach, describe, expect, it, vi} from "vitest";
import {App} from "./app";
import {RoomController} from "./state";
import {BrowserPreferenceStore, BrowserStorageProvider} from "./browser-storage";
import {HTTPError, type RoomTransport} from "./transport";
import type {Member, Message, RoomSnapshot, RoomView} from "./types";

const at = "2026-09-20T12:00:00Z";
const owner: Member = {id:"owner",display_name:"Owner",kind:"human",avatar_seed:null,membership:"active",presence:"online",activity:null,runtime:null,worker:null,control_mode:null,revision:1,authority_epoch:1,created_at:at,updated_at:at,last_online_at:null};
const removed: Member = {...owner,id:"removed",kind:"agent",display_name:"RemovedRecipient",membership:"dismissed",presence:"offline"};
// Canonical Message.Document() shape after send -> dismiss: retained receipt,
// but the dismissed member is absent from the actual fresh snapshot's members.
const message: Message = {id:"msg_retained",accepted_sequence:6,sender_member_id:owner.id,channel_id:"chn_room",recipient_member_ids:[removed.id],content:{format:"text/plain",text:"Retained receipt"},priority:"normal",created_at:at,reply_by:null,read_state:[{member_id:removed.id,owes_reply: true, seen_at:null,replied_at:null,reply_state:null}]};
let host: HTMLDivElement, root: Root, controller: RoomController, state: RoomView;
let notify: (state: RoomView) => void;
function snapshot(): RoomSnapshot { return {project:{project_id:"prj_test"},through_sequence:6,members:[owner],channels:[{id:"chn_room",kind:"room",name:"room",global:true,status:"active",revision:1,created_at:at,updated_at:at}],cohorts:[],instructions:[],room_instructions:{room_id:"room_test",text:"",revision:0,author_role:null,author_member_id:null,updated_at:null},caller:{role:"operator",member_id:owner.id},live:{members:[owner],runtime:{state:"ready"}}}; }
beforeEach(() => {
  (globalThis as {IS_REACT_ACT_ENVIRONMENT?:boolean}).IS_REACT_ACT_ENVIRONMENT=true;
  vi.stubGlobal("matchMedia",vi.fn(()=>({matches:false,addEventListener:()=>undefined,removeEventListener:()=>undefined})));
  vi.stubGlobal("ResizeObserver",class {observe(){} disconnect(){} unobserve(){}});
  HTMLElement.prototype.scrollIntoView=()=>undefined;
  host=document.createElement("div");document.body.append(host);root=createRoot(host);
  state={connection:"connected",snapshot:snapshot(),selectedChannelID:"chn_room",messages:[message],hasMore:false,loadingOlder:false};
});
afterEach(async()=>{await act(async()=>root.unmount());controller?.stop();host.remove();vi.restoreAllMocks();vi.unstubAllGlobals();delete (globalThis as {IS_REACT_ACT_ENVIRONMENT?:boolean}).IS_REACT_ACT_ENVIRONMENT;});
async function mount(read: () => Promise<Member>) {
  const fetchJSON=vi.fn(async (path:string) => {
    if(path===`/api/v1/members/${removed.id}`)return read();
    if(path.includes("sidebar-order"))return {revision:0,channels:[],members:[]};
    if(path.includes("unread"))return {entries:[]};
    return {};
  });
  controller=new RoomController({fetchJSON,later:()=>1,cancelLater:()=>undefined} as unknown as RoomTransport);
  vi.spyOn(controller,"current").mockImplementation(()=>state);
  vi.spyOn(controller,"subscribe").mockImplementation(listener=>{notify=listener;listener(state);return ()=>undefined;});
  vi.spyOn(controller,"markPresentedSeen").mockResolvedValue();
  const store=new BrowserPreferenceStore({projectID:"prj_test",publicPrefix:"/test/"},()=>({getItem:()=>null,setItem:()=>undefined} as unknown as Storage));
  await act(async()=>root.render(<BrowserStorageProvider store={store}><App controller={controller}/></BrowserStorageProvider>));
  return fetchJSON;
}
const warning=()=>host.querySelector(".read-closed")?.textContent;
async function reread() { await act(async()=>{state={...state,snapshot:snapshot()};notify(state);}); }
describe("P5 R-14 real reader shape",()=>{
  it("looks up the dismissed recipient omitted by a fresh snapshot and renders its retained name",async()=>{
    const read=vi.fn(async()=>removed);await mount(read);
    expect(state.snapshot!.members.some(member=>member.id===removed.id)).toBe(false);
    expect(warning()).toBe("⚠ RemovedRecipient: Removed");expect(read).toHaveBeenCalledOnce();
    await reread();expect(read).toHaveBeenCalledOnce();
  });
  it("omits pending receipts, including seen ones, and updates after the member resolves",async()=>{
    let resolve!: (member:Member)=>void;
    state={...state,messages:[{...message,read_state:[{...message.read_state![0],seen_at:at}]}]};
    await mount(()=>new Promise(done=>{resolve=done;}));
    expect(host.querySelector(".read-state")).toBeNull();
    await act(async()=>resolve(removed));expect(warning()).toBe("⚠ RemovedRecipient: Removed");
  });
  it("lets the authoritative snapshot win over a cached answer",async()=>{
    await mount(async()=>removed);expect(warning()).toBe("⚠ RemovedRecipient: Removed");
    await act(async()=>{state={...state,snapshot:{...snapshot(),members:[owner,{...removed,display_name:"Authoritative name"}]}};notify(state);});
    expect(warning()).toBe("⚠ Authoritative name: Removed");
  });
  it("uses the specified stand-in on an authoritative 404",async()=>{
    await mount(async()=>{throw new HTTPError(404);});
    expect(warning()).toBe("⚠ a removed member: Removed");
  });
  it("logs a failure, omits its receipt and retries only once at the next authoritative snapshot",async()=>{
    const log=vi.spyOn(console,"error").mockImplementation(()=>undefined);
    const error=new Error("lookup unavailable");const read=vi.fn(async()=>{throw error;});await mount(read);
    expect(log).toHaveBeenCalledWith(expect.any(String),error);expect(warning()).toBeUndefined();
    await act(async()=>notify({...state,messages:[...state.messages]}));expect(read).toHaveBeenCalledTimes(1);
    await act(async()=>{state={...state,snapshot:{...state.snapshot!,members:[...state.snapshot!.members]}};notify(state);});
    expect(read).toHaveBeenCalledTimes(1);
    await reread();expect(read).toHaveBeenCalledTimes(2);expect(warning()).toBeUndefined();
    await reread();expect(read).toHaveBeenCalledTimes(2);
  });
  it("AT-399: a lookup that finishes with a failure still shows the row's receipt, though no member entry was added",async()=>{
    vi.spyOn(console,"error").mockImplementation(()=>undefined);
    const unknown="mem_unknown";
    state={...state,messages:[{...message,id:"msg_unknown",sender_member_id:owner.id,recipient_member_ids:[unknown],read_state:[{member_id:unknown,seen_at:null,replied_at:null} as never]}]};
    let fail!: () => void;
    const fetchJSON=vi.fn(async (path:string) => {
      if(path===`/api/v1/members/${unknown}`)return new Promise((_,reject)=>{fail=()=>reject(new HTTPError(503));});
      if(path.includes("sidebar-order"))return {revision:0,channels:[],members:[]};
      if(path.includes("unread"))return {entries:[]};
      return {};
    });
    controller=new RoomController({fetchJSON,later:()=>1,cancelLater:()=>undefined} as unknown as RoomTransport);
    vi.spyOn(controller,"current").mockImplementation(()=>state);
    vi.spyOn(controller,"subscribe").mockImplementation(listener=>{notify=listener;listener(state);return ()=>undefined;});
    vi.spyOn(controller,"markPresentedSeen").mockResolvedValue();
    const store=new BrowserPreferenceStore({projectID:"prj_test",publicPrefix:"/test/"},()=>({getItem:()=>null,setItem:()=>undefined} as unknown as Storage));
    await act(async()=>root.render(<BrowserStorageProvider store={store}><App controller={controller}/></BrowserStorageProvider>));
    expect(host.querySelector(".read-state")).toBeNull();
    await act(async()=>fail());
    expect(host.querySelector(".read-state .receipt-trigger")?.getAttribute("aria-label")).toBe("Sent; show who");
  });
});
