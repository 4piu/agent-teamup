// @vitest-environment jsdom
// Each personal view's row shows a decorative icon before its name.
import {composerBox, composerText, fillComposer} from "./composer-test-support";
import {act} from "react";
import {createRoot, type Root} from "react-dom/client";
import {afterEach, beforeEach, describe, expect, it, vi} from "vitest";
import {App} from "./app";
import {RoomController, TransportResponseLostError, type RoomTransport} from "./state";
import {BrowserPreferenceStore, BrowserStorageProvider} from "./browser-storage";
import type {ConfigDocument, Member, RoomSnapshot} from "./types";

const renders = vi.hoisted(() => ({page: 0}));
// This unmemoized component renders with App, so it records whether a keystroke reached the page.
vi.mock("./project-name", async importOriginal => {
  const actual = await importOriginal<typeof import("./project-name")>();
  return {...actual, ProjectName: (props: Parameters<typeof actual.ProjectName>[0]) => { renders.page++; return actual.ProjectName(props); }};
});

const config = (name: string | null, revision = "opaque-a"): ConfigDocument => ({revision, templates: {}, plugins: {}, entries: [{key: "display_name", running: name, saved: "Not running"} as ConfigDocument["entries"][number]]});
function transport(answer: () => Promise<unknown> = async () => config("Apollo")) {
  const fetchJSON = vi.fn(async (_path: string, _init?: RequestInit) => answer());
  return {fetchJSON, events: vi.fn(), now: () => 0, later: vi.fn(), cancelLater: vi.fn()} as unknown as RoomTransport & {fetchJSON: typeof fetchJSON};
}
const member = (extra: Partial<Member> = {}): Member => ({id: "member", kind: "human", display_name: "Ada", description: "Original", avatar_seed: "kept-seed", revision: 3, membership: "active", presence: "online", activity: null, runtime: null, mail_paused:false,worker:null, control_mode: null, authority_epoch: 1, created_at: "2026-10-29T00:00:00Z", updated_at: "2026-10-29T00:00:00Z", last_online_at: null, ...extra});


describe("personal view icons", () => {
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
  async function mount(firstAnswer?: Promise<void>, locatorNotice = "") {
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
    await act(async()=>root!.render(<BrowserStorageProvider store={preferences}><App controller={controller} locatorNotice={locatorNotice}/></BrowserStorageProvider>));
    const text=composerBox(host)!;
    const fill=async(value:string)=>{await act(async()=>{fillComposer(text,value);});};
    const open = async (channel: string) => {
      await act(async () => {
        [...host.querySelectorAll<HTMLButtonElement>(".channel-row .channel-button")]
          .find(button => button.textContent === `# ${channel}`)!.click();
      });
    };
    return {controller, wire, submit, retry, text, fill, open, posts: () => posts};
  }

  it("shows a decorative icon before each personal view's name", async () => {
    await mount();
    const rows = [...host.querySelectorAll<HTMLButtonElement>(".personal-views .channel-button")];
    expect(rows.map(row => row.textContent)).toEqual(["For you", "Mentions", "Questions", "Bookmarks"]);
    expect(rows.map(row => row.firstElementChild?.getAttribute("data-icon"))).toEqual(["inbox", "at", "question", "bookmark"]);
    for (const row of rows) {
      const icon = row.querySelector("svg.icon")!;
      expect(icon.getAttribute("aria-hidden")).toBe("true");
      expect(row.firstElementChild).toBe(icon);
    }
  });
});
