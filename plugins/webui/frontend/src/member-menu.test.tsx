// @vitest-environment jsdom
import { afterEach, expect, it, vi } from "vitest";
import { MemberMenu, managedActions, orderActions, profileChangeExplanation } from "./member-menu";
import type { Member, WorkerHost } from "./types";
const member = { id: "mem_a", kind: "agent", control_mode: "managed", worker: { host_id: "svc_a", adapter: "claude-stream-json", state: "running", sub_state: "busy" } } as Member;
it("P6 lifecycle controls require a connected host and room-declared managed ownership", () => { const choose = vi.fn(), hosts = [{ host_id: "svc_a" } as WorkerHost]; expect(managedActions(member, [], choose)).toEqual([]); expect(managedActions({ ...member, control_mode: "byoc" }, hosts, choose)).toEqual([]); const actions = managedActions(member, hosts, choose); expect(actions.map(action => action.label)).toEqual(["Stop"]); actions[0].run(); expect(choose).toHaveBeenCalledWith("stop", "Stop"); });
it("keeps sidebar movement reasons and profile explanations", () => { const up = vi.fn(), down = vi.fn(); const actions = orderActions({ up, down, upUnavailable: "Already first" }); expect(actions[0].unavailable).toBe("Already first"); actions[1].run(); expect(down).toHaveBeenCalledOnce(); expect(profileChangeExplanation(false)).toContain("Plugins remain under the room owner's control."); });
let cleanup = () => { };
afterEach(() => {cleanup();vi.unstubAllGlobals();});
import { act } from "react";
import { createRoot } from "react-dom/client";
import { RoomController } from "./state";
import type { RoomTransport } from "./transport";
import type { RoomSnapshot } from "./types";
it("an offline host leaves only room delivery and Remove in the actual menu", async () => {
    const controller = new RoomController({ fetchJSON: async () => ({ hosts: [] }), cancelLater: () => { } } as unknown as RoomTransport);
    const element = document.createElement("div"), root = createRoot(element);
    document.body.append(element);
    cleanup = () => { act(() => root.unmount()); controller.stop(); element.remove(); };
    const snapshot = { members: [], caller: { role: "operator", member_id: "mem_h" } } as unknown as RoomSnapshot;
    await act(async () => root.render(<MemberMenu member={{ ...member, display_name: "Ada", membership: "active", profile: "worker" }} room={{ ...controller.current(), snapshot }} controller={controller} onMessage={() => { }} onRemove={() => { }} order={{ up: () => { }, down: () => { } }}/>));
    await act(async () => element.querySelector("button")!.click());
    await vi.waitFor(() => expect([...document.querySelectorAll('[role="menuitem"]')].map(item => item.textContent)).toEqual(["Make a coordinator", "Pause room delivery", "Remove from room"]));
});

it("seam menu waits for the first host read before applying offline restrictions",async()=>{
 let resolve!: (value: unknown)=>void;const pending=new Promise(accept=>{resolve=accept;});
 const controller=new RoomController({fetchJSON:()=>pending,cancelLater:()=>{}} as unknown as RoomTransport);
 const element=document.createElement("div"),root=createRoot(element);document.body.append(element);
 cleanup=()=>{act(()=>root.unmount());controller.stop();element.remove();};
 const snapshot={members:[],caller:{role:"operator",member_id:"mem_h"}} as unknown as RoomSnapshot;
 await act(async()=>root.render(<MemberMenu member={{...member,display_name:"Ada",membership:"active",profile:"worker"}} room={{...controller.current(),snapshot}} controller={controller} onMessage={()=>{}} onRemove={()=>{}}/>));
 await act(async()=>element.querySelector("button")!.click());
 expect([...document.querySelectorAll('[role="menuitem"]')].map(item=>item.textContent)).toContain("Message Ada");
 await act(async()=>resolve({hosts:[]}));
 await vi.waitFor(()=>expect([...document.querySelectorAll('[role="menuitem"]')].map(item=>item.textContent)).toEqual(["Make a coordinator","Pause room delivery","Remove from room"]));
});

it("AUTORESUME L-15 a limited worker's Start is shown as Try now and still sends start", () => {
  const choose = vi.fn(), hosts = [{ host_id: "svc_a" } as WorkerHost];
  const limited = {...member, worker: {...member.worker!, state: "limited", sub_state: null, resumes_at: "2026-10-29T16:00:00Z"}} as typeof member;
  const actions = managedActions(limited, hosts, choose);
  expect(actions.map(action => action.label)).toEqual(["Try now", "Stop"]);
  actions[0].run();
  expect(choose).toHaveBeenCalledWith("start", "Try now");
});
it.each(['operator','member'].flatMap(role=>[false,true].map(touch=>({role,touch}))))("CP-6 groups for $role touch=$touch; unavailable moves remain selectable",async ({role,touch})=>{
 vi.stubGlobal('matchMedia',vi.fn((query:string)=>({matches:query==='(hover: none)'&&touch,addEventListener:()=>{},removeEventListener:()=>{}})));
 const hosts=[{host_id:'svc_a',report:{adapters:[{adapter:'claude-stream-json',capabilities:{stop_task:true,compact:true}}]}}] as unknown as WorkerHost[];
 const controller=new RoomController({fetchJSON:async()=>({hosts}),cancelLater:()=>{}} as unknown as RoomTransport);
 await controller.workers.refreshHosts();
 const snapshot={members:[],caller:{role,member_id:'human'}} as unknown as RoomSnapshot;
 const element=document.createElement('div'),root=createRoot(element);document.body.append(element);
 cleanup=()=>{act(()=>root.unmount());controller.stop();element.remove();};
 await act(async()=>root.render(<MemberMenu member={{...member,display_name:'Ada',membership:'active'}} room={{...controller.current(),snapshot}} controller={controller} channelName="work" order={{up:()=>{},down:()=>{},upUnavailable:'Already first'}} onMessage={()=>{}} onRemove={()=>{}}/>));
 await act(async()=>element.querySelector('button')!.click());
 const items=[...document.querySelectorAll('[role="menuitem"]')];
 expect(items.map(x=>x.textContent)).toEqual(role==='operator'?['Open conversation','Message Ada in # work','Stop current task','Stop','Edit details','Make a coordinator','Pause room delivery',...(touch?['Move up','Move down']:[]),'Remove from room']:['Message Ada in # work',...(touch?['Move up','Move down']:[])]);
 expect(document.querySelectorAll('[role="separator"]')).toHaveLength(role==='operator'?3:touch?1:0);
 expect(items.find(x=>x.textContent==='Move up')?.getAttribute('aria-disabled')).toBe(touch?'true':undefined);
});
it.each([true,false])('WU-10 own roster row has moves only (moves=%s)',async moves=>{
 vi.stubGlobal('matchMedia',vi.fn(()=>({matches:true,addEventListener:()=>{},removeEventListener:()=>{}})));
 const controller=new RoomController({fetchJSON:async()=>({hosts:[]}),cancelLater:()=>{}} as unknown as RoomTransport);
 const snapshot={members:[],caller:{role:'operator',member_id:'mem_a'}} as unknown as RoomSnapshot;
 const element=document.createElement('div'),root=createRoot(element);document.body.append(element);
 cleanup=()=>{act(()=>root.unmount());controller.stop();element.remove();};
 await act(async()=>root.render(<MemberMenu member={{...member,control_mode:'byoc',display_name:'Ada',membership:'active'}} room={{...controller.current(),snapshot}} controller={controller} order={moves?{up:()=>{},down:()=>{}}:undefined} onMessage={()=>{}} onRemove={()=>{}}/>));
 if(moves){await act(async()=>element.querySelector('button')!.click());expect([...document.querySelectorAll('[role="menuitem"]')].map(x=>x.textContent)).toEqual(['Move up','Move down']);}
 else expect(element.querySelector('button')).toBeNull();
});
it.each([true,false])('CP-5 own hover row has no menu even with moves=%s',async moves=>{
 const controller=new RoomController({fetchJSON:async()=>({hosts:[]}),cancelLater:()=>{}} as unknown as RoomTransport);
 const snapshot={members:[],caller:{role:'operator',member_id:'mem_a'}} as unknown as RoomSnapshot;
 const element=document.createElement('div'),root=createRoot(element);document.body.append(element);
 cleanup=()=>{act(()=>root.unmount());controller.stop();element.remove();};
 await act(async()=>root.render(<MemberMenu member={{...member,control_mode:'byoc',display_name:'Ada',membership:'active'}} room={{...controller.current(),snapshot}} controller={controller} order={moves?{up:()=>{},down:()=>{}}:undefined} onMessage={()=>{}} onRemove={()=>{}}/>));
 expect(element.querySelector('button')).toBeNull();
});
it('WU-10 the profile line keeps its single Edit profile button',async()=>{
 const controller=new RoomController({fetchJSON:async()=>({hosts:[]}),cancelLater:()=>{}} as unknown as RoomTransport);
 const snapshot={members:[],caller:{role:'operator',member_id:'mem_a'}} as unknown as RoomSnapshot;
 const element=document.createElement('div'),root=createRoot(element);document.body.append(element);
 cleanup=()=>{act(()=>root.unmount());controller.stop();element.remove();};
 await act(async()=>root.render(<MemberMenu profileMenu member={{...member,kind:'human',control_mode:null,worker:null,display_name:'Ada',membership:'active'}} room={{...controller.current(),snapshot}} controller={controller} onMessage={()=>{}} onRemove={()=>{}}/>));
 expect(element.querySelector('button')?.getAttribute('aria-label')).toBe('Edit profile');
});
