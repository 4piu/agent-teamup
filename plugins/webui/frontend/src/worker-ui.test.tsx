// @vitest-environment jsdom
import { act } from "react";
import { createRoot } from "react-dom/client";
import { afterEach, expect, it, vi } from "vitest";
import { autocompactChoice, WorkerCommandForm, WorkerCommandStatus, workerFailure } from "./worker-ui";
import { RoomController } from "./state";
import { HTTPError, TransportResponseLostError, type RoomTransport } from "./transport";
import type { WorkerCommand } from "./types";
import { WorkerCardCommands } from "./member-runtime";
import type { Member } from "./types";
let cleanup = () => { };
it("W3b auto-compact accepts default and inclusive bounds, rejecting non-integer syntax", () => {
    const range = {min: 100000, max: 1000000};
    expect(autocompactChoice("auto", "", range)).toEqual({value: "auto"});
    for (const value of [range.min, range.max]) expect(autocompactChoice("limit", String(value), range)).toEqual({value});
    for (const text of ["99999", "1000001", "", "1e5", "100000.5", "-1", "abc"]) expect(autocompactChoice("limit", text, range)).toHaveProperty("problem");
    expect(autocompactChoice("", "", range)).toHaveProperty("problem");
});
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

it("W3 card expires a hinted result after ten seconds and clears its timer on unmount", async () => {
    vi.useFakeTimers();
    vi.setSystemTime(1000);
    let current = {...command, kind: "start" as const, state: "pending" as const} as WorkerCommand;
    const fetchJSON = vi.fn(async (path: string) => ({items: path.includes("open-commands") ? [] : [current], has_more: false}));
    const controller = new RoomController({fetchJSON, cancelLater: () => {}} as unknown as RoomTransport);
    const element = document.createElement("div"), root = createRoot(element);
    document.body.append(element);
    let unmounted = false;
    cleanup = () => {if (!unmounted) act(() => root.unmount()); controller.stop(); element.remove(); vi.useRealTimers();};
    await controller.workers.refreshLatest("mem_a");
    await act(async () => root.render(<WorkerCardCommands member={{id: "mem_a"} as Member} controller={controller}/>));
    expect(element.querySelector('[role="alert"]')).toBeNull();
    current = {...current, state: "refused", result_text: "The worker is already running."};
    await act(async () => {controller.workers.commandEvent("mem_a", current.command_id); await controller.workers.refreshLatest("mem_a");});
    expect(element.querySelector('[role="alert"]')?.textContent).toBe("Start · Refused: The worker is already running.");
    await act(async () => vi.advanceTimersByTime(9999));
    expect(element.querySelector('[role="alert"]')).not.toBeNull();
    await act(async () => vi.advanceTimersByTime(1));
    expect(element.querySelector('[role="alert"]')).toBeNull();
    current = {...current, command_id: "wcmd_next", state: "unknown"};
    await act(async () => {controller.workers.commandEvent("mem_a", current.command_id); await controller.workers.refreshLatest("mem_a");});
    expect(element.querySelector('[role="alert"]')?.getAttribute("data-tone")).toBe("warning");
    expect(vi.getTimerCount()).toBe(1);
    await act(async () => root.unmount()); unmounted = true;
    expect(vi.getTimerCount()).toBe(0);
});

it("W3 history pages twenty at a time, retains older commands on hints and shows only host undo wording", async () => {
    const items: WorkerCommand[] = Array.from({length: 25}, (_, index) => ({...command, command_id: `wcmd_${25 - index}`, kind: "clear", result_text: `Result ${25 - index}`}));
    items[0] = {...items[0], result: {type: "undo", undone: [], not_undone: [{step: "retire old conversation", reason: "app refused", detail: "diagnostics only"}]}};
    let newest: WorkerCommand | undefined;
    const fetchJSON = vi.fn(async (path: string) => {
        if (path.includes("open-commands")) return {items: [], has_more: false};
        if (path.endsWith("?limit=1")) return {items: [newest ?? items[0]], has_more: false};
        if (path.includes("&before=")) return {items: items.slice(20), has_more: false};
        return {items: newest ? [newest, ...items.slice(0, 19)] : items.slice(0, 20), has_more: true};
    });
    const controller = new RoomController({fetchJSON, cancelLater: () => {}} as unknown as RoomTransport);
    const element = document.createElement("div"), root = createRoot(element);
    document.body.append(element);
    cleanup = () => {act(() => root.unmount()); controller.stop(); element.remove();};
    await act(async () => root.render(<WorkerCardCommands member={{id: "mem_a"} as Member} controller={controller}/>));
    expect(fetchJSON).not.toHaveBeenCalled();
    await act(async () => element.querySelector("button")!.click());
    expect(element.querySelectorAll("li")).toHaveLength(20);
    expect(element.textContent).toContain("Clear conversation · Failed");
    expect(element.textContent).toContain("by the command line");
    expect(element.textContent).not.toContain("Couldn't undo:");
    expect(element.textContent).toContain("Result 25");
    expect(element.textContent).not.toContain("diagnostics only");
    await act(async () => [...element.querySelectorAll("button")].find(button => button.textContent === "Show more")!.click());
    expect(element.querySelectorAll("li")).toHaveLength(25);
    expect(element.textContent).not.toContain("Show more");
    expect(fetchJSON.mock.calls.some(([path]) => path.endsWith("?limit=20&before=wcmd_6"))).toBe(true);
    newest = {...command, command_id: "wcmd_26", kind: "start", state: "done", sender: {kind: "member", member_id: "mem_removed"}};
    await act(async () => {controller.workers.commandEvent("mem_a", newest!.command_id); await controller.workers.refreshLatest("mem_a");});
    expect(element.querySelectorAll("li")).toHaveLength(26);
    expect(element.querySelector("li")!.textContent).toContain("Start · Done");
    expect(element.querySelector("li")!.textContent).toContain("by a removed member");
    expect(element.textContent).toContain("Result 1");
});

it("W3 history keeps its button after a failed read and can reopen an empty history", async () => {
    const fetchJSON = vi.fn().mockRejectedValueOnce(new Error("Read failed")).mockResolvedValue({items: [], has_more: false});
    const controller = new RoomController({fetchJSON, cancelLater: () => {}} as unknown as RoomTransport);
    const element = document.createElement("div"), root = createRoot(element);
    document.body.append(element);
    cleanup = () => {act(() => root.unmount()); controller.stop(); element.remove();};
    await act(async () => root.render(<WorkerCardCommands member={{id: "mem_a"} as Member} controller={controller}/>));
    await act(async () => element.querySelector("button")!.click());
    expect(element.querySelector('[role="alert"]')?.textContent).toBe("Couldn't load the history. Something went wrong on this page. Reload it.");
    expect(element.querySelector("button")!.textContent).toBe("History");
    await act(async () => element.querySelector("button")!.click());
    await act(async () => element.querySelector("button")!.click());
    expect(element.textContent).toContain("No commands yet.");
    expect(element.querySelector('[role="alert"]')).toBeNull();
});

it("W3 History omits null, empty and whitespace result lines and preserves nonempty wording", async () => {
    const values = [null, "", "  \t ", "  Verbatim host result.  "];
    const fetchJSON = vi.fn(async () => ({items: values.map((result_text, index) => ({...command, command_id: `wcmd_${index}`, result_text})), has_more: false}));
    const controller = new RoomController({fetchJSON, cancelLater: () => {}} as unknown as RoomTransport);
    const element = document.createElement("div"), root = createRoot(element);
    document.body.append(element);
    cleanup = () => {act(() => root.unmount()); controller.stop(); element.remove();};
    await act(async () => root.render(<WorkerCardCommands member={{id: "mem_a"} as Member} controller={controller}/>));
    await act(async () => element.querySelector("button")!.click());
    const rows = [...element.querySelectorAll("li")];
    expect(rows.map(row => row.querySelectorAll(":scope > p").length)).toEqual([2, 2, 2, 3]);
    expect(rows[3].querySelector("p:last-child")!.textContent).toBe(values[3]);
});

it.each(["forbidden", "no_host", "host_not_connected", "host_offline", "name_taken", "unknown_value", "input_invalid", "adapter_unavailable", "conversation_in_room", "byoc_worker", "not_found", "member_removed"])("PLAINWORDS P-3 shows the room's reviewed %s sentence",code=>{
 expect(workerFailure(new HTTPError(400,{error:{code,message:"Written for a person."}}))).toBe("Written for a person.");
});
it.each(["invalid_request", "internal_error", "future_code"])("PLAINWORDS P-3 maps unreviewed %s",code=>{
 expect(workerFailure(new HTTPError(400,{error:{code,message:"internal value is invalid"}}))).toBe("The room didn't accept this. Check what you entered and try again.");
});

it("M-7 a busy-worker form closes once the room admits the command; an idle one waits for done", async () => {
    const pending = { ...command, kind: "change_model" as const, state: "pending" as const, result_text: null, finished_at: null };
    for (const [closeOnAdmission, calls] of [[true, 1], [false, 0]] as const) {
        const fetchJSON = vi.fn().mockResolvedValue(pending), controller = new RoomController({ fetchJSON } as unknown as RoomTransport), element = document.createElement("div"), root = createRoot(element), onDone = vi.fn();
        document.body.append(element);
        await act(async () => root.render(<WorkerCommandForm memberID="mem_a" kind="change_model" args={{ model: "m", effort: null }} controller={controller} onDone={onDone} label="Change model" closeOnAdmission={closeOnAdmission}/>));
        await act(async () => element.querySelector("form")!.dispatchEvent(new Event("submit", { bubbles: true, cancelable: true })));
        expect(onDone).toHaveBeenCalledTimes(calls);
        act(() => root.unmount()); controller.stop(); element.remove();
    }
});
