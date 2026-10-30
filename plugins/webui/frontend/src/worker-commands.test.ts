import { describe, expect, it, vi } from "vitest";
import { WorkerCommands } from "./worker-commands";
import type { WorkerCommand } from "./types";
import type { RoomTransport } from "./transport";
const command = (id = "wcmd_1", state: WorkerCommand["state"] = "pending"): WorkerCommand => ({ command_id: id, member_id: "mem_a", kind: "remove", args: { conversation: "keep" }, sender: { kind: "operator", member_id: null }, state, result_text: state === "failed" ? "Could not stop the process." : null, created_at: "2026-10-29T14:00:00Z", finished_at: state === "pending" ? null : "2026-10-29T14:00:01Z" });
function setup() { const fetchJSON = vi.fn<(path: string, init?: RequestInit) => Promise<unknown>>(); return { fetchJSON, owner: new WorkerCommands({ fetchJSON } as unknown as RoomTransport) }; }
describe("W3 command results and history", () => {
    it("only a hint's new adverse terminal result starts the ten-second clock", async () => {
        let now = 1000;
        let current = command("wcmd_1", "failed");
        const fetchJSON = vi.fn(async (path: string) => ({items: path.includes("open-commands") ? [] : [current], has_more: false}));
        const owner = new WorkerCommands({fetchJSON} as unknown as RoomTransport, undefined, undefined, () => now);
        await owner.refreshLatest("mem_a");
        expect(owner.current().results.mem_a).toBeUndefined();
        owner.commandEvent("mem_a", "wcmd_1");
        await owner.refreshLatest("mem_a");
        expect(owner.current().results.mem_a).toBeUndefined();
        current = command("wcmd_2", "pending");
        await owner.refreshLatest("mem_a");
        current = command("wcmd_2", "failed");
        owner.commandEvent("mem_a", "wcmd_2");
        await owner.refreshLatest("mem_a");
        expect(owner.current().results.mem_a).toEqual({command: current, expiresAt: 11000});
        now = 5000;
        owner.commandEvent("mem_a", "wcmd_2");
        await owner.refreshLatest("mem_a");
        expect(owner.current().results.mem_a.expiresAt).toBe(11000);
        current = command("wcmd_3", "unknown");
        owner.commandEvent("mem_a", "wcmd_3");
        await owner.refreshLatest("mem_a");
        expect(owner.current().results.mem_a.expiresAt).toBe(15000);
        current = command("wcmd_4", "done");
        owner.commandEvent("mem_a", "wcmd_4");
        await owner.refreshLatest("mem_a");
        expect(owner.current().results.mem_a.command.command_id).toBe("wcmd_3");
        owner.stop();
    });
    it("history uses twenty-item pages and encodes the before cursor", async () => {
        const {owner, fetchJSON} = setup();
        const page = {items: [command()], has_more: true};
        fetchJSON.mockResolvedValue(page);
        expect(await owner.history("mem_a")).toEqual(page);
        await owner.history("mem_a", "wcmd_1/next");
        expect(fetchJSON.mock.calls.map(([path]) => path)).toEqual(["/api/v1/workers/mem_a/commands?limit=20", "/api/v1/workers/mem_a/commands?limit=20&before=wcmd_1%2Fnext"]);
        owner.stop();
    });
});
describe("P6 worker command owner", () => {
    it("uses nested Create response and exact args/key, with no adapter in Create", async () => { const { owner, fetchJSON } = setup(); fetchJSON.mockResolvedValue({ member_id: "mem_a", command: command() }); const args = { host: "svc_h", template: "coordinator", folder: "/work", model: "m", effort: null, autocompact: "auto" as const, display_name: "Ada", description: "" }; expect((await owner.create("create", args, "stable-key")).command.command_id).toBe("wcmd_1"); expect(fetchJSON.mock.calls[0][0]).toBe("/api/v1/workers"); expect(JSON.parse(String(fetchJSON.mock.calls[0][1]!.body))).toEqual({ kind: "create", args, idempotency_key: "stable-key" }); owner.stop(); });
    it("keeps the dialog's exact command when a newer latest command arrives", async () => { const { owner, fetchJSON } = setup(); fetchJSON.mockResolvedValue(command("wcmd_1", "failed")); const release = owner.watch("mem_a", "wcmd_1"); await vi.waitFor(() => expect(owner.current().commands.wcmd_1?.state).toBe("failed")); fetchJSON.mockResolvedValue({ items: [command("wcmd_2", "done")], has_more: false }); await owner.refreshLatest("mem_a"); expect(owner.current().latest.mem_a).toBe("wcmd_2"); expect(owner.current().commands.wcmd_1.state).toBe("failed"); release(); expect(owner.current().commands.wcmd_1).toBeUndefined(); owner.stop(); });
    it("replaces failed Remove with done for the same command ID after its hint", async () => { const { owner, fetchJSON } = setup(); fetchJSON.mockImplementation(async (path) => path === "/api/v1/workers/open-commands" ? { items: [], has_more: false } : path.endsWith("?limit=1") ? { items: [command("wcmd_1", "failed")], has_more: false } : command("wcmd_1", "failed")); const release = owner.watch("mem_a", "wcmd_1"); await vi.waitFor(() => expect(owner.current().commands.wcmd_1?.state).toBe("failed")); fetchJSON.mockImplementation(async (path) => path === "/api/v1/workers/open-commands" ? { items: [], has_more: false } : path.endsWith("?limit=1") ? { items: [command("wcmd_1", "done")], has_more: false } : command("wcmd_1", "done")); owner.commandEvent("mem_a", "wcmd_1"); await vi.waitFor(() => expect(owner.current().commands.wcmd_1.state).toBe("done")); expect(fetchJSON.mock.calls.some(([path]) => path === "/api/v1/workers/mem_a/commands/wcmd_1")).toBe(true); release(); owner.stop(); });
    it("coalesces hints during a read into one follow-up and ignores late teardown answers", async () => { const { owner, fetchJSON } = setup(); let resolve!: (value: unknown) => void; fetchJSON.mockImplementationOnce(() => new Promise(done => { resolve = done; })).mockResolvedValue({ hosts: [] }); const first = owner.refreshHosts(); void owner.refreshHosts(); void owner.refreshHosts(); expect(fetchJSON).toHaveBeenCalledTimes(1); resolve({ hosts: [] }); await first; expect(fetchJSON).toHaveBeenCalledTimes(2); let finish!: (value: unknown) => void; fetchJSON.mockImplementationOnce(() => new Promise(done => { finish = done; })); const pending = owner.refreshHosts(); owner.stop(); const view = owner.current(); finish({ hosts: [{ host_id: "svc_late" }] }); await pending; expect(owner.current()).toBe(view); });
    it("a late older latest read cannot downgrade a command already read as done", async () => { const { owner, fetchJSON } = setup(); let resolve!: (value: unknown) => void; fetchJSON.mockImplementationOnce(() => new Promise(done => { resolve = done; })).mockResolvedValue(command("wcmd_1", "done")); const pending = owner.refreshLatest("mem_a"), release = owner.watch("mem_a", "wcmd_1"); await vi.waitFor(() => expect(owner.current().commands.wcmd_1?.state).toBe("done")); resolve({ items: [command("wcmd_1", "pending")], has_more: false }); await pending; expect(owner.current().commands.wcmd_1.state).toBe("done"); release(); owner.stop(); });
    it("forwards lifecycle kinds unchanged and prunes commands for removed members", async () => { const { owner, fetchJSON } = setup(); fetchJSON.mockResolvedValue(command("wcmd_1", "done")); await owner.submit("mem_a", "pause", {}, "pause-key"); expect(JSON.parse(String(fetchJSON.mock.calls[0][1]!.body))).toEqual({ kind: "pause", args: {}, idempotency_key: "pause-key" }); owner.reconcileMembers(new Set()); expect(owner.current().commands).toEqual({}); owner.stop(); });
});

it("a failed command read uses the room's existing background-read notice and clears its own failure on success",async()=>{
 const fetchJSON=vi.fn().mockRejectedValueOnce(new Error("Read failed")).mockResolvedValue(command("wcmd_1","done"));
 const failed=vi.fn(),succeeded=vi.fn(),owner=new WorkerCommands({fetchJSON} as unknown as RoomTransport,failed,succeeded);
 await owner.refreshExact("mem_a","wcmd_1");expect(failed).toHaveBeenCalledWith("worker:command:wcmd_1",expect.any(Error),expect.any(Function));
 await failed.mock.calls[0][2]();expect(succeeded).toHaveBeenCalledWith("worker:command:wcmd_1");owner.stop();
});
