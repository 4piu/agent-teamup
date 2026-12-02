// @vitest-environment jsdom
import {act} from "react";
import {createRoot} from "react-dom/client";
import {afterEach, expect, it, vi} from "vitest";
import {WorkerCommands} from "./worker-commands";
import {PendingWorkerStatus, WorkerRemovalArea, commandAge} from "./worker-ui";
import {BoundMemberCard} from "./member-runtime";
import {MemberRow} from "./member-row";
import {RoomController} from "./state";
import type {RoomTransport} from "./transport";
import type {Member, OpenCommand, WorkerCommand} from "./types";
import type {Reorder} from "./sidebar-order-ui";
const at="2026-10-29T21:00:00Z";
const command=(id:string, kind:WorkerCommand["kind"]="change_model",state:WorkerCommand["state"]="pending"):WorkerCommand=>({command_id:id,member_id:"mem_a",kind,state,args:{},sender:{kind:"operator",member_id:null},result_text:state==="failed"?"Cannot delete.":null,created_at:at,finished_at:null});
const entry=(id:string,kind:WorkerCommand["kind"]="change_model",state:WorkerCommand["state"]="pending"):OpenCommand=>({command:command(id,kind,state),member_name:"Returned member name"});
const member:Member={id:"mem_a",kind:"agent",display_name:"Current name",avatar_seed:null,membership:"active",authority_epoch:1,presence:"offline",activity:null,runtime:null,mail_paused:false,worker:null,control_mode:"managed",revision:1,created_at:at,updated_at:at,last_online_at:null};
let cleanup=()=>{};
afterEach(()=>{cleanup();cleanup=()=>{};vi.useRealTimers();vi.restoreAllMocks();});
it("R-47 follows every page and replaces the open set without dialog memory",async()=>{
 const fetchJSON=vi.fn().mockResolvedValueOnce({items:[entry("wcmd_new")],has_more:true}).mockResolvedValueOnce({items:[entry("wcmd_old","remove","failed")],has_more:false}).mockResolvedValue({items:[],has_more:false});
 const owner=new WorkerCommands({fetchJSON} as unknown as RoomTransport);cleanup=()=>owner.stop();
 await owner.refreshOpen();
 expect(fetchJSON.mock.calls.map(([path])=>path)).toEqual(["/api/v1/workers/open-commands","/api/v1/workers/open-commands?before=wcmd_new"]);
 expect(owner.current().openCommands.map(item=>item.command.command_id)).toEqual(["wcmd_new","wcmd_old"]);
 expect(owner.current().commands).toEqual({});
 await owner.refreshOpen();expect(owner.current().openCommands).toEqual([]);
});
it("R-47 publishes a complete page walk atomically and ignores late teardown answers",async()=>{
 let finish!:(value:unknown)=>void;
 const fetchJSON=vi.fn().mockResolvedValueOnce({items:[entry("wcmd_new")],has_more:true}).mockImplementationOnce(()=>new Promise(done=>{finish=done;}));
 const owner=new WorkerCommands({fetchJSON} as unknown as RoomTransport);cleanup=()=>owner.stop();
 const reading=owner.refreshOpen();await vi.waitFor(()=>expect(fetchJSON).toHaveBeenCalledTimes(2));
 expect(owner.current().openCommands).toEqual([]);
 owner.stop();finish({items:[entry("wcmd_old")],has_more:false});await reading;expect(owner.current().openCommands).toEqual([]);
});
it("R-47 command hints refresh the global set even without an open dialog",async()=>{
 const fetchJSON=vi.fn(async(path:string)=>path.includes("open-commands")?{items:[entry("wcmd_new")],has_more:false}:{items:[],has_more:false});
 const owner=new WorkerCommands({fetchJSON} as unknown as RoomTransport);cleanup=()=>owner.stop();
 owner.commandEvent("mem_a","wcmd_new");await vi.waitFor(()=>expect(owner.current().openCommands).toHaveLength(1));
 expect(fetchJSON.mock.calls.some(([path])=>path==="/api/v1/workers/mem_a/commands/wcmd_new")).toBe(false);
});
it.each([[0,"0s"],[59,"59s"],[60,"1m"],[3599,"59m"],[3600,"1h"],[108000,"30h"]])("R-13 formats %ss as %s",(seconds,text)=>{
 expect(commandAge(at,Date.parse(at)+Number(seconds)*1000)).toBe(text);
});
it("R-47 pending card age ticks each second and its timer leaves with the line",async()=>{
 vi.useFakeTimers();vi.setSystemTime(Date.parse(at)+59000);
 const element=document.createElement("div"),root=createRoot(element);cleanup=()=>act(()=>root.unmount());
 await act(async()=>root.render(<PendingWorkerStatus item={entry("wcmd_create","create")}/>));
 expect(element.textContent).toBe("Creating Returned member name…Waiting for the agent manager · 59s");
 expect(element.querySelectorAll("p")).toHaveLength(2);
 await act(async()=>vi.advanceTimersByTimeAsync(1000));expect(element.textContent).toContain("Waiting for the agent manager · 1m");
 await act(async()=>root.render(<PendingWorkerStatus item={entry("wcmd_start","start")}/>));
 expect(element.textContent).toBe("Waiting for the agent manager · 1m");
 await act(async()=>root.render(null));expect(vi.getTimerCount()).toBe(0);
});
it("R-47 projects newest pending status onto row and profile, and removes finished removal lines on a reread",async()=>{
 const newer=entry("wcmd_new"),older=entry("wcmd_old","create"),removing={...entry("wcmd_remove","remove","failed"),command:{...command("wcmd_remove","remove","failed"),member_id:"mem_gone"},member_name:"Removed name"};
 const fetchJSON=vi.fn().mockResolvedValue({items:[newer,older,removing],has_more:false});
 const controller=new RoomController({fetchJSON} as unknown as RoomTransport),element=document.createElement("div"),root=createRoot(element);
 const reorder:Reorder={key:"",sorted:items=>items,rowProps:id=>({"data-order-id":id}),handleProps:()=>({draggable:true}),menuOrder:()=>({up:()=>{},down:()=>{}})};
 cleanup=()=>{act(()=>root.unmount());controller.stop();};
 await controller.workers.refreshOpen();
 await act(async()=>root.render(<><MemberRow member={member} controller={controller} room={controller.current()} preload={false} reorder={reorder} busy={false} onMessage={()=>{}} onRemove={()=>{}}/><BoundMemberCard member={member} controller={controller}/><WorkerRemovalArea controller={controller} members={[member]}/></>));
 expect(element.textContent?.match(/Changing model…/g)).toHaveLength(2);
 expect(element.textContent).not.toContain("Creating Returned member name");
 expect(element.textContent).toContain("Removing Removed name: Cannot delete.");
 fetchJSON.mockResolvedValue({items:[],has_more:false});await act(async()=>controller.workers.refreshOpen());
 expect(element.textContent).not.toContain("Changing model…");expect(element.textContent).not.toContain("Removing Removed name:");
});

it("M-7 the busy waiting line names the pair, with and without effort, and has no age",async()=>{
 const element=document.createElement("div"),root=createRoot(element);cleanup=()=>act(()=>root.unmount());
 const item=(args:Record<string,unknown>):OpenCommand=>({...entry("wcmd_m"),command:{...command("wcmd_m"),args}});
 await act(async()=>root.render(<PendingWorkerStatus item={item({model:"gpt-6.1-sol",effort:"high"})} busy/>));
 expect(element.textContent).toBe("Model changes to gpt-6.1-sol · high after this turn");
 await act(async()=>root.render(<PendingWorkerStatus item={item({model:"big",effort:null})} busy/>));
 expect(element.textContent).toBe("Model changes to big after this turn");
 await act(async()=>root.render(<PendingWorkerStatus item={item({model:"big",effort:null})}/>));
 expect(element.textContent).toMatch(/^Changing model…Waiting for the agent manager · /);
});
