// @vitest-environment jsdom
const emptyRoom = {};
import {act} from "react";
import {createRoot, type Root} from "react-dom/client";
import {renderToStaticMarkup} from "react-dom/server";
import {afterEach, beforeEach, describe, expect, it, vi} from "vitest";
import {ProjectStore} from "./project";
import {ProjectName, ProjectNameSettings} from "./project-name";
import {ConfigSettings} from "./config-settings-ui";
import {ConfigSettingsStore, changedElsewhere, type ConfigDocument} from "./config-settings";
import {ChannelSettings, MemberDetailsForm} from "./admin-ui";
import {RoomController} from "./state";
import {HTTPError, TransportResponseLostError, type RoomTransport} from "./transport";
import type {Member, RoomSnapshot, RoomView} from "./types";

let host: HTMLDivElement, root: Root;
beforeEach(()=>{
 (globalThis as {IS_REACT_ACT_ENVIRONMENT?:boolean}).IS_REACT_ACT_ENVIRONMENT=true;
 HTMLDialogElement.prototype.showModal=function(){this.open=true;};
 HTMLDialogElement.prototype.close=function(){this.open=false;};
 host=document.createElement("div");document.body.append(host);root=createRoot(host);
});
afterEach(async()=>{await act(async()=>root.unmount());host.remove();vi.useRealTimers();delete (globalThis as {IS_REACT_ACT_ENVIRONMENT?:boolean}).IS_REACT_ACT_ENVIRONMENT;});
const doc = (name: string | null = null):ConfigDocument=>({revision:"opaque",problems:[],plugins:{},templates:{},entries:[{label:"Room name",group:"room",unit:"text",minimum:null,maximum:null,never_value:null,key:"display_name",saved:name,running:name,default:null,start_only:false,applies_at_next_start:false,meaning:"null shows none"}]});
const person = (extra:Partial<Member>={}):Member=>({id:"mem_person",display_name:"Ada",description:"",avatar_seed:null,kind:"human",revision:1,membership:"active",presence:"online",activity:null,runtime:null,mail_paused:false,worker:null,control_mode:null,authority_epoch:1,created_at:"2026-10-29T00:00:00Z",updated_at:"2026-10-29T00:00:00Z",last_online_at:null,...extra});
const wire = (fetchJSON:unknown=vi.fn(async()=>doc()))=>({fetchJSON} as unknown as RoomTransport);
async function fill(input:HTMLInputElement|HTMLTextAreaElement,value:string){await act(async()=>{Object.getOwnPropertyDescriptor(input instanceof HTMLTextAreaElement?HTMLTextAreaElement.prototype:HTMLInputElement.prototype,"value")!.set!.call(input,value);input.dispatchEvent(new Event("input",{bubbles:true}));});}
async function submit(){await act(async()=>host.querySelector("form")!.dispatchEvent(new Event("submit",{bubbles:true,cancelable:true})));}

describe("W-1 integration R-8/R-9",()=>{
 it("null project name leaves the header empty and shows None in Settings",async()=>{
  const store=new ProjectStore(wire());await store.load();
  const html=renderToStaticMarkup(<><ProjectName store={store}/><ProjectNameSettings store={store}/></>);
  const holder=document.createElement("div");holder.innerHTML=html;
  expect(holder.querySelector("h1")?.textContent??"").toBe("");expect(holder.querySelector(".project-name-value")?.textContent).toBe("None");expect(holder.textContent).not.toContain("Teamup");
 });
 it.each(["\u0000bad","x".repeat(129)])("rejects invalid project name before PUT: %j",async value=>{
  const fetchJSON=vi.fn(async()=>doc());const store=new ConfigSettingsStore(wire(fetchJSON));await act(async()=>root.render(<ConfigSettings store={store}/>));
  await fill(host.querySelector('input[aria-label="Room name"]')!,value);await submit();
  expect(fetchJSON.mock.calls.some(args=>(args as unknown as [string,RequestInit?])[1]?.method==="PUT")).toBe(false);
  expect(host.textContent).toContain("Use 1–128 characters with no control characters, or leave it empty.");
 });
 it("empty project name saves null and shows the exact help",async()=>{
  let current=doc("Old");const fetchJSON=vi.fn(async(_path:string,init?:RequestInit)=>{if(init?.method==="PUT")current=doc();return current;});
  const store=new ConfigSettingsStore(wire(fetchJSON));await act(async()=>root.render(<ConfigSettings store={store}/>));
  expect(host.textContent).toContain("Leave it empty to show no name.");await fill(host.querySelector('input[aria-label="Room name"]')!,"");await submit();
  const write=fetchJSON.mock.calls.find(([,init])=>init?.method==="PUT");expect(JSON.parse(String(write?.[1]?.body))).toEqual({expected_revision:"opaque",values:{display_name:null}});
 });
 it("explicit Reload keeps a stale edit and saves it against the reread revision",async()=>{
  let current=doc("Old");const writes:unknown[]=[];
  const fetchJSON=vi.fn(async(path:string,init?:RequestInit)=>{
   if(path.endsWith("config:reload"))return {outcome:"unchanged",problems:[]};
   if(init?.method==="PUT"){writes.push(JSON.parse(String(init.body)));throw new HTTPError(409,{error:{code:"config_stale"}});}
   return current;
  });
  const store=new ConfigSettingsStore(wire(fetchJSON));await act(async()=>root.render(<ConfigSettings store={store}/>));await fill(host.querySelector("input")!,"Kept draft");
  current={...doc("Other writer"),revision:"new-opaque"};await act(async()=>store.load());await submit();
  const reload=[...host.querySelectorAll("button")].find(button=>button.textContent==="Reload"&&button.closest('.validation-error[role="alert"]'))!;
  await act(async()=>reload.click());expect(host.querySelector("input")!.value).toBe("Kept draft");await submit();
  expect(writes.at(-1)).toEqual({expected_revision:"new-opaque",values:{display_name:"Kept draft"}});
 });
 it.each(["   ","\u200b\u200c\u200d","\u2060\ufeff","é".repeat(65)])("rejects empty/over-byte member names while keeping drafts: %j",async value=>{
  const updateMember=vi.fn(async()=>{});await act(async()=>root.render(<MemberDetailsForm member={person()} controller={{subscribe: () => () => {}, current: () => emptyRoom, updateMember} as unknown as RoomController} onDone={vi.fn()}/>));
  await fill(host.querySelector("input")!,value);await submit();expect(updateMember).not.toHaveBeenCalled();expect(host.textContent).toContain("Enter a name of up to 128 bytes.");expect(host.querySelector("input")!.value).toBe(value);
 });
 it("counts UTF-8 bytes in name and description and maps room 400",async()=>{
  const updateMember=vi.fn(async()=>{throw new HTTPError(400,{error:{message:"invalid member display metadata"}});});
  await act(async()=>root.render(<MemberDetailsForm member={person()} controller={{subscribe: () => () => {}, current: () => emptyRoom, updateMember} as unknown as RoomController} onDone={vi.fn()}/>));
  await fill(host.querySelectorAll("input")[0],"Éva");await fill(host.querySelectorAll("input")[1],"é");
  expect(host.textContent).toContain("4/128");expect(host.textContent).toContain("2/4096");await submit();expect(host.textContent).toContain("The room refused these details. Check the name and description.");
 });
 it("uses the picker and shows the seed sentence only for a room seed refusal",async()=>{
  const updateMember=vi.fn(async()=>{throw new HTTPError(400,{error:{code:"invalid_request",message:"avatar_seed must be 1 to 64 letters, digits, - or _"}});});
  await act(async()=>root.render(<MemberDetailsForm member={person()} controller={{subscribe: () => () => {}, current: () => emptyRoom, updateMember} as unknown as RoomController} onDone={vi.fn()}/>));
  await act(async()=>host.querySelectorAll<HTMLInputElement>('input[type="radio"]')[1].click());await submit();
  expect(updateMember).toHaveBeenCalled();expect(host.textContent).toContain("Use 1–64 letters, numbers, hyphens or underscores.");
 });

});

describe("W-1 channel instruction R-4/R-5",()=>{
 const channel={kind: "room", id:"chn_channel",name:"general",description:"",global:false,status:"active",revision:1,created_at:"2026-10-29T00:00:00Z",updated_at:"2026-10-29T00:00:00Z"} as const;
 const room={snapshot:{channels:[channel],members:[person()],instructions:[],cohorts:[],caller:{role:"operator",member_id:"mem_person"}} as unknown as RoomSnapshot} as RoomView;
 const mount=async(controller:object)=>act(async()=>root.render(<ChannelSettings room={room} channel={channel} owner={true} controller={{current:()=>room,channelInstruction:async()=>({channel_id:channel.id,revision:0,text:""}),...controller} as unknown as RoomController} />));
 it("shows first revision 0 and a read-only Saving state until confirmation",async()=>{
  let finish!:()=>void;const updateInstruction=vi.fn(()=>new Promise<void>(done=>{finish=done;}));await mount({updateInstruction});
  expect(host.textContent).toContain("Revision 0");await fill(host.querySelector("textarea")!,"Draft instruction");await submit();
  expect(host.textContent).toContain("Saving…");expect(host.querySelector("textarea")!.readOnly).toBe(true);
  expect(updateInstruction).toHaveBeenCalledWith(channel.id,{expected_revision:0,text:"Draft instruction"});await act(async()=>finish());
 });
 it.each([new TransportResponseLostError(),new HTTPError(500)])("IBF X-2 channel instruction retry keeps the same revision and text: %s",async cause=>{
  const updateInstruction=vi.fn().mockRejectedValueOnce(cause).mockResolvedValue(undefined);await mount({updateInstruction});
  await fill(host.querySelector("textarea")!,"Frozen draft");await submit();
  const retry=[...host.querySelectorAll("button")].find(button=>button.textContent==="Retry");expect(retry).toBeTruthy();
  await act(async()=>retry!.click());expect(updateInstruction.mock.calls).toHaveLength(2);expect(updateInstruction.mock.calls[1]).toEqual(updateInstruction.mock.calls[0]);
 });
 it("IBF X-2 channel instruction owner refusal keeps draft and exact sentence",async()=>{
  const updateInstruction=vi.fn().mockRejectedValue(new HTTPError(403));await mount({updateInstruction});
  await fill(host.querySelector("textarea")!,"Kept draft");await submit();
  expect(host.textContent).toContain("Only the room's owner can change instructions.");expect(host.querySelector("textarea")!.value).toBe("Kept draft");
  expect([...host.querySelectorAll("button")].some(button=>button.textContent==="Retry")).toBe(false);
 });
 it("a 409 keeps text and offers Reload with the exact conflict sentence",async()=>{
  const updateInstruction=vi.fn(async()=>{throw new HTTPError(409,{error:{code:"revision_conflict"}});});await mount({updateInstruction});
  await fill(host.querySelector("textarea")!,"Keep this draft");await submit();
  expect(host.querySelector("textarea")!.value).toBe("Keep this draft");expect(host.textContent).toContain(changedElsewhere);expect([...host.querySelectorAll("button")].some(b=>b.textContent==="Reload")).toBe(true);
 });
 it("channel conflict Reload replaces its draft with the current instruction",async()=>{
  const updateInstruction=vi.fn(async()=>{throw new HTTPError(409,{error:{code:"revision_conflict"}});});let reads=0;
  await mount({updateInstruction,channelInstruction:async()=>({channel_id:channel.id,revision:++reads===1?0:2,text:reads===1?"":"Other writer"})});
  await fill(host.querySelector("textarea")!,"Draft");await submit();
  await act(async()=>[...host.querySelectorAll("button")].find(button=>button.textContent==="Reload")!.click());
  expect(host.querySelector("textarea")!.value).toBe("Other writer");
 });

});


describe("W-1 controller confirmation fences R-2/R-4/R-8",()=>{
 it("maps GET 404 for a known channel to an empty revision-0 editor without swallowing a missing channel",async()=>{
  const controller=new RoomController(wire(vi.fn(async()=>{throw new HTTPError(404,{error:{code:"not_found"}});})));
  Object.assign(controller,{state:{...controller.current(),snapshot:{members:[],channels:[{id:"chn_known"}],instructions:[]}}});
  await expect(controller.channelInstruction("chn_known")).resolves.toMatchObject({channel_id:"chn_known",text:"",revision:0});
  await expect(controller.channelInstruction("chn_missing")).rejects.toBeInstanceOf(HTTPError);
 });
 it("keeps the old header through pending save, blocks focus reads and accepts the confirmed reread",async()=>{
  let current=doc("Before"),finish!:(value:unknown)=>void;
  const fetchJSON=vi.fn(async(_path:string,init?:RequestInit):Promise<unknown>=>init?.method==="PUT"?new Promise(done=>{finish=done;}):current);
  const controller=new RoomController(wire(fetchJSON));await controller.project.load();
  const saving=controller.configSettings.save({expected_revision:"opaque",values:{display_name:"After"}});
  current=doc("After");const requested=controller.configSettings.load();await controller.project.load();
  expect(controller.project.current().displayName).toBe("Before");expect(fetchJSON).toHaveBeenCalledTimes(2);
  finish({revision:"new",lines:[]});await saving;await requested;expect(controller.project.current().displayName).toBe("After");
 });
 it("retires independent project reads when a settings save begins",async()=>{
  let old!:(value:unknown)=>void,confirm!:(value:unknown)=>void;
  const fetchJSON=vi.fn(async(_path:string,init?:RequestInit):Promise<unknown>=>init?.method==="PUT"?new Promise(done=>{confirm=done;}):doc("Confirmed"));
  fetchJSON.mockImplementationOnce(()=>new Promise(done=>{old=done;}));const controller=new RoomController(wire(fetchJSON));
  const earlier=controller.project.load(),saving=controller.configSettings.save({expected_revision:"opaque",values:{display_name:"Confirmed"}});
  old(doc("Premature"));await earlier;expect(controller.project.current().displayName).toBeNull();confirm({});await saving;expect(controller.project.current().displayName).toBe("Confirmed");
 });
});
