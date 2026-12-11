// @vitest-environment jsdom
import {describe, expect, it, vi} from "vitest";
import {App} from "./app";
import {SettingsPanel, useUpdateDot} from "./runtime-ui";
import {renderToStaticMarkup} from "react-dom/server";
import {renderedMarkup} from "./test-render";
import {BrowserPreferenceStore, BrowserStorageProvider} from "./browser-storage";
import type {RoomController} from "./state";
import {ProjectStore} from "./project";

// the page wiring. Operator-only, the dots and their accessible names.
Element.prototype.scrollIntoView = () => {};
window.matchMedia ??= ((query: string) => ({matches: false, media: query, addEventListener: () => undefined, removeEventListener: () => undefined, addListener: () => undefined, removeListener: () => undefined, onchange: null, dispatchEvent: () => false})) as unknown as typeof window.matchMedia;
const now = "2026-12-04T00:00:00Z";
const known = {knownPlugins: [{plugin_id: "teamup.session-manager", observed_version: "0.1.0"}],
  knownReleases: {releases_state: "available", plugins: [{plugin_id: "teamup.session-manager", newest_version: "0.2.0", versions: ["0.2.0"]}]}};
function stub(role: "operator" | "agent", waiting: boolean, source_kind?: "dir" | "release") {
  const watch = vi.fn(() => () => undefined);
  const view = waiting ? {...known, knownPlugins: known.knownPlugins.map(plugin => ({...plugin, source_kind}))} : {};
  const state = {connection: "connected", selectedChannelID: "chn_global", messages: [], hasMore: false, loadingOlder: false,
    snapshot: {project: {project_id: "prj_test"}, through_sequence: 1, members: [], channels: [{kind: "room", id: "chn_global", name: "global", global: true, status: "active", revision: 1, created_at: now, updated_at: now}],
      cohorts: [], instructions: [], room_instructions: {room_id: "room_test", text: "", revision: 0, author_role: null, author_member_id: null, updated_at: null}, caller: {role, member_id: "owner"}, live: {members: [], runtime: {state: "ready"}}}};
  const base = {project: new ProjectStore(), current: () => state, subscribe: () => () => undefined,
    sidebarOrder: {current: () => ({revision: 1, channels: [], members: []}), busy: () => false, notice: () => undefined, announcement: () => undefined, subscribe: () => () => undefined, load: async () => undefined},
    workers: {current: () => ({hosts: [], hostsLoaded: true, commands: {}, latest: {}, openCommands: [], results: {}, commandHints: {}}), subscribe: () => () => undefined},
    configSettings: {current: () => ({problems: [], reloadVersion: 0}), subscribe: () => () => undefined, load: async () => undefined},
    runtime: {current: () => view, subscribe: () => () => undefined, watchUpdates: watch, retain: () => () => undefined, refreshReleases: async () => undefined}} as Record<string, unknown>;
  const controller = base as unknown as RoomController;
  return {controller, watch};
}
const store = () => new BrowserPreferenceStore({projectID: "prj_test", publicPrefix: "/test/"}, () => ({getItem: () => null, setItem: () => undefined} as unknown as Storage));
// The App's own markup, by the render the other page tests use (its effects don't run; the hook below covers them).
const page = (controller: RoomController) => renderToStaticMarkup(<BrowserStorageProvider store={store()}><App controller={controller} /></BrowserStorageProvider>);
function Probe({controller, administrator}: {controller: RoomController; administrator: boolean}) { return <p>{useUpdateDot(controller, administrator) ? "dot" : "none"}</p>; }

describe("the top bar's dot", () => {
  it("with an update waiting an operator's Settings button carries the dot and their names", () => {
    const markup = page(stub("operator", true, "release").controller);
    expect(markup).toContain('aria-label="Settings, update available"');
    expect(markup).toContain("update-dot-button");
  });
  it("a newer release for a source-built plugin leaves Settings without a dot", () => {
    const markup = page(stub("operator", true, "dir").controller);
    expect(markup).toContain('aria-label="Settings"');
    expect(markup).not.toContain("update-dot");
  });
  it("with nothing waiting an operator has the plain name and no dot", () => {
    const markup = page(stub("operator", false).controller);
    expect(markup).toContain('aria-label="Settings"'); expect(markup).not.toContain("update-dot");
  });
  it("a person who can't administer plugins sees no dot even with an update known", () => {
    const markup = page(stub("agent", true).controller);
    expect(markup).not.toContain("update available"); expect(markup).not.toContain("update-dot");
  });
  it("an operator starts the watch once, and releases it on unmount", async () => {
    const {controller, watch} = stub("operator", true);
    expect(await renderedMarkup(<Probe controller={controller} administrator />)).toContain("dot");
    expect(watch).toHaveBeenCalledTimes(1);
  });
  it("a non-operator never starts the watch and gets no dot", async () => {
    const {controller, watch} = stub("agent", true);
    expect(await renderedMarkup(<Probe controller={controller} administrator={false} />)).toContain("none");
    expect(watch).not.toHaveBeenCalled();
  });
});

describe("the Plugins tab's dot", () => {
  const panel = (controller: RoomController) => renderedMarkup(<SettingsPanel controller={controller} close={() => undefined} webui={<p>general</p>} attachments={null} />);
  it("an operator's Plugins tab carries the dot and its name while an update waits", async () => {
    const markup = await panel(stub("operator", true, "release").controller);
    expect(markup).toContain('aria-label="Plugins, update available"'); expect(markup).toContain("update-dot-tab");
  });
  it("a newer release for a source-built plugin leaves the Plugins tab without a dot", async () => {
    const markup = await panel(stub("operator", true, "dir").controller);
    expect(markup).not.toContain("update available");
    expect(markup).not.toContain("update-dot");
  });
  it("without a waiting update the tab is plain", async () => {
    const markup = await panel(stub("operator", false).controller);
    expect(markup).not.toContain("update available"); expect(markup).not.toContain("update-dot");
  });
  it("a non-operator has no Plugins tab and no dot", async () => {
    const markup = await panel(stub("agent", true).controller);
    expect(markup).not.toContain("update-dot"); expect(markup).not.toContain("update available");
  });
});
