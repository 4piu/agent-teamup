// @vitest-environment jsdom
import {describe, expect, it, vi} from "vitest";
import {RuntimeController, updateCheckInterval, updateWaiting, type PluginReleases} from "./runtime";
import type {RoomTransport} from "./transport";

// AT-507 A-3: UN-5 and UN-7, the update dot's logic.
const installed = (version: string | undefined, id = "teamup.session-manager") => [{plugin_id: id, observed_version: version}];
const releases = (newest: string, state: PluginReleases["releases_state"] = "available", id = "teamup.session-manager"): PluginReleases =>
  ({releases_state: state, plugins: [{plugin_id: id, newest_version: newest, versions: [newest]}]});

describe("AT-507 UN-5 when the dot shows", () => {
  it.each([
    ["0.1.0", "0.2.0", "available", true],
    ["0.2.0", "0.2.0", "available", false],
    ["0.3.0", "0.2.0", "available", false],
    ["0.1.0-nightly.1", "0.1.0", "available", true],
    ["0.1.0", "0.2.0", "none", false],
    ["0.1.0", "0.2.0", "unreachable", false],
  ] as const)("installed %s, newest %s, %s → %s", (have, newest, state, dot) => {
    expect(updateWaiting(installed(have), releases(newest, state))).toBe(dot);
  });
  it("shows nothing before either read, for a release of a plugin that isn't installed, and for an installed plugin with no version", () => {
    expect(updateWaiting(undefined, releases("0.2.0"))).toBe(false);
    expect(updateWaiting(installed("0.1.0"), undefined)).toBe(false);
    expect(updateWaiting(installed("0.1.0", "other.plugin"), releases("0.2.0"))).toBe(false);
    expect(updateWaiting(installed(undefined), releases("0.2.0"))).toBe(false);
  });
});

function setup(answer: (path: string) => unknown) {
  const timers: {callback: () => void; ms: number; live: boolean}[] = [];
  const fetchJSON = vi.fn(async (path: string) => answer(path));
  const transport = {fetchJSON, later: (callback: () => void, ms: number) => { timers.push({callback, ms, live: true}); return timers.length - 1; }, cancelLater: (h: number) => { timers[h].live = false; }};
  const runtime = new RuntimeController(transport as unknown as RoomTransport);
  const dot = () => updateWaiting(runtime.current().knownPlugins, runtime.current().knownReleases);
  const flush = () => new Promise(resolve => setTimeout(resolve, 0));
  return {runtime, fetchJSON, timers, dot, flush};
}

describe("AT-507 UN-5 the page's reads", () => {
  it("reads once on watching, then again every 24 hours, and stops when released", async () => {
    let newest = "0.2.0";
    const {runtime, fetchJSON, timers, dot, flush} = setup(path => path === "/api/v1/plugin-releases" ? releases(newest) : {plugins: installed("0.1.0")});
    const stop = runtime.watchUpdates(); await flush();
    expect(fetchJSON.mock.calls.filter(([p]) => p === "/api/v1/plugin-releases")).toHaveLength(1);
    expect(dot()).toBe(true);
    expect(timers.at(-1)?.ms).toBe(updateCheckInterval); expect(updateCheckInterval).toBe(86_400_000);
    newest = "0.1.0"; timers.at(-1)!.callback(); await flush();
    expect(fetchJSON.mock.calls.filter(([p]) => p === "/api/v1/plugin-releases")).toHaveLength(2);
    expect(dot()).toBe(false);
    const pending = timers.at(-1)!; stop(); expect(pending.live).toBe(false);
    runtime.stop();
  });
  it("shows no dot after a failed read, and keeps trying every 24 hours", async () => {
    let fail = false;
    const {runtime, timers, dot, flush} = setup(path => { if (fail) throw new Error("down"); return path === "/api/v1/plugin-releases" ? releases("0.2.0") : {plugins: installed("0.1.0")}; });
    runtime.watchUpdates(); await flush(); expect(dot()).toBe(true);
    fail = true; timers.at(-1)!.callback(); await flush();
    expect(dot()).toBe(false); expect(timers.at(-1)!.live).toBe(true);
    runtime.stop();
  });
});

describe("AT-507 UN-7 Settings › Plugins reads refresh the dot", () => {
  it("a Plugins read that finds a newer release raises the dot, and an install that brings the plugin up to date clears it", async () => {
    let version = "0.1.0", newest = "0.1.0";
    const {runtime, dot} = setup(path => path === "/api/v1/plugin-releases" ? releases(newest) : path === "/api/v1/plugins" ? {plugins: installed(version)} : {outcome: "updated"});
    await runtime.open();
    expect(dot()).toBe(false);
    newest = "0.2.0"; await runtime.refreshReleases();
    expect(dot()).toBe(true);
    version = "0.2.0"; await runtime.installRelease("teamup.session-manager", "0.2.0");
    expect(dot()).toBe(false);
    runtime.stop();
  });
  it("an unreachable Plugins read clears the dot", async () => {
    let fail = false;
    const {runtime, dot} = setup(path => { if (path === "/api/v1/plugin-releases" && fail) throw new Error("down"); return path === "/api/v1/plugin-releases" ? releases("0.2.0") : {plugins: installed("0.1.0")}; });
    await runtime.open(); await runtime.refreshReleases(); expect(dot()).toBe(true);
    fail = true; await runtime.refreshReleases(); expect(dot()).toBe(false);
    runtime.stop();
  });
});

import {moreMenuItems} from "./more-menu";
describe("AT-507 UN-8 phone width", () => {
  const notifications = {enabled: false, support: "supported"} as never;
  it("the More menu's Settings row carries the dot and its own accessible name only while an update waits", () => {
    const row = (waiting?: boolean) => moreMenuItems(notifications, false, waiting).find(item => item.id === "settings")!;
    expect(row(true)).toMatchObject({label: "Settings", dot: true, ariaLabel: "Settings, update available"});
    expect(row(false).dot).toBeUndefined(); expect(row(false).ariaLabel).toBeUndefined();
    expect(row().dot).toBeUndefined();
  });
});

describe("AT-507 review: the watch's lifetime and ordering", () => {
  it("releasing the watch while a read is in flight arms no timer and patches nothing", async () => {
    let done!: (value: unknown) => void;
    const {runtime, timers, dot} = setup(path => new Promise(resolve => { if (path === "/api/v1/plugin-releases") done = resolve; else resolve({plugins: installed("0.1.0")}); }));
    const stop = runtime.watchUpdates(); await new Promise(resolve => setTimeout(resolve, 0));
    stop(); done(releases("0.2.0")); await new Promise(resolve => setTimeout(resolve, 0));
    expect(timers).toHaveLength(0); expect(dot()).toBe(false); expect(runtime.current().knownReleases).toBeUndefined();
    runtime.stop();
  });
  it("closing Settings while the Plugins read is in flight still lets the newest read set the dot", async () => {
    const pending: ((value: unknown) => void)[] = [];
    const {runtime, dot} = setup(path => path === "/api/v1/plugin-releases" ? new Promise(resolve => { pending.push(resolve); }) : {plugins: installed("0.1.0")});
    await runtime.open();
    runtime.watchUpdates(); await new Promise(resolve => setTimeout(resolve, 0)); // the watch read, in flight
    const plugins = runtime.refreshReleases(); await new Promise(resolve => setTimeout(resolve, 0)); // Settings › Plugins read, in flight
    runtime.close(); // Settings closes
    pending.forEach(resolve => resolve(releases("0.2.0"))); await plugins; await new Promise(resolve => setTimeout(resolve, 0));
    expect(dot()).toBe(true);
    runtime.stop();
  });
  it("a Plugins read that began before a watch read, resolving after it, leaves the dot as the watch read set it", async () => {
    const pending: ((value: unknown) => void)[] = [];
    const {runtime, dot} = setup(path => path === "/api/v1/plugin-releases" ? new Promise(resolve => { pending.push(resolve); }) : {plugins: installed("0.1.0")});
    await runtime.open();
    const plugins = runtime.refreshReleases(); await new Promise(resolve => setTimeout(resolve, 0)); // the older read, in flight
    runtime.watchUpdates(); await new Promise(resolve => setTimeout(resolve, 0)); // the newer read
    pending[1](releases("0.1.0")); await new Promise(resolve => setTimeout(resolve, 0)); // it finds no update
    pending[0](releases("0.2.0")); await plugins; // the older one answers late
    expect(dot()).toBe(false);
    runtime.stop();
  });
  it("a watch read that began before an install's Plugins read can't bring the dot back", async () => {
    let version = "0.1.0", release: ((value: unknown) => void) | undefined, defer = false;
    const {runtime, dot} = setup(path => path === "/api/v1/plugin-releases" ? (defer ? new Promise(resolve => { release = resolve; }) : releases("0.2.0")) : {plugins: installed(version)});
    await runtime.open();
    defer = true; runtime.watchUpdates(); await new Promise(resolve => setTimeout(resolve, 0)); // the watch's read is in flight, with the old answer
    defer = false; version = "0.2.0"; await runtime.refresh(); await runtime.refreshReleases(); // the install's refresh, then PP-11's read
    release!(releases("0.2.0")); await new Promise(resolve => setTimeout(resolve, 0));
    expect(dot()).toBe(false);
    runtime.stop();
  });
});
