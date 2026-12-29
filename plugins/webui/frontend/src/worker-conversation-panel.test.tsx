// @vitest-environment jsdom
import {StrictMode, act} from "react";
import {createRoot} from "react-dom/client";
import {afterEach, beforeAll, expect, it, vi} from "vitest";
import {WorkerConversationPanel, conversationStatus, conversationBytes} from "./worker-conversation-panel";
import {MemberMenu} from "./member-menu";
import {MemberCardHeader} from "./member-runtime";
import {RoomController} from "./state";
import {TooltipLayer} from "./tooltip";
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
afterEach(()=>{cleanup();cleanup=()=>{};vi.useRealTimers();vi.restoreAllMocks();vi.unstubAllGlobals();});
function controllerWith(hosts: WorkerHost[] = [host], result = newest) {
  const fetchJSON=vi.fn(async(path:string):Promise<unknown> => path==="/api/v1/hosts" ? {hosts} : result);
  const controller=new RoomController({fetchJSON,cancelLater:()=>{}} as unknown as RoomTransport);
  const current=controller.current.bind(controller);
  let previous: ReturnType<RoomController["current"]>, cached: ReturnType<RoomController["current"]>;
  controller.current=()=>{const value=current();if(value!==previous){previous=value;cached={...value,snapshot:{caller:{role:"operator",member_id:"mem_h"},members:[member]} as RoomSnapshot};}return cached;};
  return {controller,fetchJSON};
}
async function mount(node: React.ReactNode, controller: RoomController) {
  const element=document.createElement("div"),root=createRoot(element);document.body.append(element);
  cleanup=()=>{act(()=>root.unmount());controller.stop();element.remove();};
  await act(async()=>root.render(node));
  return {element,render:async(next:React.ReactNode)=>act(async()=>root.render(next))};
}
it("renders prompt text, safe Markdown, and a tool disclosure with explicit cuts",async()=>{
  const {controller}=controllerWith();await controller.workers.refreshHosts();
  await mount(<StrictMode><WorkerConversationPanel member={member} controller={controller} returnTo={{current:null}} onClose={()=>{}}/></StrictMode>,controller);
  expect(document.querySelector("h2")?.textContent).toBe("Ada");
  expect(document.querySelector('[data-kind="prompt"]')?.textContent).toContain("**plain**\n<script>bad()</script>");
  expect(document.querySelector('[data-kind="reply"] strong:not(.worker-conversation-label)')?.textContent).toBe("reply");
  expect(document.querySelector("script")).toBeNull(); expect(document.querySelector('a[href^="javascript:"]')).toBeNull();
  expect(document.querySelector('[aria-label="Running"]')).not.toBeNull();
  expect(document.querySelector('[aria-label="Running"] svg[data-icon="circle-dashed"]')).not.toBeNull();
  const details=[...document.querySelectorAll("button")].find(button=>button.getAttribute("aria-label")==="Details")!;
  expect(details.getAttribute("aria-expanded")).toBe("false");expect(document.querySelector(".worker-conversation-details")?.hasAttribute("hidden")).toBe(true);
  await act(async()=>details.click());expect(details.getAttribute("aria-expanded")).toBe("true");
  expect(document.querySelector(".worker-conversation-details")?.textContent).toContain("Shown 7 bytes of 2.9 KB.");
  expect([...document.querySelectorAll("pre")].map(pre=>pre.textContent)).toEqual(["go test","OK"]);
});
it("names and groups tool details and omits Copy for empty output", async () => {
  const call = newest.items[2];
  const page = {...newest, items: [...newest.items, {
    ...call, id: "empty", tool: {...call.tool!, status: "done" as const, output: "", output_bytes: 0}
  }]};
  const {controller} = controllerWith([host], page);
  await controller.workers.refreshHosts();
  await mount(<WorkerConversationPanel member={member} controller={controller} returnTo={{current:null}} onClose={()=>{}}/>, controller);

  for (const id of ["t", "empty"]) {
    const row = document.querySelector(`li[data-conversation-item="${id}"]`)!;
    await act(async () => row.querySelector<HTMLButtonElement>('[aria-label="Details"]')!.click());
    const details = row.querySelector(".worker-conversation-details")!;
    expect(details.hasAttribute("hidden")).toBe(false);
    const rail = details.querySelector(".worker-conversation-details-rail")!;
    expect(rail).toBeInstanceOf(HTMLElement);
    for (const name of ["Input", "Output"]) {
      const box = rail.querySelector<HTMLPreElement>(`[role="group"][aria-label="${name}"]`)!;
      expect(box.tabIndex).toBe(0);
      expect(box.parentElement?.previousElementSibling?.textContent).toBe(name);
      const copy = box.parentElement!.querySelector("button");
      if (id === "empty" && name === "Output") {
        expect(box.textContent).toBe("No output");
        expect(copy).toBeNull();
      } else {
        expect(copy?.getAttribute("aria-label")).toBe(`Copy ${name.toLowerCase()}`);
      }
    }
  }
});

it("copies the displayed text and only the latest attempt publishes status", async () => {
  const input = "  go test\n\n  ./...\t";
  const call = newest.items[2];
  const page = {...newest, items: [{...call, tool: {...call.tool!, input}}]};
  const {controller} = controllerWith([host], page);
  await controller.workers.refreshHosts();
  const writeText = vi.fn<(text: string) => Promise<void>>().mockResolvedValue(undefined);
  vi.spyOn(window, "navigator", "get").mockReturnValue(Object.create(navigator, {
    clipboard: {value: {writeText}}
  }));
  vi.stubGlobal("IntersectionObserver", class { observe() {} disconnect() {} });
  await mount(<><TooltipLayer /><WorkerConversationPanel member={member} controller={controller} returnTo={{current:null}} onClose={()=>{}}/></>, controller);
  await act(async () => document.querySelector<HTMLButtonElement>('[aria-label="Details"]')!.click());
  vi.useFakeTimers();
  const copy = document.querySelector<HTMLButtonElement>('[aria-label="Copy input"]')!;
  const status = copy.parentElement!.querySelector('[role="status"]')!;
  await act(async () => copy.click());
  expect(writeText).toHaveBeenLastCalledWith(input);
  expect(status.textContent).toBe("Copied.");
  expect(copy.querySelector('svg[data-icon="check"]')).not.toBeNull();

  expect(copy.dataset.tooltip).toBe("Copied.");
  await act(async () => { await vi.advanceTimersByTimeAsync(1999); });
  expect(status.textContent).toBe("Copied.");
  await act(async () => { await vi.advanceTimersByTimeAsync(1); });
  expect(status.textContent).toBe("");
  expect(copy.querySelector('svg[data-icon="copy"]')).not.toBeNull();
  expect(copy.dataset.tooltip).toBe("Copy");

  await act(async () => copy.click());
  await act(async () => { await vi.advanceTimersByTimeAsync(1000); });
  await act(async () => copy.click());
  await act(async () => { await vi.advanceTimersByTimeAsync(1999); });
  expect(status.textContent).toBe("Copied.");
  await act(async () => { await vi.advanceTimersByTimeAsync(1); });
  expect(status.textContent).toBe("");

  let resolveEarlier!: () => void;
  writeText.mockImplementationOnce(() => new Promise<void>(resolve => {resolveEarlier = resolve;}));
  await act(async () => copy.click());
  expect(status.textContent).toBe("");
  writeText.mockRejectedValueOnce(new Error("Clipboard denied"));
  await act(async () => copy.click());
  expect(status.textContent).toBe("Copy failed.");
  expect(status.classList.contains("visually-hidden")).toBe(true);
  const tooltip = () => document.querySelector(".tooltip-layer")?.textContent;
  expect(tooltip()).toBe("Copy failed.");

  await act(async () => resolveEarlier());
  expect(status.textContent).toBe("Copy failed.");
  expect(copy.querySelector('svg[data-icon="copy"]')).not.toBeNull();
  await act(async () => { await vi.advanceTimersByTimeAsync(4999); });
  expect(status.textContent).toBe("Copy failed.");
  expect(tooltip()).toBe("Copy failed.");
  await act(async () => { await vi.advanceTimersByTimeAsync(1); });
  expect(status.textContent).toBe("");
  expect(tooltip()).not.toBe("Copy failed.");
  expect(writeText.mock.calls).toEqual(Array.from({length: 5}, () => [input]));
});

it.each([
 ["operator","managed",true,true], ["operator","managed",false,false], ["operator","byoc",true,false], ["member","managed",true,false],
] as const)("menu role=%s mode=%s online=%s offers Conversation=%s",async(role,mode,online,expected)=>{
  const {controller}=controllerWith(online?[host]:[]);await controller.workers.refreshHosts();
  const snapshot={caller:{role,member_id:"mem_h"},members:[]} as unknown as RoomSnapshot;
  const {element}=await mount(<MemberMenu member={{...member,control_mode:mode}} room={{...controller.current(),snapshot}} controller={controller} onMessage={()=>{}} onRemove={()=>{}} order={{up:()=>{},down:()=>{}}}/>,controller);
  await act(async()=>element.querySelector<HTMLButtonElement>('[aria-label="Actions for Ada"]')?.click());
  expect([...document.querySelectorAll('[role="menuitem"]')].some(item=>item.textContent==="Open conversation")).toBe(expected);
});
it("card activity is a single task line with the whole text as its tooltip",async()=>{
  const {controller}=controllerWith();const {element,render}=await mount(<MemberCardHeader member={member}/>,controller);
  expect(element.querySelector(".worker-activity")?.getAttribute("title")).toBe("Running go test ./...");
  await render(<MemberCardHeader member={{...member,worker:{...member.worker!,sub_state:"idle"}}}/>);
  expect(element.querySelector(".worker-activity")).toBeNull();
});
it("status follows busy, idle, stopped and offline",()=>{
  expect(conversationStatus(member,false)).toBe("Ada is working · Running go test ./...");
  expect(conversationStatus({...member,worker:{...member.worker!,sub_state:"idle"}},false)).toBe("Ada is idle");
  expect(conversationStatus({...member,worker:{...member.worker!,state:"stopped"}},false)).toBe("Ada isn't running. This is its saved conversation.");
  expect(conversationStatus(member,true)).toBe("Ada's machine isn't connected.");
});
it("unresolved tools stop spinning after a following prompt or the worker leaving busy",async()=>{
  const call=newest.items[2];const result={...newest,items:[{...call,id:"old"},newest.items[0],call]};
  const {controller}=controllerWith([host],result);await controller.workers.refreshHosts();
  const {render}=await mount(<WorkerConversationPanel member={member} controller={controller} returnTo={{current:null}} onClose={()=>{}}/>,controller);
  expect(document.querySelector('[data-conversation-item="old"]')?.textContent).toContain("No result shown");expect(document.querySelectorAll('[aria-label="Running"]')).toHaveLength(1);
  await render(<WorkerConversationPanel member={{...member,worker:{...member.worker!,sub_state:"idle"}}} controller={controller} returnTo={{current:null}} onClose={()=>{}}/>);
  expect(document.querySelectorAll('[aria-label="Running"]')).toHaveLength(0);expect([...document.querySelectorAll('[data-kind="tool"]')].every(item=>item.textContent?.includes("No result shown"))).toBe(true);
});
it("a done Clear observed by the command owner reloads the open idle panel",async()=>{
  const {controller,fetchJSON}=controllerWith();await controller.workers.refreshHosts();
  await mount(<WorkerConversationPanel member={{...member,worker:{...member.worker!,sub_state:"idle"}}} controller={controller} returnTo={{current:null}} onClose={()=>{}}/>,controller);
  fetchJSON.mockImplementation(async(path:string)=>path.endsWith("/commands")?{command_id:"clear_1",member_id:member.id,kind:"clear",state:"done",args:{},sender:{kind:"operator",member_id:null},created_at:"2026-11-18T00:00:00Z",finished_at:"2026-11-18T00:01:00Z",result_text:null} : {...newest,conversation:"new",items:[{id:"new",kind:"reply",text:"New conversation reply",at:null}]});
  await act(async()=>{await controller.workers.submit(member.id,"clear",{},"clear-key");});
  expect(document.querySelector(".worker-conversation-scroller")?.textContent).toContain("Ada started a new conversation.");expect(document.querySelector('[data-conversation-item="new"]')).not.toBeNull();
});
it("closing after removal returns focus to the roster heading",async()=>{
  const {controller}=controllerWith();await controller.workers.refreshHosts();
  const heading=document.createElement("h2");heading.id="roster-heading";document.body.append(heading);const onClose=vi.fn();
  await mount(<WorkerConversationPanel member={member} controller={controller} returnTo={{current:null}} onClose={onClose}/>,controller);
  const current=controller.current.bind(controller);controller.current=()=>({...current(),live:{members:[],runtime:{state:"running"},captured_at:"2026-11-18T00:00:00Z"}} as ReturnType<RoomController["current"]>);
  // Model the row disappearing in the same commit as the live removal.
  cleanup();cleanup=()=>{};await Promise.resolve();expect(document.activeElement).toBe(heading);heading.remove();
});
it("cut sizes use bytes below 1 KB and one decimal above",()=>{
  expect(conversationBytes(7)).toBe("7 bytes");expect(conversationBytes(1024)).toBe("1.0 KB");expect(conversationBytes(1024*1024)).toBe("1.0 MB");
});
it("an unfilled panel reads ten older pages then offers Load earlier",async()=>{
  vi.spyOn(HTMLElement.prototype,"clientHeight","get").mockReturnValue(100);
  vi.spyOn(HTMLElement.prototype,"scrollHeight","get").mockReturnValue(0);
  let position=100;const {controller,fetchJSON}=controllerWith();
  fetchJSON.mockImplementation(async(path:string)=>path==="/api/v1/hosts"?{hosts:[host]}:{conversation:"c",items:[],older:`c:${position--}`,newer:"c:100",replaced:false});await controller.workers.refreshHosts();
  await mount(<WorkerConversationPanel member={{...member,worker:{...member.worker!,sub_state:"idle"}}} controller={controller} returnTo={{current:null}} onClose={()=>{}}/>,controller);
  expect(fetchJSON.mock.calls.filter(([path])=>path.includes("/conversation")).length).toBe(11);
  const earlier=[...document.querySelectorAll("button")].find(button=>button.textContent==="Load earlier")!;expect(earlier).toBeDefined();
  await act(async()=>earlier.click());expect(fetchJSON.mock.calls.filter(([path])=>path.includes("/conversation")).length).toBe(21);
});
it("Actions makes no conversation reads, discards pages and starts a fresh window on return",async()=>{
 const {controller,fetchJSON}=controllerWith();
 let fail=true;
 fetchJSON.mockImplementation(async path=>path==="/api/v1/hosts"?{hosts:[host]}:path.includes("/commands")?(fail?Promise.reject(new Error("failed")):{items:[],has_more:false}):newest);
 await controller.workers.refreshHosts();
 await mount(<WorkerConversationPanel member={member} controller={controller} returnTo={{current:null}} initialTab="commands" onClose={()=>{}}/>,controller);
 expect(fetchJSON.mock.calls.filter(([path])=>path.includes('/conversation'))).toHaveLength(0);
 expect(document.querySelector('[role="alert"]')?.textContent).toContain("Couldn't load the actions.");
 fail=false;
 await act(async()=>[...document.querySelectorAll('button')].find(b=>b.textContent==='Try again')!.click());
 expect(document.body.textContent).toContain('No actions yet.');
 const select=async(name:string)=>act(async()=>[...document.querySelectorAll<HTMLButtonElement>('[role="tab"]')].find(b=>b.textContent===name)!.click());
 await select('Conversation');
 expect(fetchJSON.mock.calls.filter(([path])=>path.includes('/conversation'))).toHaveLength(1);
 await select('Actions');await select('Conversation');
 expect(fetchJSON.mock.calls.filter(([path])=>path.includes('/conversation'))).toHaveLength(2);
 expect(fetchJSON.mock.calls.filter(([path])=>path.includes('/commands'))).toHaveLength(3);
});
it("groups tool runs, retains toggles through updates and resets after Clear",async()=>{
 const tool=(id:string,status:'done'|'failed'|'running')=>({...newest.items[2],id,tool:{...newest.items[2].tool!,status,summary:id}});
 const page={...newest,items:[newest.items[0],tool('a','done'),tool('b','failed'),newest.items[1],tool('c','done')]};
 const {controller,fetchJSON}=controllerWith([host],page);await controller.workers.refreshHosts();
 const {render}=await mount(<WorkerConversationPanel member={member} controller={controller} returnTo={{current:null}} onClose={()=>{}}/>,controller);
 expect(document.querySelectorAll('.worker-conversation-turn')).toHaveLength(1);
 expect(document.querySelectorAll('.worker-conversation-part>.worker-conversation-label')).toHaveLength(0);
 const group=()=>document.querySelector<HTMLButtonElement>('.worker-conversation-group-button')!;
 expect(group().textContent).toBe('Used 2 tools (1 failed)');expect(group().getAttribute('aria-expanded')).toBe('false');
 await act(async()=>group().click());
 const details=()=>document.querySelector<HTMLButtonElement>('[data-kind="tool"][data-conversation-item="a"] [aria-label="Details"]')!;
 await act(async()=>details().click());expect(details().getAttribute('aria-expanded')).toBe('true');
 await render(<WorkerConversationPanel member={{...member,display_name:'Ada renamed'}} controller={controller} returnTo={{current:null}} onClose={()=>{}}/>);
 expect(group().getAttribute('aria-expanded')).toBe('true');expect(details().getAttribute('aria-expanded')).toBe('true');
 fetchJSON.mockImplementation(async path=>path.endsWith('/commands')?{command_id:'clear',member_id:member.id,kind:'clear',state:'done',args:{},sender:{kind:'operator',member_id:null},created_at:'2026-11-18T00:00:00Z',finished_at:'2026-11-18T00:01:00Z',result_text:null}:page);
 await act(async()=>{await controller.workers.submit(member.id,'clear',{},'reset-key');});
 expect(group().getAttribute('aria-expanded')).toBe('false');expect(details().getAttribute('aria-expanded')).toBe('false');
});
it("a group follows running defaults until the reader toggles it",async()=>{
 const page={...newest,items:[newest.items[0],newest.items[2],{...newest.items[2],id:'second'}]};
 const {controller}=controllerWith([host],page);await controller.workers.refreshHosts();
 const {render}=await mount(<WorkerConversationPanel member={member} controller={controller} returnTo={{current:null}} onClose={()=>{}}/>,controller);
 const group=()=>document.querySelector<HTMLButtonElement>('.worker-conversation-group-button')!;
 expect(group().getAttribute('aria-expanded')).toBe('true');
 await render(<WorkerConversationPanel member={{...member,worker:{...member.worker!,sub_state:'idle'}}} controller={controller} returnTo={{current:null}} onClose={()=>{}}/>);
 expect(group().getAttribute('aria-expanded')).toBe('false');
 await act(async()=>group().click());
 await render(<WorkerConversationPanel member={member} controller={controller} returnTo={{current:null}} onClose={()=>{}}/>);
 await render(<WorkerConversationPanel member={{...member,worker:{...member.worker!,sub_state:'idle'}}} controller={controller} returnTo={{current:null}} onClose={()=>{}}/>);
 expect(group().getAttribute('aria-expanded')).toBe('true');
});

it("header owns tabs, rounds own their times and status has a decorative state dot",async()=>{
 const page={...newest,items:[{id:'opening',kind:'reply' as const,text:'Opening',at:null},{...newest.items[0],at:'2026-11-18T10:00:00Z'},newest.items[1]]};
 const {controller}=controllerWith([host],page);await controller.workers.refreshHosts();
 const {render}=await mount(<WorkerConversationPanel member={member} controller={controller} returnTo={{current:null}} onClose={()=>{}}/>,controller);
 const panel=document.querySelector('.worker-conversation-panel')!;
 expect.soft(panel.querySelector('.ui-dialog-header [role="tablist"]')).not.toBeNull();
 const turns=panel.querySelectorAll('.worker-conversation-turn');
 expect.soft(turns[0].querySelector('.worker-conversation-divider')).toBeNull();
 expect.soft(turns[1].querySelector('.worker-conversation-divider time')?.getAttribute('datetime')).toBe('2026-11-18T10:00:00.000Z');
 expect.soft(panel.querySelector('.worker-conversation-request')?.textContent).not.toContain('Asked');
 expect.soft(panel.querySelector('.worker-conversation-scroller')?.textContent).not.toContain('Ada');
 expect.soft(panel.querySelector('.worker-conversation-status-dot')?.getAttribute('aria-hidden')).toBe('true');
 expect.soft(panel.querySelector('.worker-conversation-status-dot')?.getAttribute('data-state')).toBe('busy');
 await render(<WorkerConversationPanel member={{...member,worker:{...member.worker!,sub_state:'idle'}}} controller={controller} returnTo={{current:null}} onClose={()=>{}}/>);
 expect.soft(panel.querySelector('.worker-conversation-status-dot')?.getAttribute('data-state')).toBe('idle');
 await render(<WorkerConversationPanel member={{...member,worker:{...member.worker!,state:'stopped'}}} controller={controller} returnTo={{current:null}} onClose={()=>{}}/>);
 expect(panel.querySelector('.worker-conversation-status-dot')?.getAttribute('data-state')).toBe('warning');
});

it("WV-L1 the floating jump button keeps an opaque fill in both themes, at rest and on hover",async()=>{
 const {Button}=await import("./ui");const {jumpButtonClass}=await import("./worker-conversation-panel");
 const host=document.createElement("div");document.body.append(host);const root=createRoot(host);
 await act(async()=>root.render(<Button variant="outline" className={jumpButtonClass}>Jump to latest</Button>));
 const tokens=host.querySelector("button")!.className.split(/\s+/);root.unmount();host.remove();
 expect(tokens).toEqual(expect.arrayContaining(["bg-popover","dark:bg-popover","dark:hover:bg-accent"]));
 for(const see of ["bg-background","dark:bg-input/30","dark:hover:bg-input/50"])expect(tokens,see).not.toContain(see);
});
