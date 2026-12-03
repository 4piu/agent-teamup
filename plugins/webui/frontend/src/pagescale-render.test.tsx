// @vitest-environment jsdom
import {answerBatch} from "./batch-fake";
import {act} from "react";
import {createRoot, type Root} from "react-dom/client";
import {afterEach,beforeEach,expect,it,vi} from "vitest";
import {App} from "./app";
import {HTTPError,RoomController,type RoomTransport} from "./state";
import {BrowserPreferenceStore,BrowserStorageProvider} from "./browser-storage";
import type {Message,RoomSnapshot} from "./types";
import * as markdown from "./markdown";
import {MentionMarkdown} from "./mentions";

const rendered=vi.hoisted(()=>[] as string[]);
vi.mock("./message-row",async original=>{
  const actual=await original<typeof import("./message-row")>();
  return {...actual,MessageRow:(props:import("./message-row").MessageRowProps)=>{
    rendered.push(props.message.id);return <article>{props.message.content.text}{props.reply?.snippet}{props.reply?.state}</article>;
  }};
});
const renderedChannels = vi.hoisted(() => [] as string[]);
vi.mock("./channel-row", async original => {
  const actual = await original<typeof import("./channel-row")>();
  return {...actual, ChannelRow: (props: Parameters<typeof actual.ChannelRow>[0]) => {
    renderedChannels.push(props.id);
    return actual.ChannelRow(props);
  }};
});
let root:Root,host:HTMLDivElement;
let rowObservers: WeakMap<Element, () => void>;

class TestResizeObserver {
  constructor(private readonly deliver: ResizeObserverCallback) {}
  observe(target: Element) {
    if (!target.matches("li[data-message-id]")) return;
    rowObservers.set(target, () => {
      const size = [{blockSize: 180, inlineSize: 800}];
      const entry: ResizeObserverEntry = {target, borderBoxSize: size, contentBoxSize: size,
        devicePixelContentBoxSize: size, contentRect: new DOMRect(0, 0, 800, 180)};
      this.deliver([entry], this as unknown as ResizeObserver);
    });
  }
  unobserve(target: Element) { rowObservers.delete(target); }
  disconnect() {}
}
beforeEach(()=>{
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT",true);
  vi.stubGlobal("matchMedia",()=>({matches:false,addEventListener(){},removeEventListener(){}}));
  rowObservers = new WeakMap();
  vi.stubGlobal("ResizeObserver", TestResizeObserver);
  vi.stubGlobal("requestAnimationFrame",()=>0);vi.stubGlobal("cancelAnimationFrame",()=>undefined);
  host=document.createElement("div");document.body.append(host);root=createRoot(host);rendered.length=0;
});
afterEach(async()=>{await act(async()=>root.unmount());host.remove();vi.restoreAllMocks();vi.unstubAllGlobals();});
const message=(n:number):Message=>({id:`m${n}`,accepted_sequence:n,channel_id:"c",sender_member_id:"me",recipient_member_ids:["me"],content:{format:"text/plain",text:`text ${n}`},priority:"normal",created_at:"2026-11-04T00:00:00Z"});
const member={id:"me",kind:"human",display_name:"Me",membership:"active",presence:"online",activity:null,runtime:null,worker:null,control_mode:null,authority_epoch:1};

type RenderFiber = {
  tag: number;
  flags: number;
  stateNode: unknown;
  child: RenderFiber | null;
  sibling: RenderFiber | null;
  return: RenderFiber | null;
};

function rowOwner(root: Root, row: HTMLLIElement): RenderFiber {
  const current = (root as unknown as {_internalRoot: {current: RenderFiber}})._internalRoot.current;
  function findRow(fiber: RenderFiber | null): RenderFiber | null {
    if (!fiber || fiber.stateNode === row) return fiber;
    return findRow(fiber.child) ?? findRow(fiber.sibling);
  }
  // AT-399 measures the nearest function that owns the list item. Checking
  // only MessageRow rendering would miss work in the host row wrapper.
  let owner = findRow(current)?.return;
  while (owner && ![0, 11, 14, 15].includes(owner.tag)) owner = owner.return;
  if (!owner) throw new Error("No function owns the mounted conversation row");
  return owner;
}

it.each([true,false])("PAGESCALE updates only dependent rows and keeps mounted identity across prepend and remeasurement, original loaded=%s",async loaded=>{
  const source={onopen:null,onerror:null,onmessage:null,close(){},addEventListener:vi.fn()};
  const listeners=new Map<string,(event:MessageEvent<string>)=>void>();
  source.addEventListener.mockImplementation((type:string,callback:(event:MessageEvent<string>)=>void)=>{listeners.set(type,callback);});
  const first=message(loaded?1:0),reply={...message(2),reply_to_message_id:first.id},other=message(3);
  let originalRead:Message|HTTPError=first;
  let next=message(4);
  const snapshot={project:{project_id:"p"},through_sequence:3,members:[member],channels:[{id:"c",kind:"room",name:"global",global:true,status:"active"},{id:"other",kind:"room",name:"other",global:false,status:"active"}],cohorts:[],instructions:[],room_instructions:{room_id:"p",text:"",revision:0,author_role:null,author_member_id:null,updated_at:null},caller:{role:"operator",member_id:"me"},live:{members:[],runtime:{state:"ready"}}} as unknown as RoomSnapshot;
  const timers:Array<{callback:()=>void;delay:number}>=[];
  const transport={events:()=>source,later:(callback:()=>void,delay:number)=>{timers.push({callback,delay});return timers.length-1;},cancelLater(){},fetchJSON:async(path:string)=>{
    if(path==="/api/v1/snapshot")return snapshot;
    if (path.startsWith("/api/v1/messages?")) {
      const before = new URLSearchParams(path.split("?")[1]).get("at_or_before_sequence");
      if (before === "0") return {messages: [message(0)], has_more: false};
      return {messages: [...(loaded ? [first] : []), reply, other], has_more: true, next_at_or_before_sequence: 0};
    }
    const batch=await answerBatch(path,(id)=>{if(id!==first.id)return next;if(originalRead instanceof HTTPError)throw originalRead;return originalRead;});
    if(batch)return batch;
    if(path.endsWith("/unread"))return {through_sequence:0,total:0,urgent:0,channels:[]};
    if(path==="/api/v1/hosts")return {hosts:[]};
    if(path.includes("open-commands"))return {items:[],has_more:false};
    if(path==="/sidebar-order")return {revision:0,channels:[],members:[]};
    return {revision:"r",entries:[{key:"display_name",running:"Page"},{key:"max_attachment_bytes",running:4096},{key:"max_message_bytes",running:8192},{key:"max_message_attachments",running:3},{key:"normal_delay_ms",running:0},{key:"low_delay_ms",running:0}],templates:{},plugins:{}};
  }} as unknown as RoomTransport;
  const controller=new RoomController(transport);
  vi.spyOn(controller,"setHumanStatus").mockResolvedValue(undefined as never);
  vi.spyOn(controller,"refreshAfterActivation").mockResolvedValue();vi.spyOn(controller,"refreshQuestionCount").mockResolvedValue();
  await controller.start();
  listeners.get("live.snapshot")!({data:JSON.stringify(snapshot.live)} as MessageEvent<string>);
  const store=new BrowserPreferenceStore({projectID:"render-p",publicPrefix:"/test/"});
  const renderApp = () => act(async () => root.render(
    <BrowserStorageProvider store={store}><App controller={controller}/></BrowserStorageProvider>,
  ));
  await renderApp();
  const stableRow = host.querySelector<HTMLLIElement>('[data-message-id="m3"]')!;
  expect(stableRow).toBeTruthy();
  expect([14, 15]).toContain(rowOwner(root, stableRow).tag);
  await renderApp();
  expect(rowOwner(root, stableRow).flags & 1).toBe(0);
  const emit=async(sequence:number,id:string,kind:string)=>act(async()=>{
    listeners.get("durable.event")!({data:JSON.stringify({sequence,event_type:kind,resource_type:"message",resource_id:id})} as MessageEvent<string>);
    // The event-collection window (50 or 100 ms), not the unread summary's own wait.
    timers.filter(timer=>timer.delay<=100).at(-1)!.callback();
  });
  rendered.length=0;
  const otherChannel = host.querySelector('[data-order-id="other"] .channel-button');
  expect(otherChannel?.textContent).toBe("# other");
  renderedChannels.length = 0;
  await emit(4,"m4","message.accepted");
  expect(rendered).toEqual(["m4"]);
  expect(renderedChannels.filter(id => id !== "c")).toEqual([]);
  rendered.length=0;originalRead={...first,content:{...first.content,text:"edited original"}};
  await emit(5,first.id,"message.read_state.updated");
  expect(rendered.sort()).toEqual(loaded?["m1","m2"]:["m2"]);
  expect(host.textContent).toContain("edited original");
  rendered.length=0;
  const text=host.querySelector<HTMLTextAreaElement>('textarea[aria-label="Message"]')!;
  await act(async()=>{Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype,"value")!.set!.call(text,"draft");text.dispatchEvent(new Event("input",{bubbles:true}));});
  expect(rendered).toEqual([]);
  originalRead=new HTTPError(404);await emit(6,first.id,"message.read_state.updated");
  expect([...new Set(rendered)]).toEqual(["m2"]);expect(host.textContent).toContain("missing");expect(host.textContent).not.toContain("edited original");

  const article = stableRow.querySelector("article")!;
  const indexBefore = Number(stableRow.dataset.index);
  await act(async () => controller.loadOlder());
  expect(controller.current().messages[0].id).toBe("m0");
  expect(host.querySelector('[data-message-id="m3"]')).toBe(stableRow);
  expect(stableRow.dataset.index).toBe(String(indexBefore + 1));
  expect(stableRow.querySelector("article")).toBe(article);

  const list = stableRow.closest("ol")!;
  const heightBefore = parseFloat(list.style.height);
  const remeasure = rowObservers.get(stableRow)!;
  await act(async () => remeasure());
  expect(parseFloat(list.style.height)).toBe(heightBefore + 60);
  expect(host.querySelector('[data-message-id="m3"]')).toBe(stableRow);
  expect(stableRow.querySelector("article")).toBe(article);
  controller.stop();
});

it("PAGESCALE parses annotated Markdown once for unchanged text and spans, then parses an edit",async()=>{
  const parse=vi.spyOn(markdown,"renderMarkdown");
  const first={...message(1),content:{format:"text/markdown",text:"**Hello @Me**"},mentions:[{start:8,length:3,kind:"member" as const,id:"me",name:"Me",state:"active",source:"explicit"}]};
  const render=(m:Message)=>act(async()=>root.render(<MentionMarkdown message={m} members={new Map()} channels={[]}/>));
  await render(first);expect(parse).toHaveBeenCalledTimes(1);
  await render({...first,mentions:structuredClone(first.mentions),read_state:[]});expect(parse).toHaveBeenCalledTimes(1);
  await render({...first,content:{...first.content,text:"**Hello @Me** again"}});expect(parse).toHaveBeenCalledTimes(2);
});
