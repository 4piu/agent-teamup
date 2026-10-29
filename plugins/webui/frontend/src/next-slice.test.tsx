// @vitest-environment jsdom
import {act} from "react";
import {createRoot, type Root} from "react-dom/client";
import {renderToStaticMarkup} from "react-dom/server";
import {afterEach, beforeEach, describe, expect, it, vi} from "vitest";
import {ProjectStore} from "./project";
import {ProjectRenameAction} from "./project-name";
import {adminBodies} from "./admin";
import {MemberDetailsForm} from "./admin-ui";
import {App} from "./app";
import {RoomController, type RoomTransport, type RoomView} from "./state";
import {HTTPError} from "./transport";
import {BrowserPreferenceStore, BrowserStorageProvider} from "./browser-storage";
import type {ConfigDocument, Member, RoomSnapshot} from "./types";

const config = (name: string | null, revision = "opaque-a"): ConfigDocument => ({revision, templates: {}, plugins: {}, entries: [{key: "display_name", running: name, saved: "Not running"} as ConfigDocument["entries"][number]]});
function transport(answer: () => Promise<unknown> = async () => config("Apollo")) {
  const fetchJSON = vi.fn(async (_path: string, _init?: RequestInit) => answer());
  return {fetchJSON, eventSource: vi.fn(), now: () => 0, setTimer: vi.fn(), clearTimer: vi.fn()} as unknown as RoomTransport & {fetchJSON: typeof fetchJSON};
}
const member = (extra: Partial<Member> = {}): Member => ({id: "member", kind: "human", display_name: "Ada", description: "Original", avatar_seed: "kept-seed", revision: 3, membership: "active", presence: "online", activity: null, runtime: null, delivery_paused: false, control_mode: null, authority_epoch: 1, created_at: "2026-10-29T00:00:00Z", updated_at: "2026-10-29T00:00:00Z", last_online_at: null, ...extra});

describe("R-8 canonical read-only project name", () => {
  it("reads only running display_name through GET config and exposes no save", async () => {
    const wire = transport(); const store = new ProjectStore(wire);
    await store.load();
    expect(wire.fetchJSON).toHaveBeenCalledExactlyOnceWith("/api/v1/config");
    expect(store.current()).toEqual({displayName: "Apollo"});
    expect("save" in store).toBe(false);
    const html = renderToStaticMarkup(<ProjectRenameAction store={store} />);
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
    expect(store.loadError()).toBeTruthy();
    expect(wire.fetchJSON.mock.calls.every(([path]) => path === "/api/v1/config")).toBe(true);
  });
});

describe("R-41 actual room composer presentation", () => {
  beforeEach(() => vi.stubGlobal("matchMedia", vi.fn(() => ({matches: false, addEventListener() {}, removeEventListener() {}}))));
  afterEach(() => vi.unstubAllGlobals());
  const render = (connection: RoomView["connection"], blocked?: RoomView["blocked"]) => {
    const controller = new RoomController(transport());
    const snapshot = {project: {project_id: "project"}, through_sequence: 0, members: [member()], channels: [{id: "channel", name: "global", description: "", global: true, status: "active", revision: 1}], instructions: [], cohorts: [], room_instructions: {room_id: "room", text: "", revision: 1}, caller: {role: "operator", member_id: "member"}} as unknown as RoomSnapshot;
    Object.assign(controller, {state: {connection, blocked, snapshot, selectedChannelID: "channel", messages: [], hasMore: false, loadingOlder: false}});
    const preferences = new BrowserPreferenceStore({projectID: "project", publicPrefix: "/test/"});
    return renderToStaticMarkup(<BrowserStorageProvider store={preferences}><App controller={controller} /></BrowserStorageProvider>);
  };
  it("keeps the reconnecting textbox editable and shows the exact send explanation", () => {
    const html = render("reconnecting");
    expect(html).toContain("Not connected. Your message will be ready to send when the connection is back.");
    expect(html).toMatch(/<textarea[^>]*aria-label="Message"[^>]*>/);
    expect(html).not.toMatch(/<textarea[^>]*(?:readOnly|disabled)=""/);
  });
  it.each(["teamup_updated", "replaced", "room_too_old"] as const)("makes the terminal %s textbox readonly", code => {
    const html = render("disconnected", code);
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
    await act(async () => root!.render(<MemberDetailsForm member={value} controller={{updateMember: update} as unknown as RoomController} onDone={done} />));
    return done;
  };
  const choose = async () => { const radio = host.querySelectorAll<HTMLInputElement>('input[type="radio"]')[2]; await act(async () => radio.click()); return radio; };
  const submit = async () => { await act(async () => host.querySelector("form")!.dispatchEvent(new Event("submit", {bubbles: true, cancelable: true}))); };
  it("includes the avatar in the same revision body as metadata", () => {
    expect(adminBodies.member(member(), "Renamed", "Description", "new-seed")).toEqual({expected_revision: 3, display_name: "Renamed", description: "Description", avatar_seed: "new-seed"});
  });
  it("uses one member PATCH for a chosen picture and closes only on success", async () => {
    const update = vi.fn(async () => {}); const done = await mount(member(), update);
    await choose(); await submit();
    expect(update).toHaveBeenCalledTimes(1);
    expect(update.mock.calls[0]).toEqual(["member", {expected_revision: 3, display_name: "Ada", description: "Original", avatar_seed: expect.any(String)}]);
    expect(done).toHaveBeenCalledTimes(1);
  });
  it("requires member review for an avatar-only draft after a newer revision", async () => {
    const update = vi.fn(async () => {}); await mount(member(), update); const selected = await choose();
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
    const update = vi.fn(async () => { throw new HTTPError(409, {error: {code: "revision_conflict"}}); }); const done = await mount(member(), update);
    const selected = await choose(); await submit(); await mount(member({revision: 4, display_name: "Other name"}), update, done);
    expect(done).not.toHaveBeenCalled(); expect(selected.checked).toBe(true);
    expect(host.textContent).toContain("Someone changed this member while you were editing. Current name: Other name; current description: Original. Your draft is kept.");
    expect(host.querySelector<HTMLButtonElement>('button[type="submit"]')!.disabled).toBe(true);
  });
});
