// @vitest-environment jsdom
const emptyRoom = {};
import {composerBox, composerText, fillComposer} from "./composer-test-support";
import {act} from "react";
import {createRoot, type Root} from "react-dom/client";
import {renderToStaticMarkup} from "react-dom/server";
import {afterEach, beforeEach, describe, expect, it, vi} from "vitest";
import {ProjectStore} from "./project";
import {adminBodies} from "./admin";
import {MemberDetailsForm} from "./admin-ui";
import {App} from "./app";
import {RoomController, type RoomTransport} from "./state";
import {HTTPError} from "./transport";
import {BrowserPreferenceStore, BrowserStorageProvider} from "./browser-storage";
import type {ConfigDocument, Member, RoomSnapshot, RoomView} from "./types";

const config = (name: string | null, revision = "opaque-a"): ConfigDocument => ({revision, templates: {}, plugins: {}, entries: [{key: "display_name", running: name, saved: "Not running"} as ConfigDocument["entries"][number]]});
function transport(answer: () => Promise<unknown> = async () => config("Apollo")) {
  const fetchJSON = vi.fn(async (_path: string, _init?: RequestInit) => answer());
  return {fetchJSON, eventSource: vi.fn(), now: () => 0, later: vi.fn(() => 1), cancelLater: vi.fn()} as unknown as RoomTransport & {fetchJSON: typeof fetchJSON};
}
const member = (extra: Partial<Member> = {}): Member => ({id: "member", kind: "human", display_name: "Ada", description: "Original", avatar_seed: "kept-seed", avatar_family: "thumbs", revision: 3, membership: "active", presence: "online", activity: null, runtime: null, mail_paused:false,worker:null, control_mode: null, authority_epoch: 1, created_at: "2026-10-29T00:00:00Z", updated_at: "2026-10-29T00:00:00Z", last_online_at: null, ...extra});

describe("canonical read-only project name", () => {
  it("takes only running display_name from the page's one configuration document and exposes no save and no read", () => {
    const store = new ProjectStore();
    store.accept(config("Apollo"));
    expect(store.current()).toEqual({displayName: "Apollo"});
    expect("save" in store).toBe(false);
    expect("load" in store).toBe(false);
  });
  it("supports canonical null; a document without a valid running name keeps the last name", () => {
    const store = new ProjectStore();
    store.accept(config(null)); expect(store.current()).toEqual({displayName: null});
    store.accept(config("Apollo"));
    store.accept({...config("Apollo"), entries: [{key: "display_name", running: 5} as ConfigDocument["entries"][number]]});
    store.accept({...config("Apollo"), entries: null as never});
    expect(store.current()).toEqual({displayName: "Apollo"});
  });
  it("tells its subscribers when the name changes", () => {
    const store = new ProjectStore(); const seen = vi.fn(); store.subscribe(seen);
    store.accept(config("One")); store.accept(config("Two"));
    expect(seen).toHaveBeenCalledTimes(2);
  });
});

describe("actual room composer presentation", () => {
  beforeEach(() => vi.stubGlobal("matchMedia", vi.fn(() => ({matches: false, addEventListener() {}, removeEventListener() {}}))));
  afterEach(() => vi.unstubAllGlobals());
  const render = (connection: RoomView["connection"], blocked?: RoomView["blocked"]) => {
    const controller = new RoomController(transport());
    const snapshot = {project: {project_id: "project"}, through_sequence: 0, members: [member()], channels: [{kind: "room", id: "channel", name: "global", description: "", global: true, status: "active", revision: 1}], instructions: [], cohorts: [], room_instructions: {room_id: "room", text: "", revision: 1}, caller: {role: "operator", member_id: "member"}} as unknown as RoomSnapshot;
    Object.assign(controller, {state: {connection, blocked, snapshot, selectedChannelID: "channel", messages: [], hasMore: false, loadingOlder: false}});
    const preferences = new BrowserPreferenceStore({projectID: "project", publicPrefix: "/test/"});
    return renderToStaticMarkup(<BrowserStorageProvider store={preferences}><App controller={controller} /></BrowserStorageProvider>);
  };
  it("keeps the reconnecting textbox editable and shows the exact send explanation", () => {
    const html = render("lost");
    expect(html).toContain("Not connected. Your message will be ready to send when the connection is back.");
    const box = /<div[^>]*id="composer-text"[^>]*>/.exec(html)?.[0] ?? "";
    expect(box).toMatch(/role="textbox"/);
    expect(box).toMatch(/aria-label="Message"/);
    expect(box).toMatch(/contentEditable="true"/i);
    expect(box).not.toMatch(/aria-readonly|aria-disabled/);
  });
  it.each(["teamup_updated", "replaced", "room_too_old"] as const)("makes the terminal %s textbox readonly", code => {
    const html = render("terminal", code);
    const box = /<div[^>]*id="composer-text"[^>]*>/.exec(html)?.[0] ?? "";
    expect(box).toMatch(/aria-readonly="true"/);
    expect(box).toMatch(/contentEditable="false"/i);
    expect(html).toContain("Reload");
  });
});

describe("member details transaction", () => {
  let root: Root | undefined; let host: HTMLDivElement;
  beforeEach(() => { (globalThis as {IS_REACT_ACT_ENVIRONMENT?: boolean}).IS_REACT_ACT_ENVIRONMENT = true; host = document.createElement("div"); document.body.append(host); });
  afterEach(async () => { if (root) await act(async () => root!.unmount()); root = undefined; host.remove(); delete (globalThis as {IS_REACT_ACT_ENVIRONMENT?: boolean}).IS_REACT_ACT_ENVIRONMENT; });
  const mount = async (value: Member, update: ReturnType<typeof vi.fn>, done = vi.fn()) => {
    root ??= createRoot(host);
    await act(async () => root!.render(<MemberDetailsForm member={value} controller={{subscribe: () => () => {}, current: () => emptyRoom, updateMember: update} as unknown as RoomController} onDone={done} />));
    return done;
  };
  const choose = async () => { const radio = host.querySelectorAll<HTMLInputElement>('input[type="radio"]')[2]; await act(async () => radio.click()); return radio; };
  const fill = async (index: number, value: string) => {
    const input = host.querySelectorAll<HTMLInputElement>('input:not([type="radio"])')[index];
    await act(async () => { Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(input, value); input.dispatchEvent(new Event("input", {bubbles: true})); });
  };
  const submit = async () => { await act(async () => host.querySelector("form")!.dispatchEvent(new Event("submit", {bubbles: true, cancelable: true}))); };
  it("includes the avatar in the same revision body as metadata", () => {
    expect(adminBodies.member(member(), "Renamed", "Description", "new-seed", "pixel")).toEqual({expected_revision: 3, display_name: "Renamed", description: "Description", avatar_seed: "new-seed", avatar_family: "pixel"});
  });
  it("uses one member PATCH for a chosen picture and closes only on success", async () => {
    const update = vi.fn(async (_id: string, _body: unknown) => {}); const done = await mount(member(), update);
    const tab = [...host.querySelectorAll<HTMLButtonElement>('[role="tab"]')].find(button => button.textContent === "Pixel art")!;
    await act(async () => tab.click());
    expect(update).not.toHaveBeenCalled();
    await choose(); await submit();
    expect(update).toHaveBeenCalledTimes(1);
    expect(update.mock.calls[0]).toEqual(["member", {expected_revision: 3, avatar_seed: expect.any(String), avatar_family: "pixel"}]);
    expect(done).toHaveBeenCalledTimes(1);
  });
  it("switches tabs without changing the draft or saving a picture", async () => {
    const update = vi.fn();
    await mount(member(), update);
    const tab = [...host.querySelectorAll<HTMLButtonElement>('[role="tab"]')].find(button => button.textContent === "Pixel art")!;
    await act(async () => tab.click());
    expect(tab.getAttribute("aria-selected")).toBe("true");
    await submit();
    expect(update).not.toHaveBeenCalled();
  });
  it("shows the default robot once when the stored picture draws the default", async () => {
    await mount(member({kind: "agent", avatar_family: "robots", avatar_seed: null}), vi.fn());
    const row = host.querySelector(".picture-options")!;
    expect(row.querySelectorAll('input[type="radio"]')).toHaveLength(7);
    expect(row.querySelector<HTMLInputElement>('input[type="radio"]')?.checked).toBe(true);
    expect(row.textContent).not.toContain("Current picture");
    const urls = [...row.querySelectorAll<HTMLImageElement>("img")].map(image => image.src);
    expect(new Set(urls).size).toBe(7);
  });
  it("commits all three edited fields together with one expected revision", async () => {
    const update = vi.fn(async (_id: string, _body: unknown) => {}); await mount(member(), update);
    await fill(0, "New name"); await fill(1, "New description"); await choose(); await submit();
    expect(update.mock.calls).toEqual([["member", {expected_revision: 3, display_name: "New name", description: "New description", avatar_seed: expect.any(String), avatar_family: "thumbs"}]]);
  });
  it("clears the canonical avatar using an empty string", async () => {
    const update = vi.fn(async (_id: string, _body: unknown) => {}); await mount(member(), update);
    await act(async () => host.querySelector<HTMLInputElement>('input[type="radio"]')!.click()); await submit();
    expect(update.mock.calls[0]?.[1]).toMatchObject({expected_revision: 3, avatar_seed: "", avatar_family: ""});
  });
  it("shows no active tab for an unknown stored family", async () => {
    const update = vi.fn();
    await mount(member({avatar_family: "retired"}), update);
    expect(host.textContent).toContain("This picture style is no longer offered. Choose another.");
    expect(host.querySelectorAll('[role="tab"][aria-selected="true"]')).toHaveLength(0);
    expect(host.querySelector(".picture-options")?.textContent).toBe("Default picture");
    expect(host.textContent).not.toContain("More pictures");
    await submit();
    expect(update).not.toHaveBeenCalled();
  });
  it("distinguishes a chosen member-ID seed from the null default", async () => {
    const update = vi.fn(async (_id: string, _body: unknown) => {}); await mount(member({avatar_seed: "member"}), update);
    const defaultChoice = host.querySelector<HTMLInputElement>('input[type="radio"]')!;
    expect(defaultChoice.checked).toBe(false);
    await act(async () => defaultChoice.click()); await submit();
    expect(update.mock.calls[0]?.[1]).toMatchObject({avatar_seed: "", avatar_family: ""});
  });
  it("closes an untouched dialog without undoing a newer canonical avatar", async () => {
    const update = vi.fn(async (_id: string, _body: unknown) => {}); const done = await mount(member(), update);
    await mount(member({revision: 4, avatar_seed: "another-tab"}), update, done); await submit();
    expect(update).not.toHaveBeenCalled(); expect(done).toHaveBeenCalledTimes(1);
  });
  it("requires member review for an avatar-only draft after a newer revision", async () => {
    const update = vi.fn(async (_id: string, _body: unknown) => {}); await mount(member(), update); const selected = await choose();
    await mount(member({revision: 4, description: "Other description", avatar_seed: "other-seed"}), update);
    expect(host.querySelector<HTMLButtonElement>('button[type="submit"]')!.disabled).toBe(true);
    expect(selected.checked).toBe(true);
    expect(host.textContent).toContain("Someone changed this member while you were editing.");
    const review = [...host.querySelectorAll("button")].find(button => button.textContent === "Keep my draft over the current values")!;
    await act(async () => review.click()); await submit();
    expect(update.mock.calls[0]?.[1]).toMatchObject({expected_revision: 4, avatar_seed: expect.any(String)});
    expect(host.textContent).not.toContain("Someone changed this picture");
  });
  it("keeps the selected picture and open form on a genuine revision conflict", async () => {
    const update = vi.fn(async (_id: string, _body: unknown) => { throw new HTTPError(409, {error: {code: "revision_conflict"}}); }); const done = await mount(member(), update);
    await fill(0, "Kept name"); await fill(1, "Kept description");
    const selected = await choose(); await submit(); await mount(member({revision: 4, display_name: "Other name"}), update, done);
    expect(done).not.toHaveBeenCalled(); expect(selected.checked).toBe(true);
    expect([...host.querySelectorAll<HTMLInputElement>('input:not([type="radio"])')].map(input => input.value)).toEqual(["Kept name", "Kept description"]);
    expect(host.textContent).toContain("Someone changed this member while you were editing. Current name: Other name; current description: Original. Your draft is kept.");
    expect(host.querySelector<HTMLButtonElement>('button[type="submit"]')!.disabled).toBe(true);
  });
});

describe("room composer event guards and retained draft", () => {
  let root: Root | undefined;
  let host: HTMLDivElement;
  beforeEach(() => {
    (globalThis as {IS_REACT_ACT_ENVIRONMENT?: boolean}).IS_REACT_ACT_ENVIRONMENT = true;
    vi.stubGlobal("matchMedia", vi.fn(() => ({matches: false, addEventListener() {}, removeEventListener() {}})));
    vi.stubGlobal("ResizeObserver", class {observe() {} unobserve() {} disconnect() {}});
    vi.stubGlobal("requestAnimationFrame", vi.fn(() => 0)); vi.stubGlobal("cancelAnimationFrame", vi.fn());
    host = document.createElement("div"); document.body.append(host);
  });
  afterEach(async () => { if (root) await act(async () => root!.unmount()); root = undefined; host.remove(); vi.unstubAllGlobals(); delete (globalThis as {IS_REACT_ACT_ENVIRONMENT?: boolean}).IS_REACT_ACT_ENVIRONMENT; });
  it("blocks all send paths during loss and programmatic edits after terminal refusal", async () => {
    const wire = transport();
    wire.fetchJSON.mockImplementation(async path => path === "/sidebar-order" ? {revision: 0, channels: [], members: []} : {...config("Apollo"), entries: [...config("Apollo").entries, {key: "max_attachment_bytes", running: 4096}, {key: "max_message_bytes", running: 8192}, {key: "max_message_attachments", running: 3}]});
    const controller = new RoomController(wire);
    const snapshot = {project: {project_id: "project"}, through_sequence: 0, members: [member()], channels: [{kind: "room", id: "channel", name: "global", description: "", global: true, status: "active", revision: 1}], instructions: [], cohorts: [], room_instructions: {room_id: "room", text: "", revision: 1}, caller: {role: "operator", member_id: "member"}} as unknown as RoomSnapshot;
    let view: RoomView = {connection: "connected", snapshot, selectedChannelID: "channel", messages: [], hasMore: false, loadingOlder: false};
    const listeners = new Set<(value: RoomView) => void>();
    vi.spyOn(controller, "current").mockImplementation(() => view);
    vi.spyOn(controller, "subscribe").mockImplementation(listener => { listeners.add(listener); listener(view); return () => { listeners.delete(listener); }; });
    const send = vi.spyOn(controller, "submitMessage");
    const publish = async (patch: Partial<RoomView>) => { await act(async () => { view = {...view, ...patch}; for (const listener of listeners) listener(view); }); };
    root = createRoot(host);
    const preferences = new BrowserPreferenceStore({projectID: "r41-unit", publicPrefix: "/test/"});
    await act(async () => root!.render(<BrowserStorageProvider store={preferences}><App controller={controller} /></BrowserStorageProvider>));
    const text = composerBox(host)!;
    const fill = async (value: string) => { await act(async () => { fillComposer(text, value); }); };
    await fill("Kept draft");
    const form = text.closest("form")!; const submit = form.querySelector<HTMLButtonElement>('button[aria-label="Send message"]')!;
    expect(submit.disabled).toBe(false);
    await publish({connection: "lost"});
    expect(submit.disabled).toBe(true); expect(text.hasAttribute("aria-readonly")).toBe(false);
    await fill("Edited during loss");
    await act(async () => { text.dispatchEvent(new KeyboardEvent("keydown", {key: "Enter", ctrlKey: true, bubbles: true, cancelable: true})); form.dispatchEvent(new Event("submit", {bubbles: true, cancelable: true})); });
    expect(send).not.toHaveBeenCalled(); expect(composerText(text)).toBe("Edited during loss");
    await publish({connection: "connected"});
    expect(submit.disabled).toBe(false); expect(composerText(text)).toBe("Edited during loss"); expect(send).not.toHaveBeenCalled();
    await publish({connection: "terminal", blocked: "replaced"});
    expect(text.getAttribute("aria-readonly")).toBe("true"); expect(text.hasAttribute("aria-disabled")).toBe(false);
    await act(async () => text.dispatchEvent(new KeyboardEvent("keydown", {key: "Enter", shiftKey: true, bubbles: true, cancelable: true})));
    expect(composerText(text)).toBe("Edited during loss");
    expect([...form.querySelectorAll("button")].filter(button => !button.disabled)).toEqual([]);
    expect(send).not.toHaveBeenCalled();
  });
});
