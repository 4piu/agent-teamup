// @vitest-environment jsdom
import { act } from "react";
import { createRoot } from "react-dom/client";
import { afterEach, expect, it, vi } from "vitest";
import { WorkerCommandForm, WorkerCommandStatus, workerFailure } from "./worker-ui";
import { RoomController } from "./state";
import { HTTPError, TransportResponseLostError, type RoomTransport } from "./transport";
import type { WorkerCommand } from "./types";
let cleanup = () => { };
afterEach(() => cleanup());
const command: WorkerCommand = { command_id: "wcmd_r", member_id: "mem_a", kind: "remove", args: { conversation: "keep" }, sender: { kind: "operator", member_id: null }, state: "failed", result_text: "Could not stop the process.", created_at: "2026-10-29T14:00:00Z", finished_at: "2026-10-29T14:00:01Z" };
it("room refusal wording is verbatim", () => { expect(workerFailure(new HTTPError(409, { error: { code: "host_offline", message: "Host offline" } }))).toBe("Host offline"); });
it("a failed Remove stays on the same command, never offers page retry, and closes on its later done result", async () => {
    const fetchJSON = vi.fn(async () => command), controller = new RoomController({ fetchJSON, later: () => 1, cancelLater: () => { } } as unknown as RoomTransport), element = document.createElement("div"), root = createRoot(element), done = vi.fn();
    document.body.append(element);
    cleanup = () => { act(() => root.unmount()); controller.stop(); element.remove(); };
    await act(async () => root.render(<WorkerCommandForm memberID="mem_a" kind="remove" args={{ conversation: "keep" }} controller={controller} onDone={done} label="Remove from room" removing="Ada"/>));
    await act(async () => element.querySelector("form")!.dispatchEvent(new Event("submit", { bubbles: true, cancelable: true })));
    expect(element.textContent).toContain("Removing Ada: Could not stop the process.");
    expect(element.querySelector<HTMLButtonElement>('button[type="submit"]')!.disabled).toBe(true);
    expect(done).not.toHaveBeenCalled();
    await act(async () => element.querySelector("form")!.dispatchEvent(new Event("submit", { bubbles: true, cancelable: true })));
    expect(fetchJSON.mock.calls.filter(call => (call as unknown[])[1] !== undefined)).toHaveLength(1);
    fetchJSON.mockResolvedValue({ ...command, state: "done" });
    await act(async () => controller.workers.refreshExact("mem_a", "wcmd_r"));
    expect(done).toHaveBeenCalledOnce();
});
it("a lost Pause admission retries the same body and key", async () => {
    let lost = true;
    const fetchJSON = vi.fn(async (path: string, init?: RequestInit) => { if (init?.method === "POST" && lost)
        throw new TransportResponseLostError(); return { ...command, kind: "pause", state: "done" }; });
    const controller = new RoomController({ fetchJSON, later: () => 1, cancelLater: () => { } } as unknown as RoomTransport), element = document.createElement("div"), root = createRoot(element);
    document.body.append(element);
    cleanup = () => { act(() => root.unmount()); controller.stop(); element.remove(); };
    await act(async () => root.render(<WorkerCommandForm memberID="mem_a" kind="pause" args={{}} controller={controller} onDone={() => { }} label="Pause room delivery"/>));
    await act(async () => element.querySelector("form")!.dispatchEvent(new Event("submit", { bubbles: true, cancelable: true })));
    expect(element.textContent).toContain("Retry the same change");
    lost = false;
    await act(async () => element.querySelector("form")!.dispatchEvent(new Event("submit", { bubbles: true, cancelable: true })));
    const posts = fetchJSON.mock.calls.filter(([, init]) => init?.method === "POST");
    expect(posts).toHaveLength(2);
    expect(posts[1][1]).toEqual(posts[0][1]);
});
it("Remove unknown shows its result and model changes show their pending operation", async () => {
    const element = document.createElement("div"), root = createRoot(element);
    document.body.append(element);
    cleanup = () => { act(() => root.unmount()); element.remove(); };
    await act(async () => root.render(<WorkerCommandStatus command={{ ...command, state: "unknown" }} removing="Ada"/>));
    expect(element.textContent).toBe(command.result_text);
    expect(element.textContent).not.toContain("unknown");
    await act(async () => root.render(<WorkerCommandStatus command={{ ...command, kind: "change_model", state: "pending" }}/>));
    expect(element.textContent).toContain("Changing model… Waiting for the host ·");
});
it("a disabled model form cannot send an invalid choice through submit", async () => {
    const fetchJSON = vi.fn(), controller = new RoomController({ fetchJSON } as unknown as RoomTransport), element = document.createElement("div"), root = createRoot(element);
    document.body.append(element);
    cleanup = () => { act(() => root.unmount()); controller.stop(); element.remove(); };
    await act(async () => root.render(<WorkerCommandForm memberID="mem_a" kind="change_model" args={{ model: "", effort: null }} controller={controller} onDone={() => { }} label="Change model" disabled/>));
    await act(async () => element.querySelector("form")!.dispatchEvent(new Event("submit", { bubbles: true, cancelable: true })));
    expect(fetchJSON).not.toHaveBeenCalled();
});

it.each(["remove", "start"] as const)("%s initial focus keeps the safe Remove target scoped", async (kind) => {
    const controller = new RoomController({} as RoomTransport), element = document.createElement("div"), root = createRoot(element);
    document.body.append(element);
    cleanup = () => { act(() => root.unmount()); controller.stop(); element.remove(); };
    await act(async () => root.render(<WorkerCommandForm memberID="mem_a" kind={kind} args={{}} controller={controller} onDone={() => { }} label="Confirm"><input aria-label="Existing form focus" autoFocus={kind !== "remove"}/></WorkerCommandForm>));
    const cancel = Array.from(element.querySelectorAll("button")).find(button => button.textContent === "Cancel")!;
    expect(cancel.autofocus).toBe(kind === "remove");
    expect(document.activeElement).toBe(kind === "remove" ? cancel : element.querySelector("input"));
});

it.each(["create","add_existing","remove","clear","compact","change_model","pause","resume","start","stop","stop_task"] as const)("seam unknown %s shows exact result_text",async kind=>{
 const element=document.createElement("div"),root=createRoot(element);document.body.append(element);
 cleanup=()=>{act(()=>root.unmount());element.remove();};
 const result_text="Host says: inspect session α.";
 await act(async()=>root.render(<WorkerCommandStatus command={{...command,kind,state:"unknown",result_text}} removing={kind==="remove"?"Ada":undefined}/>));
 expect(element.textContent).toBe(result_text);
});
