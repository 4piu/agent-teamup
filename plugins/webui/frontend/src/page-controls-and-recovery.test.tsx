import type {RoomTransport} from "./transport";
// @vitest-environment jsdom
import {act, type ReactNode} from "react";
import {createRoot, type Root} from "react-dom/client";
import {afterEach, beforeEach, expect, it, vi} from "vitest";
import {NewChannelPanel, ChannelPanel} from "./admin-ui";
import {MentionsView} from "./mentions-view";
import {AgentsAfterRestartControl, AgentsAfterRestartStore} from "./agents-after-restart";
import {ConfigSettingsStore} from "./config-settings";
import {renderMarkdown} from "./markdown";
import {HTTPError} from "./transport";
import {TransportResponseLostError, type RoomController} from "./state";
import type {RoomSnapshot, RoomView, Message, MessagePage} from "./types";

let root:Root, host:HTMLDivElement;
beforeEach(()=>{
 vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT",true);
 vi.stubGlobal("requestAnimationFrame",()=>0);
 HTMLDialogElement.prototype.showModal=function(){this.open=true;};
 HTMLDialogElement.prototype.close=function(){this.open=false;};
 host=document.createElement("div");document.body.append(host);root=createRoot(host);
});
afterEach(async()=>{await act(async()=>root.unmount());host.remove();vi.unstubAllGlobals();});
const mount=async(node:ReactNode)=>{await act(async()=>root.render(node));};
const button=(label:string)=>[...document.querySelectorAll<HTMLButtonElement>("button")].find(b=>(b.getAttribute("aria-label")??b.textContent)===label);
const channel={id:"channel",name:"work",description:"",revision:1,global:false,status:"active"};
const snapshot={project:{project_id:"project"},through_sequence:45,caller:{role:"operator",member_id:"me"},channels:[channel],members:[],instructions:[],cohorts:[]} as unknown as RoomSnapshot;
const room={connection:"connected",snapshot,messages:[],hasMore:false,loadingOlder:false} as RoomView;
const message=(n:number)=>({id:`m${n}`,channel_id:"channel",sender_member_id:"me",accepted_sequence:n,content:{format:"text/plain",text:`row ${n}`},created_at:"2026-11-03T00:00:00Z",priority:"normal",recipient_member_ids:[],mentions:[]}) as unknown as Message;
const page=(top:number,bottom:number):MessagePage=>({messages:Array.from({length:top-bottom+1},(_,i)=>message(bottom+i)),has_more:bottom>1,next_at_or_before_sequence:bottom>1?bottom-1:null});

it.each(["sending","uncertain"] as const)("New channel Close remains available while %s",async state=>{
 const close=vi.fn();await mount(<NewChannelPanel room={{...room,channelCreation:{state,name:"new",message:"Kept request"}}} controller={{} as RoomController} close={close}/>);
 expect(button("Close")).toBeDefined();expect(button("Close")!.disabled).toBe(false);
 await act(async()=>button("Close")!.click());expect(close).toHaveBeenCalledOnce();
});
it("two Markdown tables keep keyboard scrolling without repeated regions",()=>{
 const node=document.createElement("div");node.innerHTML=renderMarkdown("| a |\n|---|\n| b |\n\n| c |\n|---|\n| d |");
 expect(node.querySelectorAll(".table-scroll")).toHaveLength(2);
 for(const table of node.querySelectorAll(".table-scroll")){expect(table.getAttribute("tabindex")).toBe("0");expect(table.hasAttribute("role")).toBe(false);expect(table.hasAttribute("aria-label")).toBe(false);}
});
it("the mounted restart row follows shared reads that remove and restore Agent manager", async () => {
  const configured = (revision: string, choice: string) => ({
    revision, entries: [], plugins: {"teamup.session-manager": {restart_policy: {default: choice}}},
  });
  const fetchJSON = vi.fn()
    .mockResolvedValueOnce(configured("r1", "on"))
    .mockResolvedValueOnce({revision: "r2", entries: [], plugins: {}})
    .mockResolvedValueOnce(configured("r3", "off"));
  const wire = {fetchJSON} as unknown as RoomTransport;
  const config = new ConfigSettingsStore(wire);
  await config.load();
  await mount(<AgentsAfterRestartControl store={new AgentsAfterRestartStore(wire, config)} />);
  const select = () => host.querySelector<HTMLSelectElement>("select");
  expect(select()?.value).toBe("on");
  expect(select()?.labels?.[0]?.textContent).toBe("After a restart");

  await act(async () => config.load());
  expect(host.innerHTML).toBe("");

  await act(async () => config.load());
  expect(select()?.value).toBe("off");
});
it("restart read error offers Retry",async()=>{
 const wire={fetchJSON:async()=>{throw new Error("offline");}} as never;
 const config=new ConfigSettingsStore(wire),store=new AgentsAfterRestartStore(wire,config);
 await act(async()=>config.load());
 await mount(<AgentsAfterRestartControl store={store}/>);expect(button("Retry")).toBeDefined();
});
it("Mentions reconnect supersedes an in-flight catch-up and retains loaded overlap",async()=>{
 let delayed:((p:MessagePage)=>void)|undefined;
 const read=vi.fn(async(_id:string,before:number)=>before===46?page(46,27):before===45?page(45,26):before===25?page(25,6):before===26?page(26,7):before===6?page(6,1):page(5,1));
 const controller={mentionedMessages:read,retainMessageWindow:()=>undefined,releaseMessageWindow:()=>undefined} as unknown as RoomController;
 const view=(refresh:number,head=45,currentSnapshot=snapshot)=><MentionsView snapshot={currentSnapshot} feed={0} refresh={refresh} head={head} controller={controller} memberByID={new Map()} open={async()=>true} onChannel={()=>{}}/>;
 await mount(view(0));await act(async()=>button("Load older mentions")!.click());await act(async()=>button("Load older mentions")!.click());
 expect(document.querySelectorAll(".search-result")).toHaveLength(45);
 read.mockImplementationOnce(()=>new Promise(resolve=>{delayed=resolve;}));await mount(view(1,45,{...snapshot}));await mount(view(2,46,{...snapshot,through_sequence:46}));
 expect(document.querySelectorAll(".search-result")).toHaveLength(46);
 await act(async()=>delayed?.(page(45,26)));expect(document.querySelectorAll(".search-result")).toHaveLength(46);
});
it.each([500,"lost",409] as const)("channel save %s has exact Retry only when eligible, and dismiss sends nothing",async failure=>{
 const update=vi.fn(async()=>{throw failure==="lost"?new TransportResponseLostError():new HTTPError(failure,{});});
 const controller={listAttachments:async()=>({attachments:[],next_cursor:null,total_count:0,total_bytes:"0"}),current:()=>room,channelInstruction:async()=>{},updateChannel:update} as unknown as RoomController;
 await mount(<ChannelPanel room={room} controller={controller} channelID="channel" close={()=>{}} showAttachmentMessage={async()=>true}/>);
 const input=document.querySelector<HTMLInputElement>('input:not([type="checkbox"])')!;
 await act(async()=>{Object.getOwnPropertyDescriptor(HTMLInputElement.prototype,"value")!.set!.call(input,"renamed");input.dispatchEvent(new Event("input",{bubbles:true}));});
 await act(async()=>document.querySelector("form")!.dispatchEvent(new Event("submit",{bubbles:true,cancelable:true})));
 expect(update).toHaveBeenCalledOnce();
 if(failure===409)expect(button("Retry")).toBeUndefined();else{
  expect(button("Retry")).toBeDefined();await act(async()=>button("Retry")!.click());expect(update.mock.calls[1]).toEqual(update.mock.calls[0]);
 }
 expect(button("Dismiss error")).toBeDefined();const count=update.mock.calls.length;await act(async()=>button("Dismiss error")!.click());
 expect(document.querySelector('[role="alert"]')).toBeNull();expect(update).toHaveBeenCalledTimes(count);
});

it("removing a message attachment asks for a destructive confirmation",async()=>{
 const {AttachmentItem}=await import("./attachments");const {BrowserResources}=await import("./browser-resources");
 const remove=vi.fn();await mount(<BrowserResources base="/test/" tabID={"a".repeat(32)} loadID={"b".repeat(32)}><AttachmentItem item={{id:"file",file_name:"notes.txt",media_type:"text/plain",size_bytes:4,sha256:"c".repeat(64),removed:false}} owner controller={{removeAttachment:remove} as unknown as RoomController}/></BrowserResources>);
 await act(async()=>button("Remove attachment notes.txt")!.click());expect(button("Remove permanently")?.getAttribute("data-variant")).toBe("destructive");expect(remove).not.toHaveBeenCalled();
});
it("dismissing plugin read and action errors sends no requests; a later success clears them",async()=>{
 const {RuntimeSections}=await import("./runtime-ui");const {RuntimeController}=await import("./runtime");
 const plugin={plugin_id:"example",enabled:false,component_kind:"service",runtime_state:"stopped",managed_adapters:[]};
 let failRead=true,failAction=true;
 const fetchJSON=vi.fn(async(_path:string,init?:RequestInit)=>{
  if(init){if(failAction)throw new HTTPError(500,{});return {};}
  if(failRead)throw new HTTPError(500,{});return {plugins:[plugin]};
 });
 const runtime=new RuntimeController({fetchJSON,later:()=>1,cancelLater:()=>{}} as never);
 const controller={current:()=>room,subscribe:()=>()=>{},runtime,configSettings:new ConfigSettingsStore({} as RoomTransport)} as unknown as RoomController;
 await mount(<RuntimeSections controller={controller} part="plugins"/>);
 let count=fetchJSON.mock.calls.length;await act(async()=>button("Dismiss error")!.click());expect(fetchJSON).toHaveBeenCalledTimes(count);expect(document.querySelector('[role="alert"]')).toBeNull();
 failRead=false;await act(async()=>runtime.refresh());await act(async()=>button("Enable")!.click());expect(document.querySelector('[role="alert"]')).not.toBeNull();
 count=fetchJSON.mock.calls.length;await act(async()=>button("Dismiss error")!.click());expect(fetchJSON).toHaveBeenCalledTimes(count);expect(document.querySelector('[role="alert"]')).toBeNull();
 failAction=false;await act(async()=>button("Enable")!.click());expect(document.querySelector('[role="alert"]')).toBeNull();runtime.stop();
});
