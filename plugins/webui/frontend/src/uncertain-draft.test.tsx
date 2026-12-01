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
  const entry = {projectID: "review-channel-drafts", publicPrefix: "/test/"};
  const draftKey = (channel: string) => `teamup.webui.v1:${JSON.stringify([entry.projectID, entry.publicPrefix, "draft", "member", channel])}`;
  beforeEach(() => {
    (globalThis as {IS_REACT_ACT_ENVIRONMENT?: boolean}).IS_REACT_ACT_ENVIRONMENT = true;
    vi.stubGlobal("matchMedia", vi.fn(() => ({matches: false, addEventListener() {}, removeEventListener() {}})));
    vi.stubGlobal("ResizeObserver", class {observe() {} unobserve() {} disconnect() {}});
    vi.stubGlobal("requestAnimationFrame", vi.fn(() => 0)); vi.stubGlobal("cancelAnimationFrame", vi.fn());
    localStorage.clear();
    host = document.createElement("div"); document.body.append(host);
  });
  afterEach(async () => {if(root) await act(async()=>root!.unmount());host.remove();vi.unstubAllGlobals(); vi.restoreAllMocks();});
  async function mount(firstAnswer?: Promise<void>) {
    const wire=transport(); let posts=0;
    wire.fetchJSON.mockImplementation(async(path,init)=>{
      if(path==="/api/v1/messages"&&init?.method==="POST"){
        posts++;
        if (posts === 1) {
          if (!firstAnswer) throw new TransportResponseLostError();
          await firstAnswer;
        }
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
    root=createRoot(host); const preferences=new BrowserPreferenceStore(entry);
    await act(async()=>root!.render(<BrowserStorageProvider store={preferences}><App controller={controller}/></BrowserStorageProvider>));
    const text=host.querySelector<HTMLTextAreaElement>('textarea[aria-label="Message"]')!;
    const fill=async(value:string)=>{await act(async()=>{Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype,"value")!.set!.call(text,value);text.dispatchEvent(new Event("input",{bubbles:true}));});};
    const open = async (channel: string) => {
      await act(async () => {
        [...host.querySelectorAll<HTMLButtonElement>(".channel-row .channel-button")]
          .find(button => button.textContent === `# ${channel}`)!.click();
      });
    };
    return {controller, wire, submit, retry, text, fill, open, posts: () => posts};
  }

  it.each([false, true])("clears the admitted draft only in its own channel (switched: %s)", async (navigate) => {
    const {controller, wire, submit, retry, text, fill, open, posts} = await mount();
    await fill("original message");
    await act(async()=>{text.closest("form")!.dispatchEvent(new Event("submit",{bubbles:true,cancelable:true}));});
    expect(submit).toHaveBeenCalledTimes(1);
    expect(controller.current().submission?.state).toBe("uncertain");
    if (navigate) {
      await open("second");
      expect(text.value).toBe("");
      await fill("a different draft");
      await open("global");
      expect(text.value).toBe("original message");
    }
    const button=[...host.querySelectorAll("button")].find(b=>b.textContent==="Retry")!;
    expect(button).toBeDefined();
    await act(async()=>button.click());
    expect(retry).toHaveBeenCalledTimes(1);
    expect(posts()).toBe(2);
    const requests=wire.fetchJSON.mock.calls.filter(([path,init])=>path==="/api/v1/messages"&&init?.method==="POST");
    expect(requests[1][1]?.body).toBe(requests[0][1]?.body);
    expect(requests[1][1]?.headers).toEqual(requests[0][1]?.headers);
    // The channel's audience is one member, so the reset field names that member (AT-358 RO-1).
    expect(host.textContent).not.toContain("Everyone in # global");
    expect(host.querySelector('[aria-label="Remove Other"]')).not.toBeNull();
    expect(text.value).toBe("");
    expect(localStorage.getItem(draftKey("channel"))).toBeNull();
    if (navigate) {
      await open("second");
      expect(text.value).toBe("a different draft");
    }
  });

  it("clears only the sending channel when the admission arrives after switching", async () => {
    let admit!: () => void;
    const answer = new Promise<void>(resolve => { admit = resolve; });
    const {text, fill, open} = await mount(answer);
    await fill("sending from global");
    await act(async () => text.form!.dispatchEvent(new Event("submit", {bubbles: true, cancelable: true})));
    expect(JSON.parse(localStorage.getItem(draftKey("channel"))!)).toMatchObject({sending: true});
    await open("second");
    await fill("keep this");
    await act(async () => admit());
    expect(text.value).toBe("keep this");
    expect(localStorage.getItem(draftKey("channel"))).toBeNull();
    await open("global");
    expect(text.value).toBe("");
  });

  it("restores the warning notices under the text box and dismisses them independently", async () => {
    localStorage.setItem(draftKey("channel"), JSON.stringify({
      v: 1, text: "saved draft", mentions: [], recipients: ["other"],
      everyone: false, priority: "low", files: ["one.txt", "two.txt"], sending: true,
    }));
    const {text, open} = await mount();
    expect(text.value).toBe("saved draft");
    expect(host.querySelector<HTMLSelectElement>('.priority-field select')?.value).toBe("low");
    const composer = text.closest("form")!;
    const status = () => [...composer.querySelectorAll('[role="status"]')];
    const fileNote = status().find(node => node.textContent?.includes("2 attached files weren't kept: one.txt, two.txt. Attach them again."))!;
    expect(fileNote).toBeDefined();
    expect(fileNote.querySelector("button")?.getAttribute("aria-label")).toBe("Dismiss");
    expect(text.compareDocumentPosition(fileNote) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    expect(status().some(node => node.textContent?.includes("This draft may already have been sent. Check the conversation before sending."))).toBe(true);
    await act(async () => fileNote.querySelector("button")!.click());
    expect(JSON.parse(localStorage.getItem(draftKey("channel"))!)).toMatchObject({files: [], sending: true});
    await open("second");
    expect(text.value).toBe("");
    await open("global");
    expect(text.value).toBe("saved draft");
    expect(status().some(node => node.textContent?.includes("weren't kept"))).toBe(false);
    const sendNote = status().find(node => node.textContent?.includes("may already have been sent"))!;
    await act(async () => sendNote.querySelector("button")!.click());
    expect(JSON.parse(localStorage.getItem(draftKey("channel"))!)).toMatchObject({sending: false});
  });
  it("keeps typing in separate channels when storage refuses a write", async () => {
    const {text, fill, open} = await mount();
    const save = Storage.prototype.setItem;
    vi.spyOn(Storage.prototype, "setItem").mockImplementation(function (this: Storage, key, value) {
      if (key === draftKey("channel")) throw new DOMException("quota exceeded", "QuotaExceededError");
      save.call(this, key, value);
    });
    await fill("memory only");
    const refusal = () => [...text.closest("form")!.querySelectorAll('[role="status"]')]
      .find(node => node.textContent === "This browser can't keep this draft after a reload.");
    expect(refusal()).toBeDefined();
    expect(refusal()?.querySelector("button")).toBeNull();
    await open("second");
    expect(text.value).toBe("");
    expect(refusal()).toBeUndefined();
    await fill("other channel");
    await open("global");
    expect(text.value).toBe("memory only");
    expect(refusal()).toBeDefined();
  });

});
