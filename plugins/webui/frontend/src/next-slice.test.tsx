// @vitest-environment jsdom
const emptyRoom = {};
import {act} from "react";
import {createRoot, type Root} from "react-dom/client";
import {renderToStaticMarkup} from "react-dom/server";
import {afterEach, beforeEach, describe, expect, it, vi} from "vitest";
import {ProjectStore} from "./project";
import {ProjectNameSettings} from "./project-name";
import {adminBodies} from "./admin";
import {MemberDetailsForm} from "./admin-ui";
import {App} from "./app";
import {RoomController, type RoomTransport} from "./state";
import {HTTPError} from "./transport";
import {serverText} from "./failure";
import {BrowserPreferenceStore, BrowserStorageProvider} from "./browser-storage";
import type {ConfigDocument, Member, RoomSnapshot, RoomView} from "./types";

const config = (name: string | null, revision = "opaque-a"): ConfigDocument => ({revision, templates: {}, plugins: {}, entries: [{key: "display_name", running: name, saved: "Not running"} as ConfigDocument["entries"][number]]});
function transport(answer: () => Promise<unknown> = async () => config("Apollo")) {
  const fetchJSON = vi.fn(async (_path: string, _init?: RequestInit) => answer());
  return {fetchJSON, eventSource: vi.fn(), now: () => 0, setTimer: vi.fn(), clearTimer: vi.fn()} as unknown as RoomTransport & {fetchJSON: typeof fetchJSON};
}
const member = (extra: Partial<Member> = {}): Member => ({id: "member", kind: "human", display_name: "Ada", description: "Original", avatar_seed: "kept-seed", revision: 3, membership: "active", presence: "online", activity: null, runtime: null, mail_paused:false,worker:null, control_mode: null, authority_epoch: 1, created_at: "2026-10-29T00:00:00Z", updated_at: "2026-10-29T00:00:00Z", last_online_at: null, ...extra});

describe("R-8 canonical read-only project name", () => {
  it("reads only running display_name through GET config and exposes no save", async () => {
    const wire = transport(); const store = new ProjectStore(wire);
    await store.load();
    expect(wire.fetchJSON).toHaveBeenCalledExactlyOnceWith("/api/v1/config");
    expect(store.current()).toEqual({displayName: "Apollo"});
    expect("save" in store).toBe(false);
    const html = renderToStaticMarkup(<ProjectNameSettings store={store} />);
    expect(html).toContain("Apollo");
    expect(html).toContain("Change it with: teamup config set display_name &lt;name&gt;");
    expect(html).not.toContain("<input");
    expect(html).not.toContain(">Save<");
  });
  it("keeps a newer completed read when an older read finishes later", async () => {
    let resolve!: (value: unknown) => void;
    const wire = transport(() => new Promise(done => { resolve = done; }));
    const store = new ProjectStore(wire); const older = store.load();
    wire.fetchJSON.mockImplementationOnce(async () => config("New name", "a-not-an-ordered-number"));
    await store.load(); resolve(config("Old name", "z-not-an-ordered-number")); await older;
    expect(store.current()).toEqual({displayName: "New name"});
  });
  it("supports canonical null and surfaces a read failure without predecessor reads", async () => {
    const wire = transport(async () => config(null)); const store = new ProjectStore(wire);
    await store.load(); expect(store.current()).toEqual({displayName: null});
    wire.fetchJSON.mockRejectedValueOnce(new HTTPError(500, {})); await store.load();
    expect(store.loadError()).toBe(serverText);
    expect(wire.fetchJSON.mock.calls.every(([path]) => path === "/api/v1/config")).toBe(true);
  });
  it.each([null, "Earlier name"])("R-8 read-error ruling: shows only failure and Retry after prior name %s, then recovers", async previousName => {
    const wire = transport(async () => config("Recovered name"));
    const store = new ProjectStore(wire);
    if (previousName !== null) {
      wire.fetchJSON.mockResolvedValueOnce(config(previousName)); await store.load();
    }
    const old = (globalThis as {IS_REACT_ACT_ENVIRONMENT?: boolean}).IS_REACT_ACT_ENVIRONMENT;
    (globalThis as {IS_REACT_ACT_ENVIRONMENT?: boolean}).IS_REACT_ACT_ENVIRONMENT = true;
    const host = document.createElement("div"); document.body.append(host); const root = createRoot(host);
    try {
      await act(async () => root.render(<ProjectNameSettings store={store} />));
      if (previousName !== null) expect(host.querySelector(".project-name-value")?.textContent).toBe(previousName);
      wire.fetchJSON.mockRejectedValueOnce(new HTTPError(500, {error: {code: "internal", message: "Config read failed"}}));
      await act(async () => store.load());
      expect(host.querySelector('[role="alert"]')?.textContent).toBe(`${serverText}Retry`);
      expect(host.querySelector(".project-name-value")).toBeNull();
      expect(host.textContent).not.toContain("Teamup");
      expect(host.textContent).not.toContain("Earlier name");
      expect(host.textContent).not.toContain("Change it with:");
      expect(host.textContent).not.toContain("Config read failed");
      const retry = [...host.querySelectorAll("button")].find(button => button.textContent === "Retry")!;
      await act(async () => retry.click());
      expect(host.querySelector(".project-name-value")?.textContent).toBe("Recovered name");
      expect(host.querySelector('[role="alert"]')).toBeNull();
      expect(host.textContent).toContain("Change it with: teamup config set display_name <name>");
    } finally {
      await act(async () => root.unmount()); host.remove();
      if (old === undefined) delete (globalThis as {IS_REACT_ACT_ENVIRONMENT?: boolean}).IS_REACT_ACT_ENVIRONMENT;
      else (globalThis as {IS_REACT_ACT_ENVIRONMENT?: boolean}).IS_REACT_ACT_ENVIRONMENT = old;
    }
  });
  it("R-8 Retry refreshes only config, clears the error and shows the recovered name", async () => {
    const wire = transport(async () => config("Recovered name")); wire.fetchJSON.mockRejectedValueOnce(new HTTPError(500, {}));
    const store = new ProjectStore(wire); await store.load();
    const old = (globalThis as {IS_REACT_ACT_ENVIRONMENT?: boolean}).IS_REACT_ACT_ENVIRONMENT;
    (globalThis as {IS_REACT_ACT_ENVIRONMENT?: boolean}).IS_REACT_ACT_ENVIRONMENT = true;
    const host = document.createElement("div"); document.body.append(host); const root = createRoot(host);
    try {
      await act(async () => root.render(<ProjectNameSettings store={store} />));
      const retry = [...host.querySelectorAll("button")].find(button => button.textContent === "Retry")!;
      expect(retry).toBeTruthy(); await act(async () => retry.click());
      expect(host.textContent).toContain("Recovered name"); expect(host.querySelector('[role="alert"]')).toBeNull();
      expect(wire.fetchJSON.mock.calls.map(([path]) => path)).toEqual(["/api/v1/config", "/api/v1/config"]);
      expect(host.querySelector("input")).toBeNull();
    } finally {
      await act(async () => root.unmount()); host.remove();
      if (old === undefined) delete (globalThis as {IS_REACT_ACT_ENVIRONMENT?: boolean}).IS_REACT_ACT_ENVIRONMENT;
      else (globalThis as {IS_REACT_ACT_ENVIRONMENT?: boolean}).IS_REACT_ACT_ENVIRONMENT = old;
    }
  });
});

describe("R-41 actual room composer presentation", () => {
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
    expect(html).toMatch(/<textarea[^>]*aria-label="Message"[^>]*>/);
    expect(html).not.toMatch(/<textarea[^>]*(?:readOnly|disabled)=""/);
  });
  it.each(["teamup_updated", "replaced", "room_too_old"] as const)("makes the terminal %s textbox readonly", code => {
    const html = render("terminal", code);
    expect(html).toMatch(/<textarea[^>]*readOnly=""/);
    expect(html).toContain("Reload");
  });
});

describe("R-10 member details transaction", () => {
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
    expect(adminBodies.member(member(), "Renamed", "Description", "new-seed")).toEqual({expected_revision: 3, display_name: "Renamed", description: "Description", avatar_seed: "new-seed"});
  });
  it("uses one member PATCH for a chosen picture and closes only on success", async () => {
    const update = vi.fn(async (_id: string, _body: unknown) => {}); const done = await mount(member(), update);
    await choose(); await submit();
    expect(update).toHaveBeenCalledTimes(1);
    expect(update.mock.calls[0]).toEqual(["member", {expected_revision: 3, avatar_seed: expect.any(String)}]);
    expect(done).toHaveBeenCalledTimes(1);
  });
  it("commits all three edited fields together with one expected revision", async () => {
    const update = vi.fn(async (_id: string, _body: unknown) => {}); await mount(member(), update);
    await fill(0, "New name"); await fill(1, "New description"); await choose(); await submit();
    expect(update.mock.calls).toEqual([["member", {expected_revision: 3, display_name: "New name", description: "New description", avatar_seed: expect.any(String)}]]);
  });
  it("clears the canonical avatar using an empty string", async () => {
    const update = vi.fn(async (_id: string, _body: unknown) => {}); await mount(member(), update);
    await act(async () => host.querySelector<HTMLInputElement>('input[type="radio"]')!.click()); await submit();
    expect(update.mock.calls[0]?.[1]).toMatchObject({expected_revision: 3, avatar_seed: ""});
  });
  it("distinguishes a chosen member-ID seed from the null default", async () => {
    const update = vi.fn(async (_id: string, _body: unknown) => {}); await mount(member({avatar_seed: "member"}), update);
    const defaultChoice = host.querySelector<HTMLInputElement>('input[type="radio"]')!;
    expect(defaultChoice.checked).toBe(false);
    await act(async () => defaultChoice.click()); await submit();
    expect(update.mock.calls[0]?.[1]).toMatchObject({avatar_seed: ""});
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

describe("R-41 room composer event guards and retained draft", () => {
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
    const text = host.querySelector<HTMLTextAreaElement>('textarea[aria-label="Message"]')!;
    const fill = async (value: string) => { await act(async () => { Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!.call(text, value); text.dispatchEvent(new Event("input", {bubbles: true})); }); };
    await fill("Kept draft");
    const form = text.closest("form")!; const submit = form.querySelector<HTMLButtonElement>('button[aria-label="Send message"]')!;
    expect(submit.disabled).toBe(false);
    await publish({connection: "lost"});
    expect(submit.disabled).toBe(true); expect(text.readOnly).toBe(false);
    await fill("Edited during loss");
    await act(async () => { text.dispatchEvent(new KeyboardEvent("keydown", {key: "Enter", ctrlKey: true, bubbles: true, cancelable: true})); form.dispatchEvent(new Event("submit", {bubbles: true, cancelable: true})); });
    expect(send).not.toHaveBeenCalled(); expect(text.value).toBe("Edited during loss");
    await publish({connection: "connected"});
    expect(submit.disabled).toBe(false); expect(text.value).toBe("Edited during loss"); expect(send).not.toHaveBeenCalled();
    await publish({connection: "terminal", blocked: "replaced"});
    expect(text.readOnly).toBe(true); expect(text.disabled).toBe(false);
    await act(async () => text.dispatchEvent(new KeyboardEvent("keydown", {key: "Enter", shiftKey: true, bubbles: true, cancelable: true})));
    expect(text.value).toBe("Edited during loss");
    expect([...form.querySelectorAll("button")].filter(button => !button.disabled)).toEqual([]);
    expect(send).not.toHaveBeenCalled();
  });
});
