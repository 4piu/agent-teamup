// @vitest-environment jsdom
import {act} from "react";
import {createRoot, type Root} from "react-dom/client";
import {afterEach, beforeEach, describe, expect, it, vi} from "vitest";
import {App} from "./app";
import {RoomController, TransportResponseLostError, type RoomTransport} from "./state";
import {BrowserPreferenceStore, BrowserStorageProvider} from "./browser-storage";
import type {ConfigDocument, Member, RoomSnapshot} from "./types";

const config = (name: string | null, revision = "opaque-a"): ConfigDocument => ({revision, templates: {}, plugins: {}, entries: [{key: "display_name", running: name, saved: "Not running"} as ConfigDocument["entries"][number]]});
function transport(answer: () => Promise<unknown> = async () => config("Apollo")) {
  const fetchJSON = vi.fn(async (_path: string, _init?: RequestInit) => answer());
  return {fetchJSON, events: vi.fn(), now: () => 0, later: vi.fn(), cancelLater: vi.fn()} as unknown as RoomTransport & {fetchJSON: typeof fetchJSON};
}
const member = (extra: Partial<Member> = {}): Member => ({id: "member", kind: "human", display_name: "Ada", description: "Original", avatar_seed: "kept-seed", revision: 3, membership: "active", presence: "online", activity: null, runtime: null, mail_paused:false,worker:null, control_mode: null, authority_epoch: 1, created_at: "2026-10-29T00:00:00Z", updated_at: "2026-10-29T00:00:00Z", last_online_at: null, ...extra});


describe("CO-25 uncertain retry draft retention", () => {
  let root: Root | undefined; let host: HTMLDivElement;
  beforeEach(() => {
    (globalThis as {IS_REACT_ACT_ENVIRONMENT?: boolean}).IS_REACT_ACT_ENVIRONMENT = true;
    vi.stubGlobal("matchMedia", vi.fn(() => ({matches: false, addEventListener() {}, removeEventListener() {}})));
    vi.stubGlobal("ResizeObserver", class {observe() {} unobserve() {} disconnect() {}});
    vi.stubGlobal("requestAnimationFrame", vi.fn(() => 0)); vi.stubGlobal("cancelAnimationFrame", vi.fn());
    host = document.createElement("div"); document.body.append(host);
  });
  afterEach(async () => {if(root) await act(async()=>root!.unmount());host.remove();vi.unstubAllGlobals();});
  it.each([{edited:false,navigate:false},{edited:false,navigate:true},{edited:true,navigate:true}])("keeps only an edited draft: %j", async ({edited,navigate}) => {
    const wire=transport(); let posts=0;
    wire.fetchJSON.mockImplementation(async(path,init)=>{
      if(path==="/api/v1/messages"&&init?.method==="POST"){
        posts++;if(posts===1)throw new TransportResponseLostError();
        return {message:{id:"sent",channel_id:"channel",sender_member_id:"member",accepted_sequence:1,content:{format:"text/plain",text:"original message"},priority:"normal",recipient_member_ids:["other"],mentions:[],attachments:[],reactions:{items:[],total:0},created_at:"2026-11-03T00:00:00Z"}};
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
    const submit=vi.spyOn(controller,"submitMessage");
    const retry=vi.spyOn(controller,"retryUncertainMessage");
    root=createRoot(host); const preferences=new BrowserPreferenceStore({projectID:`review-${edited}-${navigate}`,publicPrefix:"/test/"});
    await act(async()=>root!.render(<BrowserStorageProvider store={preferences}><App controller={controller}/></BrowserStorageProvider>));
    const text=host.querySelector<HTMLTextAreaElement>('textarea[aria-label="Message"]')!;
    const fill=async(value:string)=>{await act(async()=>{Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype,"value")!.set!.call(text,value);text.dispatchEvent(new Event("input",{bubbles:true}));});};
    await fill("original message");
    await act(async()=>{text.closest("form")!.dispatchEvent(new Event("submit",{bubbles:true,cancelable:true}));});
    expect(submit).toHaveBeenCalledTimes(1);
    expect(controller.current().submission?.state).toBe("uncertain");
    if(navigate) { await act(async()=>{[...host.querySelectorAll<HTMLButtonElement>(".channel-row .channel-button")].find(b=>b.textContent==="# second")!.click();}); }
    if(edited){await fill("next message I have not sent");expect(text.value).toBe("next message I have not sent");}
    if(navigate) { await act(async()=>{[...host.querySelectorAll<HTMLButtonElement>(".channel-row .channel-button")].find(b=>b.textContent==="# global")!.click();}); }
    const button=[...host.querySelectorAll("button")].find(b=>b.textContent==="Retry")!;
    expect(button).toBeDefined();
    await act(async()=>button.click());
    expect(retry).toHaveBeenCalledTimes(1);
    expect(posts).toBe(2);
    const requests=wire.fetchJSON.mock.calls.filter(([path,init])=>path==="/api/v1/messages"&&init?.method==="POST");
    expect(requests[1][1]?.body).toBe(requests[0][1]?.body);
    expect(requests[1][1]?.headers).toEqual(requests[0][1]?.headers);
    // The channel's audience is one member, so the reset field names that member (AT-358 RO-1).
    if(!edited){expect(host.textContent).not.toContain("Everyone in # global");expect(host.querySelector('[aria-label="Remove Other"]')).not.toBeNull();}
    expect(text.value).toBe(edited?"next message I have not sent":"");
  });
});
