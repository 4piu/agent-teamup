// @vitest-environment jsdom
import { createElement, act } from "react";
import { createRoot } from "react-dom/client";
import { afterEach, expect, it, vi } from "vitest";
import { AddAgentForm, availableTemplates, initialModel, memberDetailsProblem } from "./add-agent";
import { RoomController } from "./state";
import type { RoomTransport } from "./transport";
import { TransportResponseLostError } from "./transport";
import type { HostAdapter, WorkerCommand, WorkerHost } from "./types";
const adapter: HostAdapter = { adapter: "claude-stream-json", models: [{ model: "listed", efforts: ["high", "low"] }], default_model: "listed", default_effort: "high", remove_options: ["keep"], candidates: [{ conversation: "native_1", title: "Existing work", folder: "/native" }] };
const host: WorkerHost = { host_id: "svc_h", display_name: "Local", report: { default_folder: "/project", adapters: [adapter] }, reported_at: "2026-10-29T14:00:00Z" };
const templates = { second: { adapter: "claude-stream-json", model: "listed", reasoning_effort: "high" }, first: { adapter: "codex-app-server", model: "other" } };
const command: WorkerCommand = { command_id: "wcmd_a", member_id: "mem_a", kind: "create", args: {}, sender: { kind: "operator", member_id: null }, state: "pending", result_text: null, created_at: "2026-10-29T14:00:00Z", finished_at: null };
let cleanup = () => { };
afterEach(() => cleanup());
it("uses template key order and only listed model/effort defaults", () => { expect(availableTemplates(templates, host).map(item => item.key)).toEqual(["second"]); expect(initialModel(templates.second as never, adapter)).toEqual({ model: "listed", effort: "high" }); expect(initialModel({ adapter: adapter.adapter, model: "missing", reasoning_effort: "high" }, adapter)).toEqual({ model: "", effort: "" }); expect(memberDetailsProblem("é".repeat(65), "")).toContain("128 bytes"); });
async function mount(hosts = [host]) {
    const fetchJSON = vi.fn(async (path: string, init?: RequestInit): Promise<unknown> => path === "/api/v1/hosts" ? { hosts } : path === "/api/v1/config" ? { revision: "r1", entries: [], templates, plugins: {}, problems: [] } : path === "/api/v1/workers" ? { member_id: "mem_a", command } : command);
    const controller = new RoomController({ fetchJSON, later: () => 1, cancelLater: () => { } } as unknown as RoomTransport), element = document.createElement("div");
    document.body.append(element);
    const root = createRoot(element), done = vi.fn();
    cleanup = () => { act(() => root.unmount()); controller.stop(); element.remove(); };
    await act(async () => root.render(createElement(AddAgentForm, { controller, onClose: done })));
    return { fetchJSON, controller, element, done };
}
const label = (element: HTMLElement, text: string) => Array.from(element.querySelectorAll("label")).find(item => item.firstChild?.textContent === text)!;
async function input(element: HTMLElement, text: string, value: string) { const node = label(element, text).querySelector("input")!; await act(async () => { Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(node, value); node.dispatchEvent(new Event("input", { bubbles: true })); }); }
it("Create requires Name, uses the host folder and nested response, then follows its own command", async () => {
    const { element, fetchJSON, controller, done } = await mount();
    expect(label(element, "Folder").querySelector("input")!.value).toBe("/project");
    expect(element.textContent).toContain("App: Claude Code");
    const submit = element.querySelector<HTMLButtonElement>('button[type="submit"]')!;
    expect(submit.disabled).toBe(true);
    await input(element, "Name", "Ada");
    expect(submit.disabled).toBe(false);
    await act(async () => element.querySelector("form")!.dispatchEvent(new Event("submit", { bubbles: true, cancelable: true })));
    const post = fetchJSON.mock.calls.find(([path]) => path === "/api/v1/workers")!;
    expect(JSON.parse(String(post[1]!.body))).toEqual({ kind: "create", args: { host: "svc_h", template: "second", folder: "/project", model: "listed", effort: "high", display_name: "Ada", description: "" }, idempotency_key: expect.any(String) });
    expect(element.textContent).toContain("Waiting for the host");
    expect(done).not.toHaveBeenCalled();
    fetchJSON.mockResolvedValue({ ...command, state: "done" });
    await act(async () => controller.workers.refreshExact("mem_a", "wcmd_a"));
    expect(done).toHaveBeenCalledOnce();
});
it("a lost Create retries identical args and key while template/mode remain locked", async () => {
    const { element, fetchJSON } = await mount();
    await input(element, "Name", "Ada");
    const original = fetchJSON.getMockImplementation()!;
    fetchJSON.mockImplementation(async (path, init) => path === "/api/v1/workers" ? Promise.reject(new TransportResponseLostError()) : original(path, init));
    await act(async () => element.querySelector("form")!.dispatchEvent(new Event("submit", { bubbles: true, cancelable: true })));
    expect(label(element, "Template").querySelector("select")!.disabled).toBe(true);
    expect(label(element, "Add").querySelector("select")!.disabled).toBe(true);
    await act(async () => element.querySelector("form")!.dispatchEvent(new Event("submit", { bubbles: true, cancelable: true })));
    const posts = fetchJSON.mock.calls.filter(([path]) => path === "/api/v1/workers");
    expect(posts).toHaveLength(2);
    expect(posts[1][1]).toEqual(posts[0][1]);
});
it.each([[[], "Managed agents are starting or not running. Check them in Settings."], [[host, { ...host, host_id: "svc_second" }], "More than one machine can run agents. Teamup can't choose between them yet."]] as const)("does not invent a host choice", async (hosts, text) => { const { element } = await mount([...hosts]); expect(element.textContent).toBe(text); expect(element.querySelector("form")).toBeNull(); });
it("Add existing requires a reported conversation and sends the template's manifest adapter", async () => {
    const { element, fetchJSON } = await mount();
    await act(async () => { const mode = label(element, "Add").querySelector("select")!; mode.value = "add_existing"; mode.dispatchEvent(new Event("change", { bubbles: true })); });
    expect(label(element, "Conversation").textContent).toContain("Existing work · /native");
    await input(element, "Name", "Ada");
    expect(element.querySelector<HTMLButtonElement>('button[type="submit"]')!.disabled).toBe(true);
    await act(async () => { const select = label(element, "Conversation").querySelector("select")!; select.value = "native_1"; select.dispatchEvent(new Event("change", { bubbles: true })); });
    await act(async () => element.querySelector("form")!.dispatchEvent(new Event("submit", { bubbles: true, cancelable: true })));
    const post = fetchJSON.mock.calls.find(([path]) => path === "/api/v1/workers")!;
    expect(JSON.parse(String(post[1]!.body))).toEqual({ kind: "add_existing", args: { host: "svc_h", template: "second", adapter: "claude-stream-json", conversation: "native_1", display_name: "Ada", description: "" }, idempotency_key: expect.any(String) });
});
it("host loss after admission keeps the original pending command and frozen entry", async () => {
    const { element, fetchJSON, controller } = await mount();
    await input(element, "Name", "Ada");
    await act(async () => element.querySelector("form")!.dispatchEvent(new Event("submit", { bubbles: true, cancelable: true })));
    const previous = fetchJSON.getMockImplementation()!;
    fetchJSON.mockImplementation((path, init) => path === "/api/v1/hosts" ? Promise.resolve({ hosts: [] }) : previous(path, init));
    await act(async () => controller.workers.refreshHosts());
    expect(element.textContent).toContain("Waiting for the host");
    expect(label(element, "Name").querySelector("input")!.disabled).toBe(false);
    expect(label(element, "Name").querySelector("input")!.closest("fieldset")!.disabled).toBe(true);
    expect(fetchJSON.mock.calls.filter(([path]) => path === "/api/v1/workers")).toHaveLength(1);
});

it("capability replacement cannot unmount an admitted entry",async()=>{
 const {element,fetchJSON,controller}=await mount();await input(element,"Name","Ada");
 await act(async()=>element.querySelector("form")!.dispatchEvent(new Event("submit",{bubbles:true,cancelable:true})));
 const previous=fetchJSON.getMockImplementation()!;
 fetchJSON.mockImplementation((path,init)=>path==="/api/v1/hosts"?Promise.resolve({hosts:[{...host,report:{default_folder:"/new",adapters:[]}}]}):previous(path,init));
 await act(async()=>controller.workers.refreshHosts());
 expect(element.textContent).toContain("Creating Ada… Waiting for the host");expect(label(element,"Folder").querySelector("input")!.value).toBe("/project");
});
