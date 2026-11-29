// @vitest-environment jsdom
import {act} from "react";
import {createRoot, type Root} from "react-dom/client";
import {afterEach, beforeEach, describe, expect, it, vi} from "vitest";
import {App} from "./app";
import {HTTPError, RoomController, TransportResponseLostError, type RoomTransport} from "./state";
import {BrowserPreferenceStore, BrowserStorageProvider} from "./browser-storage";
import type {ConfigDocument, Member, RoomSnapshot} from "./types";

const config = (name: string | null, revision = "opaque-a"): ConfigDocument => ({revision, templates: {}, plugins: {}, entries: [{key: "display_name", running: name, saved: "Not running"} as ConfigDocument["entries"][number]]});
function transport(answer: () => Promise<unknown> = async () => config("Apollo")) {
  const fetchJSON = vi.fn(async (_path: string, _init?: RequestInit) => answer());
  return {fetchJSON, events: vi.fn(), now: () => 0, later: vi.fn(), cancelLater: vi.fn()} as unknown as RoomTransport & {fetchJSON: typeof fetchJSON};
}
const member = (extra: Partial<Member> = {}): Member => ({id: "member", kind: "human", display_name: "Ada", description: "Original", avatar_seed: "kept-seed", revision: 3, membership: "active", presence: "online", activity: null, runtime: null, mail_paused:false,worker:null, control_mode: null, authority_epoch: 1, created_at: "2026-10-29T00:00:00Z", updated_at: "2026-10-29T00:00:00Z", last_online_at: null, ...extra});


describe("AT-354 a failed send shows one message", () => {
  let root: Root | undefined; let host: HTMLDivElement;
  beforeEach(() => {
    (globalThis as {IS_REACT_ACT_ENVIRONMENT?: boolean}).IS_REACT_ACT_ENVIRONMENT = true;
    vi.stubGlobal("matchMedia", vi.fn(() => ({matches: false, addEventListener() {}, removeEventListener() {}})));
    vi.stubGlobal("ResizeObserver", class {observe() {} unobserve() {} disconnect() {}});
    vi.stubGlobal("requestAnimationFrame", vi.fn(() => 0)); vi.stubGlobal("cancelAnimationFrame", vi.fn());
    host = document.createElement("div"); document.body.append(host);
  });
  afterEach(async () => {if(root) await act(async()=>root!.unmount());host.remove();vi.unstubAllGlobals();});
  it.each([["a 500", () => new TransportResponseLostError(new HTTPError(500, {error: {message: "The room had a problem."}})), true],
    ["no answer", () => new TransportResponseLostError(), true],
    ["a 422", () => new HTTPError(422, {error: {message: "That message was refused."}}), false]])("SF-1/SF-2 send answered with %s", async (_name, failure, uncertain) => {
    const wire=transport();
    wire.fetchJSON.mockImplementation(async(path,init)=>{
      if(path==="/api/v1/messages"&&init?.method==="POST"){
        throw failure();
      }
      if(path.startsWith("/api/v1/messages?"))return {messages:[],has_more:false,next_at_or_before_sequence:null};
      if(path === "/sidebar-order")return {revision:0,channels:[],members:[]};
      return {...config("Apollo"),entries:[...config("Apollo").entries,{key:"max_attachment_bytes",running:4096},{key:"max_message_bytes",running:8192},{key:"max_message_attachments",running:3},{key:"normal_delay_ms",running:0},{key:"low_delay_ms",running:0}]};
    });
    const controller=new RoomController(wire);
    vi.spyOn(controller,"setHumanStatus").mockResolvedValue(undefined as never);
    vi.spyOn(controller,"refreshAfterActivation").mockResolvedValue();
    vi.spyOn(controller,"refreshQuestionCount").mockResolvedValue();
    const snapshot={project:{project_id:"project"},through_sequence:0,members:[member(),member({id:"other",display_name:"Other"})],channels:[{kind:"room",id:"channel",name:"global",description:"",global:true,status:"active",revision:1},{kind:"room",id:"second",name:"second",description:"",global:false,status:"active",revision:1}],instructions:[],cohorts:[],room_instructions:{room_id:"room",text:"",revision:1},caller:{role:"operator",member_id:"member"}} as unknown as RoomSnapshot;
    Object.assign(controller,{state:{connection:"connected",snapshot,selectedChannelID:"channel",messages:[],hasMore:false,loadingOlder:false}});
    root=createRoot(host); const preferences=new BrowserPreferenceStore({projectID:`at354-${_name}`,publicPrefix:"/test/"});
    await act(async()=>root!.render(<BrowserStorageProvider store={preferences}><App controller={controller}/></BrowserStorageProvider>));
    const text=host.querySelector<HTMLTextAreaElement>('textarea[aria-label="Message"]')!;
    await act(async()=>{Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype,"value")!.set!.call(text,"hello");text.dispatchEvent(new Event("input",{bubbles:true}));});
    await act(async()=>{text.closest("form")!.dispatchEvent(new Event("submit",{bubbles:true,cancelable:true}));});
    const composer = host.querySelector("form.composer")!;
    const retry = [...composer.querySelectorAll("button")].some(b => b.textContent === "Retry");
    if (uncertain) {
      expect(composer.querySelector(".notice.warning")).not.toBeNull(); expect(retry).toBe(true);
      expect(composer.querySelector('[role="alert"].validation-error')).toBeNull();
    } else {
      expect(composer.querySelector('[role="alert"].validation-error')?.textContent).not.toBe("");
      expect(composer.querySelector('[role="alert"].validation-error')).not.toBeNull(); expect(composer.querySelector(".notice.warning")).toBeNull();
    }
  });
});
