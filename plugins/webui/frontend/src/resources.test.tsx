// @vitest-environment jsdom
import {act} from "react";
import {createRoot, type Root} from "react-dom/client";
import {afterEach, beforeEach, expect, it, vi} from "vitest";
import {ConfigSettingsStore} from "./config-settings";
import {RuntimeController, type ResourceDiagnostics, type ResourceGroup} from "./runtime";
import {RuntimeSections} from "./runtime-ui";
import {cpuText} from "./resource-format";
import {BoundMemberCard} from "./member-runtime";
import {HTTPError} from "./transport";
import {serverTextFn} from "./failure";
import {RoomController, type RoomTransport} from "./state";
import type {Member, RoomView} from "./types";

let root: Root, host: HTMLDivElement;
beforeEach(() => { vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true); host = document.createElement("div"); document.body.append(host); root = createRoot(host); });
afterEach(async () => { await act(async () => root.unmount()); host.remove(); vi.unstubAllGlobals(); });

const parts = {database: {bytes: 2048}, attachments: {bytes: 3 * 1024 ** 2}, logs: {bytes: 1024}, programs: {error: "disk read failed"}, other: {bytes: 1024}};
const plugin = (plugin_id: string, display_name: string) => ({plugin_id, display_name, component_kind: "service", state: "running", enabled: true, restart_needed: false, managed_adapters: []});
const worker = (member_id: string, state: ResourceGroup["state"], extra: Partial<ResourceGroup> = {}): ResourceGroup => ({kind: "worker", member_id, state, ...extra});
function setup(groups: ResourceGroup[], plugins = [plugin("teamup.webui", "Web"), plugin("teamup.session-manager", "Mgr"), plugin("acme.tool", "Acme tool")]) {
  const timers: Array<() => void> = [];
  let fail = false, storageParts: unknown = parts;
  const fetchJSON = vi.fn(async (path: string): Promise<unknown> => {
    if (path === "/api/v1/plugins") return {plugins};
    if (path === "/api/v1/diagnostics/storage") return {attachments_bytes: 3 * 1024 ** 2, attachments_warn_bytes: 5 * 1024 ** 3, parts: storageParts};
    if (path === "/api/v1/diagnostics/resources") {
      if (fail) throw new HTTPError(500, {error: {code: "resources_unavailable", message: "private ps detail", details: {}}});
      return {measured_at: "2026-12-29T10:42:00Z", sample_ms: 500, groups} satisfies ResourceDiagnostics;
    }
    throw new Error(`Unexpected route ${path}`);
  });
  const later = vi.fn((run: () => void, _delay: number) => { timers.push(run); return timers.length; });
  const runtime = new RuntimeController({fetchJSON, later, cancelLater: vi.fn()} as unknown as RoomTransport);
  const members = [{id: "mem_a", display_name: "Bob the Go Dev"}, {id: "mem_b", display_name: "Carol the Go Dev"}, {id: "mem_c", display_name: "Gary the Go Dev"}];
  const room = {connection: "connected", snapshot: {caller: {role: "operator"}, members}} as unknown as RoomView;
  const controller = {runtime, configSettings: new ConfigSettingsStore({} as RoomTransport), current: () => room, subscribe: () => () => {}} as unknown as RoomController;
  return {runtime, controller, fetchJSON, timers, setFail: (value: boolean) => { fail = value; }, setParts: (value: unknown) => { storageParts = value; }};
}
const room: ResourceGroup = {kind: "room", state: "measured", cpu_percent: 3.14, memory_bytes: 50 * 1024 ** 2, processes: 1};
const rowsOf = (table: Element) => [...table.querySelectorAll("tbody tr")].map(row => [...row.children].map(cell => cell.textContent));
const shown = () => host.querySelector<HTMLDetailsElement>(".diagnostics-resources")!;
const summary = () => shown().querySelector(".resources-summary")!;
const openResources = () => { shown().open = true; };

it("formats CPU with one decimal below ten, whole above, and <0.1% for a tiny value", () => {
  expect([0, 0.04, 0.1, 2.34, 9.96, 10, 45.5, 100].map(cpuText)).toEqual(["0.0%", "<0.1%", "0.1%", "2.3%", "10.0%", "10%", "46%", "100%"]);
});
it("shows Disk with Total last and Processes with workers right after Agent manager", async () => {
  const s = setup([room, {kind: "plugin", plugin_id: "teamup.webui", state: "measured", cpu_percent: 0.02, memory_bytes: 1024 ** 2, processes: 1},
    {kind: "plugin", plugin_id: "teamup.session-manager", state: "measured", cpu_percent: 12.4, memory_bytes: 2 * 1024 ** 2, processes: 1},
    {kind: "plugin", plugin_id: "acme.tool", state: "not_running"}, worker("mem_a", "measured", {cpu_percent: 1, memory_bytes: 1024, processes: 1}),
    worker("mem_b", "not_running"), worker("mem_c", "unavailable", {reason: "no such process"})]);
  await act(async () => root.render(<RuntimeSections controller={s.controller} part="diagnostics"/>));
  const section = shown();
  expect(section.querySelector("summary strong")?.textContent).toBe("Resources");
  expect(section.open).toBe(false);
  openResources();
  expect([...section.querySelectorAll("h4")].map(h => h.textContent)).toEqual(["Disk", "Processes"]);
  const [disk, processes] = [...section.querySelectorAll("table")];
  expect(rowsOf(disk)).toEqual([["Messages database", "2 KB"], ["Attachments", "3 MB"], ["Logs", "1 KB"], ["Programs", "couldn't measure"], ["Other", "1 KB"], ["Total", "couldn't measure"]]);
  expect(disk.querySelector("tr:last-child th")?.textContent).toBe("Total");
  expect([...processes.querySelectorAll("thead th")].map(th => th.textContent)).toEqual(["Name", "CPU", "Memory"]);
  expect(rowsOf(processes).map(row => row[0])).toEqual(["Room server", "Web UI", "Agent manager", "Bob the Go Dev", "Carol the Go Dev", "Gary the Go Dev", "Acme tool"]);
  const byName = Object.fromEntries(rowsOf(processes).map(row => [row[0]!, row.slice(1)]));
  expect(byName["Room server"]).toEqual(["3.1%", "50 MB"]);
  expect(byName["Web UI"]).toEqual(["<0.1%", "1 MB"]);
  expect(byName["Agent manager"]).toEqual(["12%", "2 MB"]);
  expect(byName["Acme tool"]).toEqual(["not running"]);
  expect(byName["Carol the Go Dev"]).toEqual(["not running"]);
  expect(byName["Gary the Go Dev"]).toEqual(["couldn't measure"]);
  const gary = [...processes.querySelectorAll("tbody tr")].find(row => row.textContent?.startsWith("Gary"))!;
  expect(gary.querySelector("th")?.getAttribute("title")).toBe("no such process");
  expect(gary.querySelector("td")?.colSpan).toBe(2);
  expect([...processes.querySelectorAll("tbody tr")].filter(row => row.classList.contains("resources-worker"))).toHaveLength(3);
  expect(section.textContent).toContain("Agents you run yourself aren't included.");
  expect(section.textContent).toContain("Measured ");
});
it("sums Total when every part measured, and places workers last without an Agent manager row", async () => {
  const s = setup([room, worker("mem_a", "measured", {cpu_percent: 1, memory_bytes: 1024, processes: 1})], [plugin("acme.tool", "Acme tool")]);
  s.setParts({...parts, programs: {bytes: 1024}});
  await act(async () => root.render(<RuntimeSections controller={s.controller} part="diagnostics"/>));
  const [disk, processes] = [...shown().querySelectorAll("table")];
  expect(rowsOf(disk).at(-1)).toEqual(["Total", "3 MB"]);
  expect(rowsOf(processes).map(row => row[0])).toEqual(["Room server", "Bob the Go Dev"]);
});
it("lists Resources last after the plugin cards and summarizes only measured groups", async () => {
  const s = setup([{...room, cpu_percent: 0.4, memory_bytes: 62 * 1024 ** 2},
    worker("mem_a", "measured", {cpu_percent: 3.1, memory_bytes: 412 * 1024 ** 2}),
    worker("mem_b", "not_running"), worker("mem_c", "unavailable", {reason: "no such process"})]);
  await act(async () => root.render(<RuntimeSections controller={s.controller} part="diagnostics"/>));
  const cards = host.querySelectorAll(".diagnostics-plugins .runtime-plugin-list > .runtime-card");
  expect(cards).toHaveLength(4);
  expect(cards[3]).toBe(shown());
  const expected = "Disk couldn't measure · CPU 3.5% · Memory 474 MB · 1 couldn't be measured";
  expect(summary().textContent).toBe(expected);
  expect(summary().getAttribute("title")).toBe(expected);
});
it("reads resources with each read while Diagnostics shows, and not on Plugins or after it closes", async () => {
  const s = setup([room]);
  await act(async () => root.render(<RuntimeSections controller={s.controller} part="plugins"/>));
  expect(s.fetchJSON.mock.calls.some(([path]) => path === "/api/v1/diagnostics/resources")).toBe(false);
  await act(async () => root.render(<RuntimeSections controller={s.controller} part="diagnostics"/>));
  const reads = () => s.fetchJSON.mock.calls.filter(([path]) => path === "/api/v1/diagnostics/resources").length;
  expect(reads()).toBe(1);
  await act(async () => s.timers.shift()!());
  expect(reads()).toBe(2);
  await act(async () => s.runtime.refresh());
  expect(reads()).toBe(3);
  await act(async () => root.render(<RuntimeSections controller={s.controller} part="plugins"/>));
  await act(async () => s.runtime.refresh());
  expect(reads()).toBe(3);
});
it("drops an answer that arrives after Diagnostics closed", async () => {
  const s = setup([room]);
  let finish!: (value: unknown) => void;
  const original = s.fetchJSON.getMockImplementation()!;
  s.fetchJSON.mockImplementation(async path => path === "/api/v1/diagnostics/resources" ? new Promise(resolve => { finish = resolve; }) : original(path));
  await act(async () => root.render(<RuntimeSections controller={s.controller} part="diagnostics"/>));
  await act(async () => root.render(<RuntimeSections controller={s.controller} part="plugins"/>));
  await act(async () => finish({measured_at: "2026-12-29T10:42:00Z", sample_ms: 500, groups: [room]}));
  expect(s.runtime.current().resources).toBeUndefined();
});
it("a failed resources read shows the shared failure text while Disk still shows, and the next read recovers", async () => {
  const s = setup([room]);
  await act(async () => root.render(<RuntimeSections controller={s.controller} part="diagnostics"/>));
  s.setFail(true);
  await act(async () => s.runtime.refresh());
  const section = shown();
  expect(summary().textContent).toBe("Disk couldn't measure · CPU couldn't measure · Memory couldn't measure");
  openResources();
  expect(section.textContent).toContain(serverTextFn());
  expect(section.textContent).not.toContain("private ps detail");
  expect(section.querySelector(".resources-disk")).not.toBeNull();
  expect(section.querySelector(".resources-processes")).toBeNull();
  s.setFail(false);
  await act(async () => s.runtime.refresh());
  expect(shown().querySelector(".resources-processes")).not.toBeNull();
  expect(shown().textContent).not.toContain(serverTextFn());
});
it("shows process totals while the first storage read is pending", async () => {
  const s = setup([room]);
  let finish!: (value: unknown) => void;
  const original = s.fetchJSON.getMockImplementation()!;
  s.fetchJSON.mockImplementation(path => path === "/api/v1/diagnostics/storage"
    ? new Promise(resolve => { finish = resolve; }) : original(path));
  await act(async () => root.render(<RuntimeSections controller={s.controller} part="diagnostics"/>));
  expect(summary().textContent).toBe("Disk measuring… · CPU 3.1% · Memory 50 MB");
  await act(async () => finish({attachments_bytes: 3 * 1024 ** 2, attachments_warn_bytes: 5 * 1024 ** 3, parts}));
  expect(summary().textContent).toBe("Disk couldn't measure · CPU 3.1% · Memory 50 MB");
});

it("shows completed Disk totals while the Plugins read is still pending", async () => {
  const s = setup([room]);
  s.setParts({...parts, programs: {bytes: 1024}});
  const original = s.fetchJSON.getMockImplementation()!;
  let finishPlugins!: () => void;
  s.fetchJSON.mockImplementation(path => path === "/api/v1/plugins"
    ? new Promise(resolve => { finishPlugins = () => resolve(original(path)); }) : original(path));
  await act(async () => root.render(<RuntimeSections controller={s.controller} part="diagnostics"/>));
  expect(s.runtime.current().loading).toBe(true);
  expect(summary().textContent).toBe("Disk 3 MB · CPU 3.1% · Memory 50 MB");
  await act(async () => finishPlugins());
  expect(s.runtime.current().loading).toBe(false);
  expect(summary().textContent).toBe("Disk 3 MB · CPU 3.1% · Memory 50 MB");
});

it("treats storage without its five parts as a failed storage read", async () => {
  const s = setup([room]);
  s.setParts({database: {bytes: 1}});
  await act(async () => root.render(<RuntimeSections controller={s.controller} part="diagnostics"/>));
  expect(s.runtime.current().storage).toBeUndefined();
  expect(s.runtime.current().storageError).toBeDefined();
});

const managedMember = {
  id: "mem_a", kind: "agent", display_name: "Bob", control_mode: "managed", membership: "active",
  presence: "online", runtime: null, mail_paused: true,
  worker: {state: "running", sub_state: "busy", autocompact: null, limits: [], adapter: "codex-app-server"},
} as unknown as Member;
const fact = () => [...host.querySelectorAll(".member-facts dt")].find(label => label.textContent === "Resources")?.nextElementSibling;
function cardController(runtime: RuntimeController, role = "operator") {
  const controller = new RoomController({cancelLater: () => {}} as unknown as RoomTransport);
  Object.assign(controller, {runtime});
  const view = {...controller.current(), snapshot: {caller: {role}, members: [managedMember]}} as RoomView;
  vi.spyOn(controller, "current").mockReturnValue(view);
  return controller;
}
it("reserves the Resources row for a running worker's operator and removes it as soon as the worker stops", async () => {
  const s = setup([]);
  s.fetchJSON.mockImplementation(() => new Promise(() => {}));
  const operator = cardController(s.runtime);
  const stopped = {...managedMember, worker: {...managedMember.worker!, state: "stopped" as const}};
  await act(async () => root.render(<BoundMemberCard member={stopped} controller={operator}/>));
  expect(fact()).toBeUndefined();
  await act(async () => root.render(<BoundMemberCard member={managedMember} controller={operator}/>));
  expect(fact()?.textContent).toBe("measuring…");
  expect(fact()?.parentElement?.nextElementSibling?.querySelector("dt")?.textContent).toBe("Delivery");
  await act(async () => root.render(<BoundMemberCard member={stopped} controller={operator}/>));
  expect(fact()).toBeUndefined();
  await act(async () => root.render(<BoundMemberCard member={managedMember} controller={cardController(s.runtime, "member")}/>));
  expect(fact()).toBeUndefined();
});
it("fills the same worker fact with figures or an explanation as the answers change", async () => {
  const groups = [worker("mem_a", "measured", {cpu_percent: 3.1, memory_bytes: 412 * 1024 ** 2})];
  const s = setup(groups);
  const controller = cardController(s.runtime);
  await act(async () => root.render(<BoundMemberCard member={managedMember} controller={controller}/>));
  const row = fact();
  expect(row?.textContent).toBe("CPU 3.1% · 412 MB");
  groups[0] = worker("mem_a", "unavailable", {reason: "no such process"});
  await act(async () => s.timers.shift()!());
  expect(fact()).toBe(row);
  expect(row?.textContent).toBe("couldn't measure");
  expect(row?.getAttribute("title")).toBe("no such process");
  groups[0] = worker("mem_a", "not_running");
  await act(async () => s.timers.shift()!());
  expect(row?.textContent).toBe("measuring…");
  expect(row?.getAttribute("title")).toBeNull();
  groups.length = 0;
  await act(async () => s.timers.shift()!());
  expect(row?.getAttribute("title")).toBe(serverTextFn());
  s.setFail(true);
  await act(async () => s.timers.shift()!());
  expect(row?.textContent).toBe("couldn't measure");
  expect(row?.getAttribute("title")).toBe(serverTextFn());
  await act(async () => root.render(null));
  expect(fact()).toBeUndefined();
  expect(s.timers).toHaveLength(1);
  const reads = s.fetchJSON.mock.calls.length;
  await act(async () => s.timers.shift()!());
  expect(s.fetchJSON.mock.calls).toHaveLength(reads);
});
it("an answer arriving after the card closed is dropped", async () => {
  const s = setup([]);
  const finishes: Array<(value: unknown) => void> = [];
  s.fetchJSON.mockImplementation(() => new Promise(resolve => finishes.push(resolve)));
  const controller = cardController(s.runtime);
  await act(async () => root.render(<BoundMemberCard member={managedMember} controller={controller}/>));
  await act(async () => root.render(null));
  await act(async () => root.render(<BoundMemberCard member={managedMember} controller={controller}/>));
  await act(async () => finishes[0]({measured_at: "2026-12-29T10:42:00Z", sample_ms: 500, groups: [worker("mem_a", "measured", {cpu_percent: 1, memory_bytes: 1024})]}));
  expect(fact()?.textContent).toBe("measuring…");
});
it("a held process sample does not hold up Disk, the attachment notice or the storage cadence", async () => {
  const s = setup([room]);
  let finish!: (value: unknown) => void;
  const original = s.fetchJSON.getMockImplementation()!;
  s.fetchJSON.mockImplementation(async path => path === "/api/v1/diagnostics/resources" ? new Promise(resolve => { finish = resolve; }) : original(path));
  await act(async () => root.render(<RuntimeSections controller={s.controller} part="diagnostics"/>));
  expect(summary().textContent).toBe("measuring…");
  openResources();
  expect(shown().querySelector(".resources-disk")).not.toBeNull();
  expect(s.runtime.current().loading).toBe(false);
  expect(s.timers).toHaveLength(1);
  const storageReads = () => s.fetchJSON.mock.calls.filter(([path]) => path === "/api/v1/diagnostics/storage").length;
  await act(async () => s.timers.shift()!());
  expect(storageReads()).toBe(2);
  await act(async () => finish({measured_at: "2026-12-29T10:42:00Z", sample_ms: 500, groups: [room]}));
  expect(shown().querySelector(".resources-processes")).not.toBeNull();
  expect(shown().open).toBe(true);
});
it("a storage part carrying both forms is a failed storage read and Processes still render", async () => {
  const s = setup([room]);
  s.setParts({...parts, database: {bytes: "invalid", error: "read failed"}});
  await act(async () => root.render(<RuntimeSections controller={s.controller} part="diagnostics"/>));
  expect(s.runtime.current().storageError).toBeDefined();
  expect(summary().textContent).toContain("Disk couldn't measure");
  expect(shown().querySelector(".resources-disk")).toBeNull();
  expect(shown().querySelector(".resources-processes")).not.toBeNull();
});
it("worker names follow the live roster", async () => {
  const s = setup([room, worker("mem_new", "measured", {cpu_percent: 1, memory_bytes: 1024, processes: 1})]);
  const current = s.controller.current() as unknown as {live?: unknown};
  current.live = {members: [{id: "mem_new", display_name: "Newly Added"}]};
  await act(async () => root.render(<RuntimeSections controller={s.controller} part="diagnostics"/>));
  expect(rowsOf(shown().querySelector(".resources-processes")!).map(row => row[0])).toContain("Newly Added");
});
it("the measured time is a time element with the full date as its title", async () => {
  const s = setup([room]);
  await act(async () => root.render(<RuntimeSections controller={s.controller} part="diagnostics"/>));
  const time = shown().querySelector("time")!;
  expect(time.getAttribute("datetime")).toBe("2026-12-29T10:42:00.000Z");
  expect(time.getAttribute("title")).toContain("2026");
  expect(shown().textContent).toContain("Measured ");
});

it.each([
  ["an extra part", (p: Record<string, unknown>) => ({...p, extra: {bytes: 1}})],
  ["an extra key in a part", (p: Record<string, unknown>) => ({...p, logs: {bytes: 1, note: "x"}})],
  ["an attachments error", (p: Record<string, unknown>) => ({...p, attachments: {error: "read failed"}})],
  ["attachments that disagree with the count", (p: Record<string, unknown>) => ({...p, attachments: {bytes: 7}})],
])("%s is a failed storage read and Processes still render", async (_name, change) => {
  const s = setup([room]);
  s.setParts(change(parts));
  await act(async () => root.render(<RuntimeSections controller={s.controller} part="diagnostics"/>));
  expect(s.runtime.current().storage).toBeUndefined();
  expect(s.runtime.current().storageError).toBeDefined();
  expect(summary().textContent).toContain("Disk couldn't measure");
  expect(shown().querySelector(".resources-disk")).toBeNull();
  expect(shown().querySelector(".resources-processes")).not.toBeNull();
});
