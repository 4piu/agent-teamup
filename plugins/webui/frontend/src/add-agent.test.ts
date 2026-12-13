// @vitest-environment jsdom
import { createElement, act } from "react";
import {readFileSync} from "node:fs";
import { createRoot } from "react-dom/client";
import { afterEach, expect, it, vi } from "vitest";
import { AddAgentForm, initialModel, memberDetailsProblem } from "./add-agent";
import { RoomController } from "./state";
import type { RoomTransport } from "./transport";
import { TransportResponseLostError } from "./transport";
import type { HostAdapter, WorkerCommand, WorkerHost } from "./types";
const adapter: HostAdapter = { adapter: "claude-stream-json", available: true, capabilities: {compact: false, stop_task: false, change_model: true}, models: [{ model: "listed", efforts: ["high", "low"] }], default_model: "listed", default_effort: "high", remove_options: ["keep"], candidates: [{ conversation: "native_1", title: "Existing work", folder: "/native" }] };
const host: WorkerHost = { host_id: "svc_h", display_name: "Local", report: { default_folder: "/project", adapters: [adapter] }, reported_at: "2026-10-29T14:00:00Z" };
const templates = { second: { adapter: "claude-stream-json", model: "listed", reasoning_effort: "high" }, first: { adapter: "codex-app-server", model: "other" } };
const signedOut = "Codex isn't signed in. Sign in to Codex, then try again.";
const noModels = "Couldn't read Claude Code's models. Try again in a moment.";
const codex: HostAdapter = {...adapter, adapter: "codex-app-server", models: [{model: "other", efforts: []}]};
const unavailable = (app: HostAdapter, reason: string): HostAdapter => ({
    ...app, available: false, unavailable_reason: reason, models: [], candidates: [],
});
const hostWith = (...adapters: HostAdapter[]): WorkerHost => ({...host, report: {...host.report!, adapters}});
const command: WorkerCommand = { command_id: "wcmd_a", member_id: "mem_a", kind: "create", args: {}, sender: { kind: "operator", member_id: null }, state: "pending", result_text: null, created_at: "2026-10-29T14:00:00Z", finished_at: null };
let cleanup = () => { };
afterEach(() => { cleanup(); vi.useRealTimers(); vi.restoreAllMocks(); });
it("uses only listed model/effort defaults", () => { expect(initialModel(templates.second as never, adapter)).toEqual({ model: "listed", effort: "high" }); expect(initialModel({ adapter: adapter.adapter, model: "missing", reasoning_effort: "high" }, adapter)).toEqual({ model: "", effort: "" }); });
it.each(["界".repeat(50), "界".repeat(64), "😀".repeat(64)])("accepts valid Unicode worker names: %s", name => {
    expect(memberDetailsProblem(name, "")).toBeUndefined();
});
it.each(["a".repeat(65), "a\u0000b", "a\u0085b"])("refuses invalid worker names with its exact text: %s", name => {
    expect(memberDetailsProblem(name, "")).toBe("Names must be 1–64 characters with no control characters.");
});
async function mount(hosts = [host], pending: {hostResult?: Promise<unknown>; configResult?: Promise<unknown>} = {}, mode: "create" | "add_existing" = "create") {
    const fetchJSON = vi.fn(async (path: string, init?: RequestInit): Promise<unknown> => path === "/api/v1/hosts" ? pending.hostResult ?? { hosts } : path === "/api/v1/config" ? pending.configResult ?? { revision: "r1", entries: [], templates, plugins: {}, problems: [] } : path === "/api/v1/workers" ? { member_id: "mem_a", command } : path.endsWith("/candidates:refresh") ? undefined : command);
    const controller = new RoomController({ fetchJSON, later: () => 1, cancelLater: () => { } } as unknown as RoomTransport), element = document.createElement("div");
    document.body.append(element);
    const root = createRoot(element), done = vi.fn();
    cleanup = () => { act(() => root.unmount()); controller.stop(); element.remove(); };
    await act(async () => root.render(createElement(AddAgentForm, { controller, onClose: done, mode })));
    return { fetchJSON, controller, element, done };
}
const label = (element: HTMLElement, text: string) => Array.from(element.querySelectorAll("label")).find(item => item.firstChild?.textContent === text)!;
async function input(element: HTMLElement, text: string, value: string) { const node = label(element, text).querySelector("input")!; await act(async () => { Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(node, value); node.dispatchEvent(new Event("input", { bubbles: true })); }); }
for (const mode of ["create", "add_existing"] as const) {
    it.each([
        {description: "an empty applied set", applied: {}},
        {description: "no applied set", applied: null},
    ])(`${mode} explains why the choices are unavailable with $description`, async ({applied}) => {
        const configResult = Promise.resolve({revision: "r1", entries: [], templates: applied, plugins: {}, problems: []});
        const {element} = await mount([host], {configResult}, mode);
        const picker = label(element, "Template").querySelector("select")!;
        expect(picker.disabled).toBe(true);
        expect(picker.selectedOptions[0].text).toBe("Unavailable");
        const status = element.querySelector('[role="status"]')!;
        expect(status.textContent).toBe(
            "No app for agents is installed here. Install Codex, Claude Code, OpenCode, Copilot or Antigravity, then try again.",
        );
        expect(status.parentElement?.firstElementChild).toBe(status);
        expect(element.querySelector<HTMLButtonElement>('button[type="submit"]')!.disabled).toBe(true);
    });

    it.each([true, false])(`${mode} lists unavailable templates with their reasons (%s available)`, async available => {
        const claude = available ? adapter : unavailable(adapter, noModels);
        const configResult = Promise.resolve({
            revision: "r1", entries: [], plugins: {}, problems: [],
            templates: {first: templates.first, second: templates.second, third: templates.second, fourth: templates.first, absent: {adapter: "opencode-service"}},
        });
        const {element} = await mount([hostWith(claude, unavailable(codex, signedOut))], {configResult}, mode);
        const picker = label(element, "Template").querySelector("select")!;
        expect(picker.disabled).toBe(false);
        expect(Array.from(picker.options, option => [option.text, option.disabled])).toEqual(available ? [
            ["second", false], ["third", false], [`first · ${signedOut}`, true], [`fourth · ${signedOut}`, true],
        ] : [
            ["Choose a template", true], [`first · ${signedOut}`, true], [`second · ${noModels}`, true],
            [`third · ${noModels}`, true], [`fourth · ${signedOut}`, true],
        ]);
        expect(picker.value).toBe(available ? "second" : "");
        expect(element.querySelector('[role="status"]')!.textContent).toBe(available ? "" : "No template uses an app on this machine.");
        expect(element.querySelector(".agent-app")!.textContent).toBe(available ? "App: Claude Code" : "App: Unavailable");
    });

    it(`${mode} unchooses a lost app without replacing it with another available app`, async () => {
        const pending = {hostResult: Promise.resolve({hosts: [hostWith(adapter, unavailable(codex, signedOut))]})};
        const {element, controller} = await mount([], pending, mode);
        const update = async (...adapters: HostAdapter[]) => {
            pending.hostResult = Promise.resolve({hosts: [hostWith(...adapters)]});
            await act(async () => controller.workers.refreshHosts());
        };
        const picker = label(element, "Template").querySelector("select")!;
        const submit = element.querySelector<HTMLButtonElement>('button[type="submit"]')!;
        await input(element, "Name", "Ada");
        const dependent = label(element, mode === "create" ? "Model" : "Conversation").querySelector("select")!;
        if (mode === "add_existing") await act(async () => {
            dependent.value = "native_1";
            dependent.dispatchEvent(new Event("change", {bubbles: true}));
        });
        expect(submit.disabled).toBe(false);
        await update(adapter, codex);
        expect(picker.value).toBe("second");
        await update(unavailable(adapter, noModels), codex);
        expect(picker.value).toBe("");
        expect(picker.selectedOptions[0].text).toBe("Choose a template");
        expect(picker.disabled).toBe(false);
        expect(dependent.disabled).toBe(true);
        expect(dependent.value).toBe("");
        expect(element.querySelector(".agent-app")!.textContent).toBe("App: Unavailable");
        expect(submit.disabled).toBe(true);
        await update(unavailable(adapter, noModels), codex);
        expect(picker.value).toBe("");
        await update(adapter, codex);
        expect(picker.value).toBe("second");
        expect(dependent.value).toBe(mode === "create" ? "listed" : "");
        expect(submit.disabled).toBe(mode === "add_existing");
    });

    async function readyForm() {
        const result = await mount([host], {}, mode);
        if (mode === "add_existing") {
            await act(async () => { const select = label(result.element, "Conversation").querySelector("select")!; select.value = "native_1"; select.dispatchEvent(new Event("change", { bubbles: true })); });
        }
        return result;
    }
    it.each(["a".repeat(65), "é".repeat(65), "😀".repeat(65), "agent\u0001name"])(`${mode} exposes the invalid name refusal: %s`, async value => {
        const { element, fetchJSON } = await readyForm();
        await input(element, "Name", value);
        const name = label(element, "Name").querySelector("input")!, primary = element.querySelector<HTMLButtonElement>('button[type="submit"]')!;
        const refusal = "Names must be 1–64 characters with no control characters.";
        expect(name.getAttribute("aria-invalid")).toBe("true");
        expect(name.title).toBe(refusal);
        expect(label(element, "Name").nextElementSibling?.textContent).toBe(refusal);
        expect(primary.disabled).toBe(true);
        expect(primary.closest(".disabled-reason")?.getAttribute("title")).toBe(refusal);
        await act(async () => element.querySelector("form")!.dispatchEvent(new Event("submit", { bubbles: true, cancelable: true })));
        expect(fetchJSON.mock.calls.filter(([path]) => path === "/api/v1/workers")).toEqual([]);
    });
    it(`${mode} clears invalid name presentation for valid and empty names`, async () => {
        const { element } = await readyForm();
        await input(element, "Name", "a".repeat(65));
        const name = label(element, "Name").querySelector("input")!, primary = element.querySelector<HTMLButtonElement>('button[type="submit"]')!;
        expect(name.getAttribute("aria-invalid")).toBe("true");
        for (const value of ["😀".repeat(64), ""]) {
            await input(element, "Name", value);
            expect(name.getAttribute("aria-invalid")).not.toBe("true");
            expect(name.getAttribute("title")).toBeNull();
            expect(Array.from(element.querySelectorAll('[role="alert"]')).every(line => !line.textContent)).toBe(true);
            expect(primary.closest(".disabled-reason")?.getAttribute("title") ?? null).toBeNull();
            expect(primary.disabled).toBe(value === "");
        }
    });
}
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
    expect(JSON.parse(String(post[1]!.body))).toEqual({ kind: "create", args: { host: "svc_h", template: "second", folder: "/project", model: "listed", effort: "high", autocompact: "auto", display_name: "Ada", description: "" }, idempotency_key: expect.any(String) });
    expect(element.textContent).toContain("Waiting for the agent manager");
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
    expect(element.textContent).not.toContain("Start new");
    await act(async () => element.querySelector("form")!.dispatchEvent(new Event("submit", { bubbles: true, cancelable: true })));
    const posts = fetchJSON.mock.calls.filter(([path]) => path === "/api/v1/workers");
    expect(posts).toHaveLength(2);
    expect(posts[1][1]).toEqual(posts[0][1]);
});
it.each([[[], "Managed agents are starting or not running. Check them in Settings."], [[host, { ...host, host_id: "svc_second" }], "More than one agent manager found. Can't choose yet."]] as const)("does not invent a host choice", async (hosts, text) => { const { element } = await mount([...hosts]); expect(element.querySelector('[role="status"]')?.textContent).toBe(text); expect(element.querySelector("form")).not.toBeNull(); expect(element.querySelector<HTMLButtonElement>('button[type="submit"]')!.disabled).toBe(true); expect(element.textContent).toContain("Cancel"); });

it.each(["hostResult", "configResult"] as const)("mounts the full form before %s answers and keeps its drafts and nodes", async key => {
    let resolve!: (value: unknown) => void;
    const pending = {[key]: new Promise<unknown>(done => { resolve = done; })};
    const {element, fetchJSON} = await mount([host], pending);
    const form = element.querySelector("form");
    expect(form).not.toBeNull();
    for (const text of ["Template", "Model", "Effort"]) {
        const select = label(element, text).querySelector("select")!;
        expect(select.disabled).toBe(true); expect(select.options[0].text).toBe("Loading…");
    }
    expect(label(element, "Folder").querySelector("input")!.disabled).toBe(true);
    expect(element.textContent).toContain("App: Loading…");
    expect(element.querySelector('[role="status"]')!.textContent).toBe("");
    await input(element,"Name","Retained name"); await input(element,"Description","Retained description");
    const name = label(element,"Name").querySelector("input");
    expect(fetchJSON.mock.calls.slice(0,2).map(([path])=>path)).toEqual(["/api/v1/hosts","/api/v1/config"]);
    await act(async()=>resolve(key === "hostResult" ? {hosts:[host]} : {revision:"r1",entries:[],templates,plugins:{},problems:[]}));
    expect(element.querySelector("form")).toBe(form);
    expect(label(element,"Name").querySelector("input")).toBe(name);
    expect(name!.value).toBe("Retained name");
    expect(label(element,"Description").querySelector("input")!.value).toBe("Retained description");
    expect(label(element,"Folder").querySelector("input")!.value).toBe("/project");
});

it("retries both reads after failure at five seconds and cancels its timer on close", async()=>{
    vi.useFakeTimers(); const warn=vi.spyOn(console,"warn").mockImplementation(()=>{});
    const failure=new Error("raw host failure"), pending:{hostResult:Promise<unknown>}={hostResult:Promise.reject(failure)};
    const {element,fetchJSON}=await mount([host],pending);
    expect(element.querySelector('[role="status"]')!.textContent).toBe("Couldn't load the agent choices. Trying again…");
    expect(warn.mock.calls.flat()).toContain(failure);
    await input(element,"Name","Preserved");
    pending.hostResult=Promise.resolve({hosts:[host]});
    await act(async()=>vi.advanceTimersByTimeAsync(4999)); expect(fetchJSON.mock.calls.filter(([path])=>!path.endsWith("/candidates:refresh"))).toHaveLength(2);
    await act(async()=>vi.advanceTimersByTimeAsync(1));
    expect(fetchJSON.mock.calls.filter(([path])=>path==="/api/v1/hosts")).toHaveLength(2);
    expect(fetchJSON.mock.calls.filter(([path])=>path==="/api/v1/config")).toHaveLength(2);
    expect(label(element,"Name").querySelector("input")!.value).toBe("Preserved");
    expect(element.querySelector('[role="status"]')!.textContent).toBe("");
    cleanup(); cleanup=()=>{}; expect(vi.getTimerCount()).toBe(0);
});

it("retries no-host but never many-host or no-template states",async()=>{
    vi.useFakeTimers();
    let mounted=await mount([]); expect(vi.getTimerCount()).toBe(1);
    cleanup();cleanup=()=>{}; expect(vi.getTimerCount()).toBe(0);
    mounted=await mount([host,{...host,host_id:"svc_two"}]); expect(vi.getTimerCount()).toBe(0);
    cleanup();cleanup=()=>{};
    mounted=await mount([{...host,report:{...host.report!,adapters:[]}}]);
    expect(mounted.element.querySelector('[role="status"]')!.textContent).toBe("No template uses an app on this machine.");
    expect(vi.getTimerCount()).toBe(0);
});

it("keeps the Effort row for models without efforts and explains empty Conversation choices",async()=>{
    const hosts = [{...host,report:{...host.report!,adapters:[{...adapter,models:[{model:"listed",efforts:[]}],candidates:[]}]}}];
    const {element}=await mount(hosts);
    const effort=label(element,"Effort").querySelector("select")!;
    expect(effort.disabled).toBe(true);expect(effort.options[0].text).toBe("Not offered by this model");
    await input(element,"Name","Ada");expect(element.querySelector<HTMLButtonElement>('button[type="submit"]')!.disabled).toBe(false);
    cleanup();
    const {element: existing} = await mount(hosts, {}, "add_existing");
    const conversation=label(existing,"Conversation").querySelector("select")!;
    expect(conversation.disabled).toBe(true);expect(conversation.options[0].text).toBe("No conversations to add");
    expect(label(existing,"Name").querySelector("input")!.value).toBe("");
});
it("Add existing requires a reported conversation and sends the template's manifest adapter", async () => {
    const { element, fetchJSON } = await mount([host], {}, "add_existing");
    expect(label(element, "Conversation").textContent).toContain("Existing work · /native");
    await input(element, "Name", "Ada");
    expect(element.querySelector<HTMLButtonElement>('button[type="submit"]')!.disabled).toBe(true);
    await act(async () => { const select = label(element, "Conversation").querySelector("select")!; select.value = "native_1"; select.dispatchEvent(new Event("change", { bubbles: true })); });
    await act(async () => element.querySelector("form")!.dispatchEvent(new Event("submit", { bubbles: true, cancelable: true })));
    const post = fetchJSON.mock.calls.find(([path]) => path === "/api/v1/workers")!;
    expect(JSON.parse(String(post[1]!.body))).toEqual({ kind: "add_existing", args: { host: "svc_h", template: "second", adapter: "claude-stream-json", conversation: "native_1", autocompact: "auto", display_name: "Ada", description: "" }, idempotency_key: expect.any(String) });
});
it("host loss after admission keeps the original pending command and frozen entry", async () => {
    const { element, fetchJSON, controller } = await mount();
    await input(element, "Name", "Ada");
    await act(async () => element.querySelector("form")!.dispatchEvent(new Event("submit", { bubbles: true, cancelable: true })));
    const previous = fetchJSON.getMockImplementation()!;
    fetchJSON.mockImplementation((path, init) => path === "/api/v1/hosts" ? Promise.resolve({ hosts: [] }) : previous(path, init));
    await act(async () => controller.workers.refreshHosts());
    expect(element.textContent).toContain("Waiting for the agent manager");
    expect(label(element, "Name").querySelector("input")!.disabled).toBe(false);
    expect(label(element, "Name").querySelector("input")!.closest("fieldset")!.disabled).toBe(true);
    expect(fetchJSON.mock.calls.filter(([path]) => path === "/api/v1/workers")).toHaveLength(1);
});

it("capability replacement cannot unmount an admitted entry",async()=>{
 const {element,fetchJSON,controller}=await mount([hostWith(adapter, unavailable(codex, signedOut))]);await input(element,"Name","Ada");
 await act(async()=>element.querySelector("form")!.dispatchEvent(new Event("submit",{bubbles:true,cancelable:true})));
 const previous=fetchJSON.getMockImplementation()!;
 fetchJSON.mockImplementation((path,init)=>path==="/api/v1/hosts"?Promise.resolve({hosts:[{...host,report:{default_folder:"/new",adapters:[]}}]}):previous(path,init));
 await act(async()=>controller.workers.refreshHosts());
 expect(element.textContent).toContain("Creating Ada… Waiting for the agent manager");expect(label(element,"Folder").querySelector("input")!.value).toBe("/project");
 const picker = label(element, "Template").querySelector("select")!;
 expect(picker.value).toBe("second");
 expect(Array.from(picker.options, option => [option.text, option.disabled])).toEqual([["second", false], [`first · ${signedOut}`, true]]);
});

it.each(["create","add_existing"] as const)("seam %s Description counts code points and disables with exact refusal",async mode=>{
 const {element,fetchJSON}=await mount([host],{},mode);
 await input(element,"Name","Ada");
 if(mode==="add_existing") await act(async()=>{const select=label(element,"Conversation").querySelector("select")!;select.value="native_1";select.dispatchEvent(new Event("change",{bubbles:true}));});
 const primary=element.querySelector<HTMLButtonElement>('button[type="submit"]')!;
 await input(element,"Description","😀".repeat(4096));expect(primary.disabled).toBe(false);
 await input(element,"Description","😀".repeat(4097));expect(primary.disabled).toBe(true);
 const description=label(element,"Description").querySelector("input")!;
 expect(description.getAttribute("aria-invalid")).toBe("true");
 expect(description.title).toBe("Descriptions can be at most 4096 characters.");
 expect(label(element, "Description").nextElementSibling?.textContent).toBe("Descriptions can be at most 4096 characters.");
 await act(async()=>element.querySelector("form")!.dispatchEvent(new Event("submit",{bubbles:true,cancelable:true})));
 expect(fetchJSON.mock.calls.filter(([path])=>path==="/api/v1/workers")).toEqual([]);
});
it.each(["create","add_existing"] as const)("seam %s has its fixed fields without a switch",async mode=>{
 const {element}=await mount([host],{},mode);
 expect(Array.from(element.querySelectorAll("label")).map(item=>item.firstChild?.textContent)).toEqual(mode==="create"?["Template","Model","Effort","Auto-compact","Compact at (tokens)","Folder","Name","Description"]:["Template","Conversation","Auto-compact","Compact at (tokens)","Name","Description"]);
});

it("seam add_existing pending dialog uses Creating name",async()=>{
 const {element}=await mount([host],{},"add_existing");await input(element,"Name","Ada");
 await act(async()=>{const select=label(element,"Conversation").querySelector("select")!;select.value="native_1";select.dispatchEvent(new Event("change",{bubbles:true}));});
 await act(async()=>element.querySelector("form")!.dispatchEvent(new Event("submit",{bubbles:true,cancelable:true})));
 expect(element.textContent).toContain("Creating Ada…");
});

// The native-browser case checks pixels; this checks the layout cause in both forms.
it.each(["create", "add_existing"] as const)("%s footer does not stretch Cancel around the refusal wrapper", async mode => {
 const {element} = await mount([host], {}, mode);
 element.className = "ui-dialog add-agent";
 const sheet = document.createElement("style");
 const moduleURL = import.meta.url;
 sheet.textContent = readFileSync(new URL("./styles.css", moduleURL), "utf8");
 document.head.append(sheet);
 try {
  const actions = element.querySelector<HTMLElement>(".dialog-actions")!;
  expect(getComputedStyle(actions).display).toBe("flex");
  expect(getComputedStyle(actions).alignItems).toBe("center");
  await input(element, "Name", "a".repeat(65));
  expect(getComputedStyle(actions).alignItems).toBe("center");
  expect(actions.querySelector(".disabled-reason")?.getAttribute("title")).toBe("Names must be 1–64 characters with no control characters.");
  const outside = document.createElement("div"); outside.className = "dialog-actions"; document.body.append(outside);
  try {expect(getComputedStyle(outside).alignItems).not.toBe("center");} finally {outside.remove();}
 } finally {sheet.remove();}
});

it.each(["create", "add_existing"] as const)("%s reserves auto-compact and both detail validation lines from the first frame", async mode => {
    const {element} = await mount([host], {}, mode);
    const lines = Array.from(element.querySelectorAll<HTMLElement>('[role="alert"]'));
    expect(lines).toHaveLength(3);
    expect(lines.map(line => line.textContent)).toEqual(["", "", ""]);
    for (const line of lines) expect(line.classList.contains("agent-choice-status")).toBe(true);
    await input(element, "Name", "n".repeat(65));
    await input(element, "Description", "x".repeat(4097));
    expect(lines.map(line => line.textContent)).toEqual([
        "",
        "Names must be 1–64 characters with no control characters.",
        "Descriptions can be at most 4096 characters."
    ]);
    await input(element, "Name", "Reviewer");
    await input(element, "Description", "");
    expect(Array.from(element.querySelectorAll('[role="alert"]'))).toEqual(lines);
    expect(lines.map(line => line.textContent)).toEqual(["", "", ""]);
});

it("pins the failed-create result outside choices and before actions", async () => {
    const {element, fetchJSON} = await mount();
    expect(element.querySelector(".add-agent-result")).toBeNull();
    await input(element, "Name", "Ada");
    const original = fetchJSON.getMockImplementation()!;
    fetchJSON.mockImplementation(async (path, init) => path === "/api/v1/workers" ? Promise.reject(new TransportResponseLostError()) : original(path, init));
    const content = element.querySelector<HTMLElement>(".add-agent-content")!;
    content.scrollTop = 80;
    await act(async () => element.querySelector("form")!.dispatchEvent(new Event("submit", {bubbles: true, cancelable: true})));
    const alert = Array.from(element.querySelectorAll('[role="alert"]')).find(node => node.textContent)!;
    expect(alert).toBeDefined();
    expect(content.contains(alert)).toBe(false);
    const result = element.querySelector(".add-agent-result")!;
    expect(result?.contains(alert)).toBe(true);
    expect(result?.previousElementSibling).toBe(content);
    expect(result?.nextElementSibling?.classList.contains("dialog-actions")).toBe(true);
    expect(element.querySelector("form")!.lastElementChild?.classList.contains("dialog-actions")).toBe(true);
    expect(content.scrollTop).toBe(80);
});

it("pins the command status in the same conditional result region", async () => {
    const {element} = await mount();
    await input(element, "Name", "Ada");
    await act(async () => element.querySelector("form")!.dispatchEvent(new Event("submit", {bubbles: true, cancelable: true})));
    const result = element.querySelector(".add-agent-result");
    expect(result?.textContent).toContain("Creating Ada…");
    expect(element.querySelector(".add-agent-content")!.textContent).not.toContain("Creating Ada…");
    expect(result?.nextElementSibling?.classList.contains("dialog-actions")).toBe(true);
});
