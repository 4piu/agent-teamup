// @vitest-environment jsdom
import {act} from "react";
import {createRoot, type Root} from "react-dom/client";
import {afterEach, beforeEach, expect, it, vi} from "vitest";
import {ConfigSettingsStore} from "./config-settings";
import {RuntimeController, type ResourceDiagnostics, type ResourceGroup} from "./runtime";
import {RuntimeSections} from "./runtime-ui";
import {cpuText} from "./resource-format";
import {renderToStaticMarkup} from "react-dom/server";
import {MemberCardBody} from "./member-runtime";
import {useWorkerResources} from "./resources-ui";
import {workerResourcesText} from "./resource-format";
import {HTTPError} from "./transport";
import {serverTextFn} from "./failure";
import type {RoomController, RoomTransport} from "./state";
import type {RoomView} from "./types";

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
const shown = () => host.querySelector(".diagnostics-resources")!;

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
  expect(section.querySelector("h3")?.textContent).toBe("Resources");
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
  expect(byName["Acme tool"]).toEqual(["not running", "not running"]);
  expect(byName["Carol the Go Dev"]).toEqual(["not running", "not running"]);
  expect(byName["Gary the Go Dev"]).toEqual(["couldn't measure", "couldn't measure"]);
  expect([...processes.querySelectorAll("tbody tr")].find(row => row.textContent?.startsWith("Gary"))?.getAttribute("title")).toBe("no such process");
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
it("sits between the attachment notice and the Plugins heading", async () => {
  const s = setup([room]);
  await act(async () => root.render(<RuntimeSections controller={s.controller} part="diagnostics"/>));
  const kids = [...host.querySelector(".diagnostics")!.children].map(child => child.className);
  expect(kids.indexOf("diagnostics-resources")).toBeGreaterThanOrEqual(0);
  expect(kids.indexOf("diagnostics-resources")).toBeLessThan(kids.indexOf("diagnostics-plugins"));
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
  expect(s.timers.every(run => { return true; })).toBe(true);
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
  expect(section.textContent).toContain(serverTextFn());
  expect(section.textContent).not.toContain("private ps detail");
  expect(section.querySelector(".resources-disk")).not.toBeNull();
  expect(section.querySelector(".resources-processes")).toBeNull();
  s.setFail(false);
  await act(async () => s.runtime.refresh());
  expect(shown().querySelector(".resources-processes")).not.toBeNull();
  expect(shown().textContent).not.toContain(serverTextFn());
});
it("treats storage without its five parts as a failed storage read", async () => {
  const s = setup([room]);
  s.setParts({database: {bytes: 1}});
  await act(async () => root.render(<RuntimeSections controller={s.controller} part="diagnostics"/>));
  expect(s.runtime.current().storage).toBeUndefined();
  expect(s.runtime.current().storageError).toBeDefined();
});

function Probe({runtime, id, active = true}: {runtime: RuntimeController; id: string; active?: boolean}) {
  const group = useWorkerResources(runtime, id, active);
  return <p id="probe">{group ? workerResourcesText(group.cpu_percent!, group.memory_bytes!) : "hidden"}</p>;
}
const probe = () => host.querySelector("#probe")!.textContent;
it("the member card fact reads `CPU <n>% · <size>` and only appears with a value", () => {
  expect(workerResourcesText(12.4, 2 * 1024 ** 2)).toBe("CPU 12% · 2 MB");
  const member = {id: "mem_a", kind: "agent", display_name: "Bob", control_mode: "managed", membership: "active", presence: "online", runtime: null, worker: null} as never;
  const withFact = renderToStaticMarkup(<MemberCardBody member={member} resources="CPU 12% · 2 MB"/>);
  expect(withFact).toContain("Resources");
  expect(withFact).toContain("CPU 12% · 2 MB");
  expect(renderToStaticMarkup(<MemberCardBody member={member}/>)).not.toContain("Resources");
});
it("a worker's fact shows while measured, hides for not_running, unavailable or a failed read, and stops when closed", async () => {
  const s = setup([room, worker("mem_a", "measured", {cpu_percent: 12.4, memory_bytes: 2 * 1024 ** 2, processes: 1}), worker("mem_b", "not_running"), worker("mem_c", "unavailable", {reason: "x"})]);
  const reads = () => s.fetchJSON.mock.calls.filter(([path]) => path === "/api/v1/diagnostics/resources").length;
  await act(async () => root.render(<Probe runtime={s.runtime} id="mem_a"/>));
  expect(probe()).toBe("CPU 12% · 2 MB");
  expect(reads()).toBe(1);
  await act(async () => s.timers.shift()!());
  expect(reads()).toBe(2);
  for (const id of ["mem_b", "mem_c", "mem_missing"]) {
    await act(async () => root.render(<Probe runtime={s.runtime} id={id}/>));
    expect(probe()).toBe("hidden");
  }
  await act(async () => root.render(<Probe runtime={s.runtime} id="mem_a"/>));
  expect(probe()).toBe("CPU 12% · 2 MB");
  s.setFail(true);
  await act(async () => s.timers.pop()!());
  expect(probe()).toBe("hidden");
  s.setFail(false);
  const before = reads();
  await act(async () => root.render(<Probe runtime={s.runtime} id="mem_a" active={false}/>));
  expect(probe()).toBe("hidden");
  expect(reads()).toBe(before);
});
it("an answer arriving after the card closed is dropped", async () => {
  const s = setup([room, worker("mem_a", "measured", {cpu_percent: 1, memory_bytes: 1024, processes: 1})]);
  let finish!: (value: unknown) => void;
  s.fetchJSON.mockImplementation(async () => new Promise(resolve => { finish = resolve; }));
  await act(async () => root.render(<Probe runtime={s.runtime} id="mem_a"/>));
  await act(async () => root.render(<Probe runtime={s.runtime} id="mem_a" active={false}/>));
  await act(async () => finish({measured_at: "2026-12-29T10:42:00Z", sample_ms: 500, groups: [worker("mem_a", "measured", {cpu_percent: 1, memory_bytes: 1024, processes: 1})]}));
  expect(probe()).toBe("hidden");
});
it("a held process sample does not hold up Disk, the attachment notice or the storage cadence", async () => {
  const s = setup([room]);
  let finish!: (value: unknown) => void;
  const original = s.fetchJSON.getMockImplementation()!;
  s.fetchJSON.mockImplementation(async path => path === "/api/v1/diagnostics/resources" ? new Promise(resolve => { finish = resolve; }) : original(path));
  await act(async () => root.render(<RuntimeSections controller={s.controller} part="diagnostics"/>));
  expect(shown().querySelector(".resources-disk")).not.toBeNull();
  expect(s.runtime.current().loading).toBe(false);
  expect(s.timers).toHaveLength(1);
  const storageReads = () => s.fetchJSON.mock.calls.filter(([path]) => path === "/api/v1/diagnostics/storage").length;
  await act(async () => s.timers.shift()!());
  expect(storageReads()).toBe(2);
  await act(async () => finish({measured_at: "2026-12-29T10:42:00Z", sample_ms: 500, groups: [room]}));
  expect(shown().querySelector(".resources-processes")).not.toBeNull();
});
it("a storage part carrying both forms is a failed storage read and Processes still render", async () => {
  const s = setup([room]);
  s.setParts({...parts, database: {bytes: "invalid", error: "read failed"}});
  await act(async () => root.render(<RuntimeSections controller={s.controller} part="diagnostics"/>));
  expect(s.runtime.current().storageError).toBeDefined();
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
  expect(shown().querySelector(".resources-processes")).not.toBeNull();
});
