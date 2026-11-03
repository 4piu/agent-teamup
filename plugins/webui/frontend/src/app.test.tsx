import {renderToStaticMarkup} from "react-dom/server";
import {describe, expect, it, vi} from "vitest";
import {memberFacts} from "./member-runtime";
import {connectorBuildNote} from "./composition";
import {App, backgroundNotices, connectionFailureDetail, disconnectedNotice, recipientPillIDs} from "./app";
import {ChannelPanel, NewChannelPanel} from "./admin-ui";
import type {RoomController} from "./state";
import type {WorkerView} from "./worker-commands";
import type {Message, RoomView} from "./types";
import {lostStreamText} from "./failure";
import {BrowserPreferenceStore, BrowserStorageProvider} from "./browser-storage";

const testStore = () => new BrowserPreferenceStore({projectID:"prj_test",publicPrefix:"/test/"}, () => ({getItem:()=>null,setItem:()=>undefined} as unknown as Storage));
const TestApp = ({controller}: {controller: RoomController}) => <BrowserStorageProvider store={testStore()}><App controller={controller}/></BrowserStorageProvider>;

// Member rows read the room worker/host owner in addition to the room itself.
const workerView: WorkerView={hosts:[],hostsLoaded:true,commands:{},latest:{},openCommands:[],results:{},commandHints:{}};
const rowStubs = {workers:{current:()=>workerView,subscribe:()=>()=>undefined}};

describe("room shell", () => {
  it("IBF R-49 keeps one Retry for each uncertain send and uses the channel prefix",()=>{
    const text="The message may have been sent. Retry sends the same message; it won't arrive twice.";
    const now="2026-10-30T00:00:00Z";
    const state:RoomView={connection:"connected",selectedChannelID:"chn_global",messages:[],hasMore:false,loadingOlder:false,
      submission:{state:"uncertain",message:text},messageSubmissions:{chn_other:{state:"uncertain",message:text}},
      snapshot:{project:{project_id:"prj_test"},through_sequence:1,members:[],channels:[
        {kind:"room",id:"chn_global",name:"global",global:true,status:"active",revision:1,created_at:now,updated_at:now},
        {kind:"room",id:"chn_other",name:"other",global:false,status:"active",revision:1,created_at:now,updated_at:now}],
        cohorts:[],instructions:[],room_instructions:{room_id:"room_test",text:"",revision:0,author_role:null,author_member_id:null,updated_at:null},caller:{role:"operator",member_id:"owner"},live:{members:[],runtime:{state:"ready"}}}};
    const sidebarOrder={current:()=>({revision:1,channels:[],members:[]}),busy:()=>false,notice:()=>undefined,announcement:()=>undefined,subscribe:()=>()=>undefined};
    const controller={current:()=>state,subscribe:()=>()=>undefined,sidebarOrder,...rowStubs} as unknown as RoomController;
    const markup=renderToStaticMarkup(<TestApp controller={controller}/>);
    expect(markup).toContain("In # other:");expect(markup.match(/>Retry<\/button>/g)).toHaveLength(2);
    expect(markup).not.toContain("discard retry token");expect(markup).not.toContain("Retry exact request");
  });

  it("collapses a complete channel audience while preserving ordinary recipient pills", () => {
    const audience = ["mem_claude", "human_peer", "mem_worker"];
    expect(recipientPillIDs(audience, new Set(audience))).toEqual(audience);
    expect(recipientPillIDs(audience, new Set(audience), audience)).toEqual(["*"]);
  });

  it("passes the saved sidebar member order through both recipient membership groups", () => {
    const now = "2026-01-01T00:00:00Z";
    const person = (id: string, name: string, kind: "agent" | "human") => ({id, kind, display_name: name, avatar_seed: null, membership: "active" as const, authority_epoch: 1, presence: "online" as const,
      runtime: null, activity: null, mail_paused:false,worker:null, last_online_at: now, control_mode: kind === "agent" ? "byoc" as const : null, revision: 1, created_at: now, updated_at: now});
    const members = [person("owner", "Owner", "human"), person("a", "A human", "human"), person("b", "B agent", "agent"), person("c", "C human", "human"), person("d", "D agent", "agent"), person("e", "E agent", "agent")];
    const state: RoomView = {connection: "connected", selectedChannelID: "chn_ops", messages: [], hasMore: false, loadingOlder: false,
      snapshot: {project: {project_id: "prj_test"}, through_sequence: 1, members,
        channels: [{kind: "room", id: "chn_ops", name: "ops", global: false, status: "active", revision: 1, created_at: now, updated_at: now}],
        cohorts: [{channel_id: "chn_ops", member_ids: ["d"]}], room_instructions: {room_id:"room_test",text:"",revision:0,author_role:null,author_member_id:null,updated_at:null}, instructions: [], caller: {role: "operator", member_id: "owner"}, live: {members, runtime: {state: "ready"}}}};
    const sidebarOrder = {current: () => ({revision: 4, channels: [], members: ["e", "d", "b", "c", "a"]}), busy: () => false, notice: () => undefined, announcement: () => undefined, subscribe: () => () => undefined};
    const controller = {current: () => state, subscribe: () => () => undefined, sidebarOrder, ...rowStubs} as unknown as RoomController;
    const markup = renderToStaticMarkup(<TestApp controller={controller} />), picker = markup.slice(markup.indexOf('aria-label="Add recipient"'));
    const navigation = markup.slice(markup.indexOf('aria-label="Room navigation"'), markup.indexOf('aria-label="Your profile"'));
    expect(navigation.indexOf(">For you</button>")).toBeLessThan(navigation.indexOf('<h2 id="channels-heading">Channels</h2>'));
    expect(navigation.indexOf(">Mentions</button>")).toBeLessThan(navigation.indexOf('<h2 id="channels-heading">Channels</h2>'));
    expect(navigation.indexOf(">Questions</button>")).toBeLessThan(navigation.indexOf('<h2 id="channels-heading">Channels</h2>'));
    expect(navigation).not.toContain('aria-label="Reorder #');
    const channelRow = navigation.slice(navigation.indexOf('data-order-id="chn_ops"'));
    expect(channelRow).toContain('aria-label="Edit # ops"');
    expect(picker.indexOf("Everyone in # ops")).toBeLessThan(picker.indexOf("In channel"));
    expect(picker.indexOf("In channel")).toBeLessThan(picker.indexOf("Not in channel"));
    const positions = (ids: string[]) => ids.map((id) => picker.indexOf(`data-recipient-id="${id}"`));
    expect(positions(["d", "c", "a"])).toEqual([...positions(["d", "c", "a"])].sort((left, right) => left - right));
    expect(positions(["e", "b"])).toEqual([...positions(["e", "b"])].sort((left, right) => left - right));
  });

  it("offers an ordinary empty instruction update and names the original uncertain channel", () => {
    const now = "2026-01-01T00:00:00Z";
    const state: RoomView = {connection: "connected", messages: [], hasMore: false, loadingOlder: false,
      channelCreation: {state: "uncertain", name: "Original channel", description: "Original description", message: "Retry the original request."},
      snapshot: {project: {project_id: "prj_test"}, through_sequence: 1, members: [],
        channels: [{kind: "room", id: "chn_global", name: "global", global: true, status: "active", revision: 1, created_at: now, updated_at: now}],
        room_instructions: {room_id:"room_test",text:"",revision:0,author_role:null,author_member_id:null,updated_at:null}, instructions: [], cohorts: [], caller: {role: "operator"}, live: {members: [], runtime: {state: "ready"}}}};
    // Channel settings live in Channel details; creation in New channel.
    const details = renderToStaticMarkup(<ChannelPanel room={state} controller={{} as RoomController} channelID="chn_global" close={() => undefined} showAttachmentMessage={async () => false} />);
    const creation = renderToStaticMarkup(<NewChannelPanel room={state} controller={{} as RoomController} close={() => undefined} />);
    const markup = details + creation;
    // Channel details shows Save and Cancel only once a value differs from what is saved (AT-40);
    // an emptied instruction is an ordinary save. New channel always ends in Cancel, then Create (contract A5).
    expect(details).not.toMatch(/>Save<\/button>/);
    expect(details).not.toContain(">Cancel<");
    expect(creation.match(/<button[^>]*>(Cancel|Create)<\/button>/g)?.map((button) => button.replace(/<[^>]*>/g, ""))).toEqual(["Cancel", "Create"]);
    expect(markup.match(/<textarea[^>]*>/)?.[0]).not.toContain("required");
    // Creation sets the instruction too, under the panel's own title.
    expect(markup).not.toContain("<h3>Create channel</h3>");
    expect(markup).toContain("Instruction<textarea");
    expect(markup).toContain("Original channel: Original channel.");
    expect(markup).toContain("Original description: Original description");
    expect(markup).toContain("Retry exact channel creation");
    expect(markup).toMatch(/<button(?=[^>]*\sdisabled="")(?=[^>]*\stype="submit")[^>]*>Create<\/button>/);
  });

  it("renders hostile content and metadata only as text", () => {
    const hostile = `<img src=x onerror=alert(1)><script>alert("x")</script>`;
    const state: RoomView = {
      connection: "connected", selectedChannelID: "chn_global", hasMore: false, loadingOlder: false,
      live: {members: [], runtime: {state: "ready"}},
      snapshot: {
        project: {project_id: "prj_test"}, through_sequence: 1,
        members: [{id: "mem_x", kind: "agent", display_name: hostile, avatar_seed: null, membership:"active", authority_epoch:1, presence:"online", runtime: null, activity:{status:"unknown", reason:null, observed_at:null, historical:false}, mail_paused:false,worker:null, last_online_at:null, control_mode:"byoc", revision:1, created_at:"2026-01-01T00:00:00Z", updated_at:"2026-01-01T00:00:00Z"}],
        channels: [{kind: "room", id: "chn_global", name: "global", global: true, status: "active", revision: 1, created_at: "2026-01-01T00:00:00Z", updated_at: "2026-01-01T00:00:00Z"}],
        cohorts: [], room_instructions: {room_id:"room_test",text:"",revision:0,author_role:null,author_member_id:null,updated_at:null}, instructions: [{channel_id: "chn_global", text: hostile, revision: 1, author_role: "operator", updated_at: "2026-01-01T00:00:00Z"}],
        caller: {role: "operator"}, live: {members: [], runtime: {state: "ready"}}
      },
      messages: [{id: "msg_x", accepted_sequence: 1, sender_member_id: "mem_x", channel_id: "chn_global", recipient_member_ids: ["mem_x"], content: {format: "text/markdown", text: hostile}, priority: "normal", created_at: "2026-01-01T00:00:00Z",
        read_state: [{member_id: "mem_x", seen_at: "2026-01-01T00:00:01Z", reply_state: null, replied_at: null}]}],
      inbox: {unreadTotal: 1, unreadPriority: 0, byChannel: {}}
    };
    const controller = {current: () => state, subscribe: () => () => undefined, ...rowStubs} as unknown as RoomController;
    const markup = renderToStaticMarkup(<TestApp controller={controller} />);
    expect(markup).toContain("&lt;script&gt;");
    expect(markup).not.toContain("<script>");
    expect(markup).not.toContain("<img src=x");
    expect(markup).toContain('aria-label="Seen by &lt;img');
    expect(markup).not.toContain("was not read:");
  });

  it("shows readers and closed entries, nothing for unread or untracked, and no old delivery UI", () => {
    const now = "2026-01-01T00:00:00Z";
    const person = (id: string, name: string, kind = "agent") => ({id, kind, display_name: name, avatar_seed: null, membership: "active" as const, authority_epoch: 1, presence: "online" as const,
      runtime: null, activity: kind === "agent" ? {status: "busy" as const, reason: null, observed_at: now, historical: false} : null,
      mail_paused:true,worker:null, last_online_at: now, control_mode: kind === "agent" ? "byoc" as const : null, revision: 1, created_at: now, updated_at: now});
    const members = [person("mem_owner", "Owner", "human"), person("mem_ada", "Ada"), person("mem_bob", "Bob"), {...person("mem_cyd", "Cyd"), membership: "dismissed" as const}, person("mem_dee", "Dee")];
    const message = (id: string, sequence: number, read_state: Message["read_state"]): Message => ({id, accepted_sequence: sequence, sender_member_id: "mem_owner", channel_id: "chn_global",
      recipient_member_ids: ["mem_ada", "mem_bob", "mem_cyd", "mem_dee"], priority: "normal", content: {format: "text/plain", text: `text ${id}`}, created_at: now, read_state});
    const view: RoomView = {connection: "connected", selectedChannelID: "chn_global", hasMore: false, loadingOlder: false,
      snapshot: {project: {project_id: "prj_test"}, through_sequence: 3, members,
        channels: [{kind: "room", id: "chn_global", name: "global", global: true, status: "active", revision: 1, created_at: now, updated_at: now}],
        cohorts: [], room_instructions: {room_id:"room_test",text:"",revision:0,author_role:null,author_member_id:null,updated_at:null}, instructions: [], caller: {role: "operator", member_id: "mem_owner"}, live: {members, runtime: {state: "ready"}}},
      inbox: {unreadTotal: 3, unreadPriority: 0, byChannel: {chn_global: 3}},
      messages: [
        message("msg_group", 1, [{member_id: "mem_ada", seen_at: now, reply_state: null, replied_at: null}, {member_id: "mem_bob", seen_at: null, reply_state: null, replied_at: null},
          {member_id: "mem_cyd", seen_at: null, reply_state: null, replied_at: null}, {member_id: "mem_dee", seen_at: now, reply_state: null, replied_at: null}]),
        message("msg_untracked", 2, null),
        {...message("msg_unread", 3, [{member_id: "mem_owner", seen_at: null, reply_state: null, replied_at: null}]), sender_member_id: "mem_ada", recipient_member_ids: ["mem_owner"], priority: "low"}
      ]};
    const controller = {current: () => view, subscribe: () => () => undefined, ...rowStubs} as unknown as RoomController;
    const markup = renderToStaticMarkup(<TestApp controller={controller} />);
    // The untracked message has no footer; the other two do (W5-2: any non-empty read state).
    expect(markup.match(/aria-label="Read state"/g)).toHaveLength(2);
    // Ada and Dee read the group message; Bob has not: the line says "Seen by 2". The owner has not seen the third: "Sent".
    expect(markup).toContain('aria-label="Seen by 2; show who"');
    expect(markup).toContain('aria-label="Sent; show who"');
    expect(markup).not.toContain("Seen by 3");
    // Observation times are diagnostics, not people-panel facts.
    expect(markup).not.toContain("Last observed");
    expect(markup).not.toContain(">Evidence ");
    expect(markup).toContain("⚠ Cyd: Removed");
    // The channel list carries unread counts; the top bar has no total.
    expect(markup).not.toContain('class="unread-total"');
    // The row keeps the activity line; delivery state lives in the profile card.
    expect(markup).toContain("Working");
    // Its menu is drawn only when opened (a Menu portal); the browser specs read its items.
    expect(markup).toContain("Actions for");
    // W5-7: the low unread message keeps its badge; the pre-landing wake copy is gone.
    expect(markup).toContain(">Low</span>");
    expect(markup).not.toContain("Shown on your next read or wake.");
    for (const removed of ["Redeliver", "Clear pending queue", "Recipient actions", "Queued in Teamup", "Queued in harness", "Awaiting receipt", "Steered",
      "Outcome unknown", "Inbox committed", "Native input accepted", "Waiting for message action receipts"]) expect(markup).not.toContain(removed);
  });

  it("W5-6 replaces the Teamup channel's composer with the refusal and names its unread badge", () => {
    const now = "2026-01-01T00:00:00Z";
    const mail: Message = {id: "msg_mail", accepted_sequence: 1, sender_member_id: "mem_system", sender_label: "Teamup", channel_id: "chn_mail", recipient_member_ids: ["mem_owner"],
      priority: "normal", content: {format: "text/plain", text: "Your message was withdrawn."}, created_at: now, regarding_message_id: "msg_original",
      read_state: [{member_id: "mem_owner", seen_at: null, reply_state: null, replied_at: null}]};
    const view: RoomView = {connection: "connected", selectedChannelID: "chn_mail", hasMore: false, loadingOlder: false, messages: [mail],
      snapshot: {project: {project_id: "prj_test"}, through_sequence: 1, members: [],
        channels: [{kind: "private_mail", id: "chn_mail", name: "mail_mem_owner", global: false, status: "active", revision: 1, created_at: now, updated_at: now},
          {kind: "room", id: "chn_global", name: "global", global: true, status: "active", revision: 1, created_at: now, updated_at: now}],
        cohorts: [], room_instructions: {room_id: "room_test", text: "", revision: 0, author_role: null, author_member_id: null, updated_at: null}, instructions: [], caller: {role: "operator", member_id: "mem_owner"}, live: {members: [], runtime: {state: "ready"}}},
      inbox: {unreadTotal: 1, unreadPriority: 0, byChannel: {chn_mail: 1}}};
    const controller = {current: () => view, subscribe: () => () => undefined, ...rowStubs} as unknown as RoomController;
    const markup = renderToStaticMarkup(<TestApp controller={controller} />);
    expect(markup).not.toContain('class="composer"');
    expect(markup).toMatch(/<p class="composer-closed" role="note">Messages from Teamup can(&#x27;|')t be answered\.<\/p>/);
    expect(markup).toContain('aria-label="Jump to first unread in Teamup: 1 unread messages"');
    // The mail links to the message it is about, and its end carries the Seen marker.
    expect(markup).toContain("Open the message");
    expect(markup).toContain('<span class="seen-marker" aria-hidden="true" data-seen-id="msg_mail">');
  });

  it("flags a member card only for a differing connector build", () => {
    const now = "2026-01-01T00:00:00Z";
    const agent = (id: string, name: string, state?: string) => ({id, kind: "agent", display_name: name, avatar_seed: null, membership: "active" as const, authority_epoch: 1, presence: "online" as const,
      runtime: null, activity: null, mail_paused:false,worker:null, last_online_at: now, control_mode: "byoc" as const, revision: 1, created_at: now, updated_at: now,
      ...(state === undefined ? {} : {connector_build_state: state})});
    const members = [{...agent("mem_owner", "Owner"), kind: "human", control_mode: null}, agent("mem_a", "Aaa", "different"), agent("mem_b", "Bbb", "same"), agent("mem_c", "Ccc", "unknown"), agent("mem_d", "Ddd")];
    const view: RoomView = {connection: "connected", selectedChannelID: "chn_global", hasMore: false, loadingOlder: false, messages: [],
      snapshot: {project: {project_id: "prj_test"}, through_sequence: 1, members,
        channels: [{kind: "room", id: "chn_global", name: "global", global: true, status: "active", revision: 1, created_at: now, updated_at: now}],
        cohorts: [], room_instructions: {room_id: "room_test", text: "", revision: 0, author_role: null, author_member_id: null, updated_at: null}, instructions: [],
        caller: {role: "operator", member_id: "mem_owner"}, live: {members: [], runtime: {state: "ready"}}}};
        const controller = {current: () => view, subscribe: () => () => undefined, ...rowStubs} as unknown as RoomController;
    // The row no longer carries the note; the profile card does, for a differing build only.
    expect(renderToStaticMarkup(<TestApp controller={controller} />)).not.toContain("connector-skew");
    const note = (member: typeof members[number]) => memberFacts(member as never, String).some((fact) => fact.label === "Connector" && fact.value === connectorBuildNote);
    expect(members.filter(note).map((member) => member.display_name)).toEqual(["Aaa"]);
  });

  it("shows the out-of-date and not-saved notices only while connected, and never forgets them (AT-144 D1)", () => {
    const base: RoomView = {connection: "connected", messages: [], hasMore: false, loadingOlder: false};
    const controller = {refreshOutOfDate: vi.fn(async () => undefined), retryReadMarks: vi.fn(async () => undefined)};
    expect(backgroundNotices(base, controller)).toEqual([]);
    const failed: RoomView = {...base, outOfDate: true, readMarks: {reason: "The room had a problem with this.", retrying: false}};
    const shown = backgroundNotices(failed, controller);
    expect(shown.map((notice) => [notice.key, notice.title, notice.detail, notice.action?.label])).toEqual([
      ["out-of-date", "Some information may be out of date.", undefined, "Retry"],
      ["read-marks", "Couldn't save your read marks.", "The room had a problem with this.", "Try again"]]);
    shown[0].action!.onClick(); shown[1].action!.onClick();
    expect(controller.refreshOutOfDate).toHaveBeenCalledTimes(1);
    expect(controller.retryReadMarks).toHaveBeenCalledTimes(1);
    // While the connection notice explains the trouble, they are hidden; the state that backs them is untouched.
    for (const connection of ["connecting", "reconnecting", "disconnected"] as const) expect(backgroundNotices({...failed, connection}, controller)).toEqual([]);
    expect(backgroundNotices({...failed, retrying: true}, controller)).toEqual([]);
    expect(backgroundNotices({...failed, connection: "connected"}, controller)).toHaveLength(2);
    const retrying = backgroundNotices({...base, readMarks: {reason: "x", retrying: true}}, controller);
    expect(retrying[0]).toMatchObject({detail: "Trying again…", action: undefined});
  });

  it("names a dropped live connection in its own words (AT-144 D4)", () => {
    const base: RoomView = {connection: "disconnected", messages: [], hasMore: false, loadingOlder: false, connectionIssue: "response"};
    expect(connectionFailureDetail({...base, error: lostStreamText})).toBe("Lost the live connection. Reconnecting…");
    expect(connectionFailureDetail(base)).toBe("The room returned an error.");
  });

  it("reports loss without inferring a stop, and stopped only after an explicit stop", () => {
    const base: RoomView = {connection: "connected", messages: [], hasMore: false, loadingOlder: false};
    expect(disconnectedNotice(base)).toBeUndefined();
    expect(disconnectedNotice({...base, connection: "reconnecting"})).toBeUndefined();
    const lost = disconnectedNotice({...base, connection: "disconnected"});
    expect(lost).toBe("Disconnected.");
    const ready = {members: [], runtime: {state: "ready"}};
    expect(disconnectedNotice({...base, connection: "disconnected", live: ready})).toBe("Disconnected.");
    const stopping = {members: [], runtime: {state: "stopping"}};
    expect(disconnectedNotice({...base, connection: "disconnected", live: stopping})).toMatch(/^The room stopped\./);
    expect(connectionFailureDetail({...base, connection: "disconnected", connectionIssue: "unreachable"})).toBe("Can't reach the room.");
    expect(connectionFailureDetail({...base, connection: "disconnected", connectionIssue: "response"})).toBe("The room returned an error.");
    expect(connectionFailureDetail({...base, connection: "disconnected", connectionIssue: "unreachable", userRetryFailed: true})).toBe("Still can't reach the room.");
    expect(connectionFailureDetail({...base, connection: "disconnected", connectionIssue: "response", userRetryFailed: true})).toBe("The room still returned an error.");
  });

  describe("W-6 connection states", () => {
    const shown = (patch: Partial<RoomView>) => {
      const view: RoomView = {connection: "connected", messages: [], hasMore: false, loadingOlder: false, ...patch};
      const controller = {current: () => view, subscribe: () => () => undefined, ...rowStubs} as unknown as RoomController;
      return renderToStaticMarkup(<TestApp controller={controller} />);
    };
    const label = (markup: string) => /class="connection visually-hidden"[^>]*>([^<]*)</.exec(markup)?.[1];

    it("says nothing about the connection when it is connected, and never shows a Connected banner", () => {
      const markup = shown({});
      expect(label(markup)).toBe("");
      expect(markup).not.toContain("Connected");
      expect(markup).not.toContain("Lost the live connection");
    });

    it("shows the label only while connecting, and the loss text alone after a stream loss", () => {
      expect(label(shown({connection: "connecting"}))).toBe("Connecting…");
      const lost = shown({connection: "reconnecting", streamLost: true});
      expect(lost.split("Lost the live connection. Reconnecting…")).toHaveLength(2);
      expect(lost).not.toContain("Retry");
      expect(label(lost)).toBe("");
    });

    it("UIFIX shows only the loss sentence without Retry or a hidden disconnect label", () => {
      const markup = shown({connection: "lost", error: "private frame details", live: {members: [], runtime: {state: "stopping"}}});
      expect(markup.split("Lost the live connection. Reconnecting…")).toHaveLength(2);
      expect(markup).not.toContain("Retry");
      expect(markup).not.toContain("private frame details");
      expect(markup).not.toContain("The room stopped");
      expect(label(markup)).toBe("");
    });

    it.each([["teamup_updated", "Teamup was updated. Reload this page."], ["replaced", "This tab was replaced by a newer one."], ["room_too_old", "This app needs a newer Teamup room. Update Teamup in this project to continue."]] as const)("a %s tab shows its text with Reload and no connecting label", (blocked, text) => {
      const markup = shown({connection: "disconnected", blocked});
      expect(markup.split(text)).toHaveLength(2);
      expect(markup).toContain(">Reload<");
      expect(label(markup)).toBe("");
      expect(markup).not.toContain("Connecting…");
      expect(markup).not.toContain("Disconnected");
    });
  });
});
