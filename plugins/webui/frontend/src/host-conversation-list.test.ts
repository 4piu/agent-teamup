// @vitest-environment jsdom
import { createElement, act } from "react";
import { createRoot } from "react-dom/client";
import { afterEach, expect, it, vi } from "vitest";
import { AddAgentForm } from "./add-agent";
import { clearRemoval } from "./member-row-state";
import { RoomController } from "./state";
import type { RoomTransport } from "./transport";
import type { HostAdapter, Member, WorkerHost } from "./types";
const adapter = (candidates: HostAdapter["candidates"], remove_options: HostAdapter["remove_options"] = ["keep"]): HostAdapter => ({ adapter: "codex-app-server", available: true, capabilities: {compact: false, stop_task: false, change_model: true}, models: [{ model: "listed", efforts: [] }], default_model: "listed", default_effort: null, remove_options, candidates } as unknown as HostAdapter);
const hostWith = (...candidates: string[]): WorkerHost => ({ host_id: "svc_h", display_name: "Local", report: { default_folder: "/project", adapters: [adapter(candidates.map(id => ({ conversation: id, title: id, folder: "/native" })))] }, reported_at: "2026-10-29T14:00:00Z" });
const templates = { codex: { adapter: "codex-app-server", model: "listed" } };
let cleanup = () => { };
afterEach(() => { cleanup(); vi.restoreAllMocks(); });
async function mount(refresh: () => unknown, mode: "create" | "add_existing" = "add_existing") {
    let hosts = [hostWith("c1", "c2")];
    const fetchJSON = vi.fn(async (path: string): Promise<unknown> => {
        if (path === "/api/v1/hosts") return { hosts };
        if (path === "/api/v1/config") return { revision: "r1", entries: [], templates, plugins: {}, problems: [] };
        if (path === "/api/v1/hosts/svc_h/candidates:refresh") return refresh();
        throw new Error(path);
    });
    const controller = new RoomController({ fetchJSON, later: () => 1, cancelLater: () => { } } as unknown as RoomTransport), element = document.createElement("div");
    document.body.append(element);
    const root = createRoot(element);
    cleanup = () => { act(() => root.unmount()); controller.stop(); element.remove(); };
    await act(async () => root.render(createElement(AddAgentForm, { controller, onClose: () => { }, mode })));
    return { fetchJSON, controller, element, setHosts: (next: WorkerHost[]) => { hosts = next; } };
}
const select = (element: HTMLElement) => Array.from(element.querySelectorAll("label")).find(item => item.firstChild?.textContent === "Conversation")!.querySelector("select")!;
const refreshCalls = (fetchJSON: ReturnType<typeof vi.fn>) => fetchJSON.mock.calls.filter(call => call[0] === "/api/v1/hosts/svc_h/candidates:refresh");
it.each(["create", "add_existing"] as const)("%s asks for a fresh list once per opening, as a POST", async mode => {
    const { fetchJSON, controller } = await mount(() => undefined, mode);
    await act(async () => { await controller.workers.refreshHosts(); });
    expect(refreshCalls(fetchJSON)).toHaveLength(1);
    expect(refreshCalls(fetchJSON)[0][1]).toMatchObject({ method: "POST" });
    cleanup();
    const reopened = await mount(() => undefined, mode);
    expect(refreshCalls(reopened.fetchJSON)).toHaveLength(1);
});
it("a pending or failed refresh adds no status in Create", async () => {
    let reject!: (error: Error) => void;
    const pending = new Promise<void>((_, refuse) => { reject = refuse; });
    const {element, fetchJSON} = await mount(() => pending, "create");
    const status = element.querySelector(".agent-choice-status[role=status]")!;
    expect(status.textContent).toBe("");
    expect(refreshCalls(fetchJSON)).toHaveLength(1);
    await act(async () => reject(new Error("409")));
    expect(status.textContent).toBe("");
});
it("replaces the choices on a host hint, keeps a still-listed choice and unchooses a removed one", async () => {
    const { controller, element, setHosts } = await mount(() => undefined);
    const choose = async (value: string) => act(async () => { select(element).value = value; select(element).dispatchEvent(new Event("change", { bubbles: true })); });
    await choose("c1");
    setHosts([hostWith("c0", "c1")]);
    await act(async () => { await controller.workers.refreshHosts(); });
    expect(Array.from(select(element).options).map(option => option.value)).toEqual(["", "c0", "c1"]);
    expect(select(element).value).toBe("c1");
    setHosts([hostWith("c0")]);
    await act(async () => { await controller.workers.refreshHosts(); });
    expect(select(element).value).toBe("");
});
it("says the list may be out of date when the request is refused, and stays usable", async () => {
    const { element } = await mount(() => { throw new Error("409"); });
    expect(element.querySelector(".agent-choice-status[role=status]")!.textContent).toBe("The conversation list may be out of date.");
    expect(select(element).disabled).toBe(false);
});
it("shows no warning when the request is answered", async () => {
    const { element } = await mount(() => undefined);
    expect(element.querySelector(".agent-choice-status[role=status]")!.textContent).toBe("");
});
it("Clear uses the worker's offer and keeps the conversation when no offer is reported", () => {
    const member = { worker: { host_id: "svc_h", adapter: "codex-app-server" } } as unknown as Member;
    const archiving: WorkerHost = { ...hostWith(), report: { default_folder: "/p", adapters: [adapter([], ["keep", "archive"])] } };
    expect(clearRemoval(member, [archiving])).toBe("archive");
    expect(clearRemoval(member, [hostWith()])).toBe("keep");
    expect(clearRemoval(member, [])).toBe("keep");
});
