import { describe, expect, it } from "vitest";
import { cardChipText, hostOffline, isManaged, memberBadge, rowStatus, workerActions } from "./member-row-state";
import type { Member, Worker, WorkerHost } from "./types";
const worker: Worker = { adapter: "claude-stream-json", state: "running", sub_state: "busy", reason: null, host_id: "svc_host", model: "m", effort: "high", context: null, quota: [], reported_at: "2026-10-29T14:00:00Z" };
const agent = { id: "mem_a", kind: "agent", control_mode: "managed", presence: "offline", mail_paused: false, worker, runtime: null } as Member;
describe("W3 D-R21 worker action table", () => {
    it.each([
        [null, false, []],
        [worker, true, []],
        [{...worker, state: "starting", sub_state: null}, false, ["stop"]],
        [{...worker, sub_state: "idle"}, false, ["stop", "clear", "change_model"]],
        [worker, false, ["stop"]],
        [{...worker, state: "recovering", sub_state: null}, false, ["stop"]],
        [{...worker, state: "stopped", sub_state: null}, false, ["start"]],
        [{...worker, state: "needs_you", sub_state: null}, false, ["start", "stop", "clear"]],
    ] as const)("report %j offline=%s", (report, offline, actions) => {
        expect(workerActions({...agent, worker: report}, offline)).toEqual(actions);
    });
    it("treats null sub_state as idle and excludes BYOC", () => {
        expect(workerActions({...agent, worker: {...worker, sub_state: null}}, false)).toEqual(["stop", "clear", "change_model"]);
        expect(workerActions({...agent, control_mode: "byoc"}, false)).toEqual([]);
    });
});
describe("P6 report-based roster state", () => {
    it.each([["starting", null, "Starting"], ["running", "busy", "Working"], ["running", "idle", "Idle"], ["recovering", null, "Recovering"], ["stopped", null, "Stopped"], ["needs_you", null, "Needs you"]] as const)("%s/%s reads %s regardless of room presence", (state, sub_state, label) => { expect(memberBadge({ ...agent, worker: { ...worker, state, sub_state } }).label).toBe(label); });
    it("null report waits for an admission, and mail pause does not change the app state", () => { expect(memberBadge({ ...agent, worker: null }).label).toBe("Not reported yet"); expect(memberBadge({ ...agent, mail_paused: true }).label).toBe("Working · mail paused"); });
    it("ownership comes solely from control_mode and host presence is separate", () => { expect(isManaged(agent)).toBe(true); expect(isManaged({ ...agent, control_mode: "byoc" })).toBe(false); expect(hostOffline(agent, [])).toBe(true); expect(hostOffline(agent, [{ host_id: "svc_host" } as WorkerHost])).toBe(false); expect(cardChipText(agent, "Claude Code")).toBe("Managed · Claude Code"); });
    it("retains human and BYOC state words and only a current task fact", () => { expect(memberBadge({ ...agent, kind: "human", human_status: undefined, presence: "online" }).label).toBe("Online"); expect(memberBadge({ ...agent, control_mode: "byoc" }).label).toBe("Offline"); expect(rowStatus({ ...agent, runtime: { title: { text: "Review patch" } } as Member["runtime"] }).fact?.text).toBe("Review patch"); expect(rowStatus({ ...agent, worker: { ...worker, state: "stopped" } }).fact).toBeUndefined(); });
});

it("seam null report needs an actual pending admission for Creating", () => {
 const empty = {...agent, worker:null};
 expect(memberBadge(empty).label).toBe("Not reported yet");
 for(const kind of ["create","add_existing"] as const) expect(memberBadge(empty,{kind,state:"pending"} as never).label).toBe("Creating…");
 expect(memberBadge(empty,{kind:"start",state:"pending"} as never).label).toBe("Not reported yet");
 expect(memberBadge(empty,{kind:"create",state:"done"} as never).label).toBe("Not reported yet");
});
it.each(["online","offline"] as const)("seam BYOC %s badge retains mail pause",presence=>{
 const member={...agent,control_mode:"byoc" as const,presence,activity:{status:"idle" as const,historical:false,observed_at:null,reason:null},mail_paused:true};
 expect(memberBadge(member).label).toBe((presence==="online"?"Idle":"Offline")+" · mail paused");
});
