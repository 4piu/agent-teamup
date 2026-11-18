// @vitest-environment jsdom
import {StrictMode, act} from "react";
import {createRoot} from "react-dom/client";
import {afterEach, beforeAll, expect, it, vi} from "vitest";
import {WorkerConversationPanel, conversationStatus} from "./worker-conversation-panel";
import {MemberMenu} from "./member-menu";
import {MemberCardHeader} from "./member-runtime";
import {RoomController} from "./state";
import type {RoomTransport} from "./transport";
import type {ConversationPage, Member, RoomSnapshot, WorkerHost} from "./types";
const member = {id:"mem_a",display_name:"Ada",kind:"agent",control_mode:"managed",membership:"active",presence:"online",runtime:null,worker:{host_id:"svc_a",adapter:"claude-stream-json",state:"running",sub_state:"busy",activity:{text:"Running go test ./...",since:"2026-11-18T00:00:00Z"},reported_at:"2026-11-18T00:00:00Z"}} as unknown as Member;
const host = {host_id:"svc_a"} as WorkerHost;
const newest: ConversationPage = {conversation:"c",older:null,newer:"c:100",replaced:false,items:[
  {id:"p",kind:"prompt",text:"**plain**\n<script>bad()</script>",at:null},
  {id:"r",kind:"reply",text:"**reply**\n<script>bad()</script>\n[jump](javascript:bad())",at:null},
  {id:"t",kind:"tool",at:null,tool:{name:"shell",summary:"go test ./...",status:"running",input:"go test",output:"OK",input_bytes:3000,output_bytes:2}},
]};
beforeAll(() => {
  Object.defineProperty(globalThis, "IS_REACT_ACT_ENVIRONMENT", {value:true, configurable:true});
  HTMLDialogElement.prototype.showModal = function() {this.open=true;};
  HTMLDialogElement.prototype.close = function() {this.open=false;};
});
let cleanup=()=>{};
afterEach(()=>{cleanup();cleanup=()=>{};vi.useRealTimers();});
function controllerWith(hosts: WorkerHost[] = [host], result = newest) {
  const fetchJSON=vi.fn(async(path:string) => path==="/api/v1/hosts" ? {hosts} : result);
  const controller=new RoomController({fetchJSON,cancelLater:()=>{}} as unknown as RoomTransport);
  return {controller,fetchJSON};
}
async function mount(node: React.ReactNode, controller: RoomController) {
  const element=document.createElement("div"),root=createRoot(element);document.body.append(element);
  cleanup=()=>{act(()=>root.unmount());controller.stop();element.remove();};
  await act(async()=>root.render(node));
  return {element,render:async(next:React.ReactNode)=>act(async()=>root.render(next))};
}
it("WV-18 renders prompt text, safe Markdown, and a tool disclosure with explicit cuts",async()=>{
  const {controller}=controllerWith();await controller.workers.refreshHosts();
  await mount(<StrictMode><WorkerConversationPanel member={member} controller={controller} returnTo={{current:null}} onClose={()=>{}}/></StrictMode>,controller);
  expect(document.querySelector("h2")?.textContent).toBe("Ada · Conversation");
  expect(document.querySelector('[data-kind="prompt"]')?.textContent).toContain("**plain**\n<script>bad()</script>");
  expect(document.querySelector('[data-kind="reply"] strong:not(.worker-conversation-label)')?.textContent).toBe("reply");
  expect(document.querySelector("script")).toBeNull(); expect(document.querySelector('a[href^="javascript:"]')).toBeNull();
  expect(document.querySelector('[aria-label="Running"]')).not.toBeNull();
  const details=[...document.querySelectorAll("button")].find(button=>button.textContent==="Details")!;
  expect(details.getAttribute("aria-expanded")).toBe("false");expect(document.querySelector(".worker-conversation-details")).toBeNull();
  await act(async()=>details.click());expect(details.getAttribute("aria-expanded")).toBe("true");
  expect(document.querySelector(".worker-conversation-details")?.textContent).toContain("Shown 7 B of 2.9 KB.");
  expect([...document.querySelectorAll("pre")].map(pre=>pre.textContent)).toEqual(["go test","OK"]);
});
it.each([
 ["operator","managed",true,true], ["operator","managed",false,false], ["operator","byoc",true,false], ["member","managed",true,false],
] as const)("WV-17 menu role=%s mode=%s online=%s offers Conversation=%s",async(role,mode,online,expected)=>{
  const {controller}=controllerWith(online?[host]:[]);await controller.workers.refreshHosts();
  const snapshot={caller:{role,member_id:"mem_h"},members:[]} as unknown as RoomSnapshot;
  const {element}=await mount(<MemberMenu member={{...member,control_mode:mode}} room={{...controller.current(),snapshot}} controller={controller} onMessage={()=>{}} onRemove={()=>{}}/>,controller);
  await act(async()=>element.querySelector<HTMLButtonElement>('[aria-label="Actions for Ada"]')?.click());
  expect([...document.querySelectorAll('[role="menuitem"]')].some(item=>item.textContent==="Conversation")).toBe(expected);
});
it("WV-16 card activity is a single task line with the whole text as its tooltip",async()=>{
  const {controller}=controllerWith();const {element,render}=await mount(<MemberCardHeader member={member}/>,controller);
  expect(element.querySelector(".worker-activity")?.getAttribute("title")).toBe("Running go test ./...");
  await render(<MemberCardHeader member={{...member,worker:{...member.worker!,sub_state:"idle"}}}/>);
  expect(element.querySelector(".worker-activity")).toBeNull();
});
it("WV-21 status follows busy, idle, stopped and offline",()=>{
  expect(conversationStatus(member,false)).toBe("Ada is working · Running go test ./...");
  expect(conversationStatus({...member,worker:{...member.worker!,sub_state:"idle"}},false)).toBe("Ada is idle");
  expect(conversationStatus({...member,worker:{...member.worker!,state:"stopped"}},false)).toBe("Ada isn't running. This is its saved conversation.");
  expect(conversationStatus(member,true)).toBe("Ada's machine isn't connected.");
});
