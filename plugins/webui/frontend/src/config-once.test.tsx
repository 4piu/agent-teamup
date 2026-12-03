// @vitest-environment jsdom
// AT-470: the page reads its configuration once and shares it (CF-1 to CF-6, page unit layer).
import {act, useEffect} from "react";
import {createRoot, type Root} from "react-dom/client";
import {afterEach, beforeEach, describe, expect, it, vi} from "vitest";
import {useAttachmentLimits} from "./attachments";
import {ConfigReload} from "./config-settings-ui";
import {ConfigSettingsStore} from "./config-settings";
import {usePriorityDelays} from "./priority-field";
import {RoomController, type RoomTransport} from "./state";
import {channelA, PathsRoom, range, settle} from "./paths-fixture";
import {HTTPError} from "./transport";
import type {ConfigDocument} from "./types";

let host: HTMLDivElement, root: Root;
beforeEach(() => { vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true); host = document.createElement("div"); document.body.append(host); root = createRoot(host); });
afterEach(async () => { await act(async () => root.unmount()); host.remove(); vi.unstubAllGlobals(); vi.restoreAllMocks(); });

const entry = (key: string, running: unknown) => ({key, running, saved: running, default: running});
const config = (over: Record<string, unknown> = {}, revision = "r1"): ConfigDocument => ({revision, problems: [], templates: {}, plugins: {}, entries: [
  entry("display_name", over.name ?? "Apollo"), entry("max_attachment_bytes", over.bytes ?? 4096), entry("max_message_attachments", over.count ?? 3), entry("max_message_bytes", over.total ?? 8192),
  entry("normal_delay_ms", over.normal ?? 60_000), entry("low_delay_ms", over.low ?? 600_000)]} as unknown as ConfigDocument);
const configReads = (room: PathsRoom) => room.requests.filter(path => path === "/api/v1/config").length;

async function started(document: () => unknown = () => config()) {
  const room = new PathsRoom({[channelA]: range(1, 5)});
  room.extra.set("/api/v1/config", document);
  const controller = new RoomController(room);
  await controller.start();
  room.emit("live.snapshot", {members: [], runtime: {state: "ready"}});
  await settle();
  return {room, controller};
}

describe("CF-1, CF-2, CF-6 the page reads its configuration when it starts and when it may have changed", () => {
  it("loading the page reads it once, and every part shows its values", async () => {
    const {room, controller} = await started();
    expect(configReads(room)).toBe(1);
    expect(controller.project.current().displayName).toBe("Apollo");
    controller.stop();
  });

  it("each config.changed is one read that every part follows, with no read of its own", async () => {
    let current = config();
    const {room, controller} = await started(() => current);
    let shown: {limits?: {max_message_attachments: number}; delays?: {normal_delay_ms: number}} = {};
    function Probe() { const limits = useAttachmentLimits(controller).limits; const delays = usePriorityDelays(controller); useEffect(() => { shown = {limits, delays}; }); return null; }
    await act(async () => root.render(<Probe />));
    expect(shown.limits?.max_message_attachments).toBe(3); expect(shown.delays?.normal_delay_ms).toBe(60_000);
    expect(configReads(room)).toBe(1);
    current = config({name: "Zeus", count: 7, normal: 5000}, "r2");
    await act(async () => { room.durable(room.through() + 50, "config.changed", "config", "cfg"); await settle(); });
    expect(configReads(room)).toBe(2);
    expect(controller.project.current().displayName).toBe("Zeus");
    expect(shown.limits?.max_message_attachments).toBe(7); expect(shown.delays?.normal_delay_ms).toBe(5000);
    controller.stop();
  });

  it("the event stream reopening after a loss is one read", async () => {
    const {room, controller} = await started();
    const before = configReads(room);
    room.sources.at(-1)!.onerror?.(); await settle();
    room.runTimers(); await settle();
    room.sources.at(-1)!.onopen?.(); await settle(60);
    expect(configReads(room) - before).toBe(1);
    controller.stop();
  });

  it("with Settings open, focus and visibility arriving together are one read; with it closed they read nothing", async () => {
    const {room, controller} = await started();
    const before = configReads(room);
    window.dispatchEvent(new Event("focus")); document.dispatchEvent(new Event("visibilitychange"));
    await new Promise(done => setTimeout(done, 5));
    expect(configReads(room)).toBe(before);
    await act(async () => root.render(<ConfigReload store={controller.configSettings} />));
    expect(configReads(room)).toBe(before + 1);
    await act(async () => { window.dispatchEvent(new Event("focus")); document.dispatchEvent(new Event("visibilitychange")); await new Promise(done => setTimeout(done, 5)); });
    expect(configReads(room)).toBe(before + 2);
    controller.stop();
  });
});

describe("CF-4, CF-5 one bad value breaks only its part; a failed read keeps the last good document", () => {
  it("an invalid attachment limit keeps the last limits while the name and the delays take the document's values", async () => {
    let current = config();
    const {room, controller} = await started(() => current);
    vi.spyOn(console, "warn").mockImplementation(() => undefined);
    let shown: {limits?: {max_message_attachments: number}; delays?: {normal_delay_ms: number}; error?: unknown} = {};
    function Probe() { const l = useAttachmentLimits(controller); const delays = usePriorityDelays(controller); useEffect(() => { shown = {limits: l.limits, delays, error: l.error}; }); return null; }
    await act(async () => root.render(<Probe />));
    current = config({name: "Hera", count: 0, normal: 1234}, "r2");
    await act(async () => { await controller.configSettings.load(); });
    expect(shown.limits?.max_message_attachments).toBe(3); expect(shown.error).toBeUndefined();
    expect(shown.delays?.normal_delay_ms).toBe(1234);
    expect(controller.project.current().displayName).toBe("Hera");
    expect(configReads(room)).toBe(2);
    controller.stop();
  });

  it("the limit-check failure shows only while no limits were ever read, and one successful read clears it", async () => {
    vi.spyOn(console, "warn").mockImplementation(() => undefined);
    let answer: () => unknown = () => { throw new HTTPError(503, {}); };
    const store = new ConfigSettingsStore({fetchJSON: async () => answer()} as unknown as RoomTransport);
    const controller = {configSettings: store} as unknown as RoomController;
    let shown: ReturnType<typeof useAttachmentLimits> | undefined, delays: unknown;
    function Probe() { shown = useAttachmentLimits(controller); delays = usePriorityDelays(controller); return null; }
    await act(async () => root.render(<Probe />));
    expect(shown!.limits).toBeUndefined(); expect(shown!.loading).toBe(true);
    await act(async () => { await store.load(); });
    expect(shown!.error).toBeDefined(); expect(shown!.loading).toBe(false); expect(delays).toBeUndefined();
    answer = () => config();
    await act(async () => { shown!.retry(); await Promise.resolve(); await Promise.resolve(); });
    expect(shown!.limits?.max_message_attachments).toBe(3); expect(shown!.error).toBeUndefined();
    expect(delays).toEqual({normal_delay_ms: 60_000, low_delay_ms: 600_000});
    answer = () => { throw new HTTPError(503, {}); };
    await act(async () => { await store.load(); });
    expect(shown!.limits?.max_message_attachments).toBe(3); expect(shown!.error).toBeUndefined();
    // CF-5: while the last read failed the priority copy is the generic one; the next good read restores the exact values.
    expect(delays).toBeUndefined();
    answer = () => config();
    await act(async () => { await store.load(); });
    expect(delays).toEqual({normal_delay_ms: 60_000, low_delay_ms: 600_000});
  });
});
