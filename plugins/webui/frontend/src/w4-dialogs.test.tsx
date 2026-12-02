// @vitest-environment jsdom
import {act} from "react";
import {createRoot} from "react-dom/client";
import {afterEach, expect, it, vi} from "vitest";
import {WorkerRemovalArea} from "./worker-ui";
import {RemoveMemberForm} from "./admin-ui";
import {RoomController} from "./state";
import type {RoomTransport} from "./transport";
import type {Member, OpenCommand, WorkerCommand} from "./types";
const at="2026-10-29T21:00:00Z";
const open=(id:string,state:WorkerCommand["state"],result:string|null):OpenCommand=>({command:{command_id:id,member_id:"mem_gone",kind:"remove",state,args:{},sender:{kind:"operator",member_id:null},result_text:result,created_at:at,finished_at:null},member_name:"Ada"});
const member:Member={id:"mem_a",kind:"agent",display_name:"Ada",avatar_seed:null,membership:"dismissed",authority_epoch:1,presence:"offline",activity:null,runtime:null,mail_paused:false,worker:null,control_mode:"managed",revision:1,created_at:at,updated_at:at,last_online_at:null,dismissed_at:at};
let cleanup=()=>{};
afterEach(()=>{cleanup();cleanup=()=>{};vi.useRealTimers();});
async function mount(controller:RoomController,node:React.ReactNode){
 const element=document.createElement("div"),root=createRoot(element);document.body.append(element);
 cleanup=()=>{act(()=>root.unmount());controller.stop();element.remove();};
 await act(async()=>root.render(node));
 return element;
}
it.each([
 ["pending",null,"Removing Ada… Waiting for the agent manager · "],
 ["failed","Cannot stop it.","Removing Ada: Cannot stop it."],
 ["refused","The worker host refused this.","Removing Ada: The worker host refused this."],
 ["unknown","The worker host stopped answering.","The worker host stopped answering."],
] as const)("W4-4 roster shows a %s removal as its command text",async(state,result,text)=>{
 const fetchJSON=vi.fn().mockResolvedValue({items:[open("wcmd_r",state,result)],has_more:false});
 const controller=new RoomController({fetchJSON} as unknown as RoomTransport);
 await controller.workers.refreshOpen();
 const element=await mount(controller,<WorkerRemovalArea controller={controller} members={[]}/>);
 expect(element.querySelector(".worker-removals")!.textContent).toContain(text);
 if(state==="unknown")expect(element.querySelector("p.result-unknown")!.getAttribute("role")).toBe("alert");
 if(state==="failed"||state==="refused")expect(element.querySelector('[role="alert"]')!.textContent).toContain(text);
});
it.each(["managed","byoc"] as const)("W4-U1 the dismissed %s member's lone Close is outline",async(mode)=>{
 const controller=new RoomController({fetchJSON:vi.fn().mockResolvedValue(null)} as unknown as RoomTransport);
 const element=await mount(controller,<RemoveMemberForm member={{...member,control_mode:mode}} controller={controller} onDone={()=>{}}/>);
 const close=[...element.querySelectorAll("button")].find(button=>button.textContent==="Close")!;
 expect(close.getAttribute("data-variant")).toBe("outline");
});
