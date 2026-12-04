import {renderToStaticMarkup} from "react-dom/server";
import {describe, expect, it, vi} from "vitest";
import type {Member, Message, RoomView} from "./types";
import type {RoomController} from "./state";
import {BrowserPreferenceStore, BrowserStorageProvider} from "./browser-storage";
import {HTTPError} from "./transport";

const captured = vi.hoisted(() => ({open: undefined as undefined | ((message: {id: string; channel_id: string}) => Promise<boolean | undefined>),
  regarding: undefined as undefined | ((id: string) => Promise<boolean | undefined>), forYou: undefined as undefined | (() => void)}));
vi.mock("./search", async original => ({...await original<object>(), SearchPanel: (props: {open: typeof captured.open}) => { captured.open = props.open; return null; }}));
vi.mock("./message-row", async original => ({...await original<object>(), MessageRow: (props: {onOpenRegarding?: typeof captured.regarding}) => { captured.regarding = props.onOpenRegarding; return null; }}));
vi.mock("./ui", async original => {
  const actual = await original<Record<string, any>>();
  return {...actual, Button: (props: any) => { if (props.children === "For you") captured.forYou = props.onClick; return <actual.Button {...props} />; }};
});
import {App, ReadReceipts} from "./app";

const now = "2026-11-01T00:00:00Z";
const mail: Message = {id: "msg_mail", accepted_sequence: 1, sender_member_id: "mem_system", sender_label: "Teamup", channel_id: "chn_mail", recipient_member_ids: ["owner"],
  priority: "normal", content: {format: "text/plain", text: "Read the original"}, created_at: now, regarding_message_id: "msg_original",
  read_state: [{member_id: "owner", owes_reply: true, seen_at: null, reply_state: null, replied_at: null}]};
const channel = (id: string, name: string, kind: "room" | "private_mail" = "room") => ({kind, id, name, global: false, status: "active", revision: 1, created_at: now, updated_at: now});

function mount(message: (id: string) => Promise<Message | undefined>) {
  const state = {connection: "connected", selectedChannelID: "chn_mail", hasMore: false, loadingOlder: false, messages: [mail], snapshot: {
    project: {project_id: "prj_test"}, through_sequence: 1, members: [], channels: [channel("chn_mail", "mail_owner", "private_mail"), channel("chn_original", "original")],
    cohorts: [], instructions: [], room_instructions: {room_id: "room", text: "", revision: 0, author_role: null, author_member_id: null, updated_at: null},
    caller: {role: "operator", member_id: "owner"}, live: {members: [], runtime: {state: "ready"}}}} as unknown as RoomView;
  const selectChannel = vi.fn(async (id: string) => { state.selectedChannelID = id; });
  const controller = {current: () => state, subscribe: () => () => {}, runtime: {current: () => ({}), subscribe: () => () => {}, watchUpdates: () => () => {}},
    sidebarOrder: {current: () => ({revision: 1, channels: [], members: []}), busy: () => false, notice: () => undefined, announcement: () => undefined, subscribe: () => () => {}},
    configSettings: {current: () => ({problems: [], reloadVersion: 0}), subscribe: () => () => {}, load: async () => undefined},
    workers: {current: () => ({hosts: [], hostsLoaded: true, commands: {}, latest: {}, openCommands: [], results: {}, commandHints: {}}), subscribe: () => () => {}},
    message: vi.fn(message), selectChannel, clearUnreadEntry: vi.fn(), loadThrough: vi.fn(async () => false),
    // The read-around reads the message first and enters its channel only when it exists.
    openAround: vi.fn(async (id: string) => { const found = await message(id); if (!found) return false; await selectChannel(found.channel_id); return true; })} as unknown as RoomController;
  const store = new BrowserPreferenceStore({projectID: "prj_test", publicPrefix: "/test/"}, () => ({getItem: () => null, setItem: () => {}} as unknown as Storage));
  renderToStaticMarkup(<BrowserStorageProvider store={store}><App controller={controller} /></BrowserStorageProvider>);
  return {state, selectChannel, controller};
}

describe("W5-4 the open method reads before it switches channel", () => {
  it("a cross-channel open that answers 404 changes neither channel nor view and returns false", async () => {
    const {selectChannel, state} = mount(async () => undefined);
    expect(captured.open).toBeTypeOf("function");
    await expect(captured.open!({id: "msg_gone", channel_id: "chn_original"})).resolves.toBe(false);
    expect(selectChannel).not.toHaveBeenCalled();
    expect(state.selectedChannelID).toBe("chn_mail");
  });
  it("any other failure of that read throws to the view and still leaves the channel alone", async () => {
    const {selectChannel} = mount(async () => { throw new HTTPError(503, {error: {code: "unavailable", message: "x"}}); });
    await expect(captured.open!({id: "msg_x", channel_id: "chn_original"})).rejects.toBeInstanceOf(HTTPError);
    expect(selectChannel).not.toHaveBeenCalled();
  });
  it("a readable cross-channel message selects its channel only after the read", async () => {
    const order: string[] = [];
    const {selectChannel} = mount(async id => { order.push("read"); return {...mail, id, channel_id: "chn_original", sender_label: undefined}; });
    selectChannel.mockImplementation(async () => { order.push("select"); });
    await captured.open!({id: "msg_here", channel_id: "chn_original"}).catch(() => undefined);
    expect(order.slice(0, 2)).toEqual(["read", "select"]);
  });
  it("a same-channel open does not read the message first", async () => {
    const {controller} = mount(async () => undefined);
    await captured.open!({id: "msg_mail", channel_id: "chn_mail"}).catch(() => undefined);
    expect(controller.message).not.toHaveBeenCalled();
  });
});

describe("W5-5 a delayed original read respects a newer navigation", () => {
  it("does not select the original's channel after For you was opened meanwhile", async () => {
    let resolve!: (message: Message) => void;
    const pending = new Promise<Message>(finish => { resolve = finish; });
    const {selectChannel} = mount(() => pending);
    expect(captured.regarding).toBeTypeOf("function"); expect(captured.forYou).toBeTypeOf("function");
    vi.stubGlobal("requestAnimationFrame", () => 1);
    try {
      const older = captured.regarding!("msg_original");
      captured.forYou!();
      resolve({...mail, id: "msg_original", sender_label: undefined, channel_id: "chn_original"});
      await expect(older).resolves.toBeUndefined();
      expect(selectChannel).not.toHaveBeenCalled();
    } finally { vi.unstubAllGlobals(); }
  });
});

describe("W5-1 an unanswered lookup keeps the room's overdue state", () => {
  const value = (reply_state: "reminded" | "notified"): Message => ({...mail, sender_label: undefined, sender_member_id: "owner", recipient_member_ids: ["missing_agent"],
    read_state: [{member_id: "missing_agent", owes_reply: true, seen_at: null, reply_state, replied_at: null}]});
  it.each(["reminded", "notified"] as const)("reads Sent · 1 overdue for %s when the lookup finished without an answer", reply_state => {
    expect(renderToStaticMarkup(<ReadReceipts message={value(reply_state)} memberByID={new Map()} lookupPending={() => false} />)).toContain('aria-label="Sent · 1 overdue; show who"');
  });
  it("still excludes a known person and the sender", () => {
    const person = new Map([["missing_agent", {display_name: "Pat", membership: "active", kind: "human"} as Member]]);
    expect(renderToStaticMarkup(<ReadReceipts message={value("reminded")} memberByID={person} />)).toContain('aria-label="Sent; show who"');
    expect(renderToStaticMarkup(<ReadReceipts message={{...value("reminded"), sender_member_id: "missing_agent"}} memberByID={new Map()} lookupPending={() => false} />)).toContain('aria-label="Sent; show who"');
  });
});
