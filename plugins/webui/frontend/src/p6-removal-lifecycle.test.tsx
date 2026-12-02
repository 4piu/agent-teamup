// @vitest-environment jsdom
import {act} from "react";
import {createRoot} from "react-dom/client";
import {afterEach, expect, it, vi} from "vitest";
import {useMemberRemoval} from "./admin-ui";
import {RoomController} from "./state";
import type {RoomTransport} from "./transport";
import type {Member, WorkerCommand} from "./types";
let cleanup=()=>{};
afterEach(()=>cleanup());
it("the page keeps its Remove dialog after the roster row disappears, until the same command finishes",async()=>{
 HTMLDialogElement.prototype.showModal=function(){this.open=true;};
 HTMLDialogElement.prototype.close=function(){this.open=false;};
 const command:WorkerCommand={command_id:"wcmd_remove",member_id:"mem_a",kind:"remove",args:{conversation:"keep"},sender:{kind:"operator",member_id:null},state:"pending",result_text:null,created_at:"2026-10-29T14:00:00Z",finished_at:null};
 const member={id:"mem_a",display_name:"Ada",kind:"agent",control_mode:"managed",worker:null,membership:"active"} as Member;
 const fetchJSON=vi.fn(async()=>command),controller=new RoomController({fetchJSON,cancelLater:()=>{}} as unknown as RoomTransport);
 const element=document.createElement("div"),root=createRoot(element);document.body.append(element);cleanup=()=>{act(()=>root.unmount());controller.stop();element.remove();};
 function Page({rowVisible}:{rowVisible:boolean}){const removal=useMemberRemoval(controller);return <>{rowVisible&&<button onClick={event=>removal.open(member,event.currentTarget)}>Remove Ada</button>}{removal.dialog}</>;}
 await act(async()=>root.render(<Page rowVisible/>));await act(async()=>element.querySelector("button")!.click());
 await act(async()=>document.querySelector("form")!.dispatchEvent(new Event("submit",{bubbles:true,cancelable:true})));
 await act(async()=>root.render(<Page rowVisible={false}/>));
 expect(element.querySelector("button")).toBeNull();expect(document.querySelector("[role='dialog']")?.textContent).toContain("Removing Ada… Waiting for the agent manager");
 fetchJSON.mockResolvedValue({...command,state:"done"});await act(async()=>controller.workers.refreshExact("mem_a","wcmd_remove"));
 expect(document.querySelector("[role='dialog']")).toBeNull();expect(fetchJSON.mock.calls.filter(call=>(call as unknown[])[1]!==undefined)).toHaveLength(1);
});
