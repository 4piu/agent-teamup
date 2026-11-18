import { describe, expect, it } from "vitest";
import { adapterOffer, cardChipText, hostOffline, isManaged, memberBadge, rowStatus, workerActions } from "./member-row-state";
import type { Member, Worker, WorkerHost } from "./types";
const worker: Worker = { activity: null, adapter: "claude-stream-json", state: "running", sub_state: "busy", reason: null, host_id: "svc_host", model: "m", effort: "high", autocompact: null, context: null, resumes_at: null, limits: [], reported_at: "2026-10-29T14:00:00Z" };
const agent = { id: "mem_a", kind: "agent", control_mode: "managed", presence: "offline", mail_paused: false, worker, runtime: null } as Member;
const allOffer = {compact: true, stop_task: true, change_model: true, autocompact: true};
const noOffer = {compact: false, stop_task: false, change_model: false, autocompact: false};
describe.each([allOffer, noOffer])("W3b D-R21 worker action table %j", offer => {
    it.each([
        [null, false, []],
        [worker, true, []],
        [{...worker, state: "starting", sub_state: null}, false, ["stop"]],
        [{...worker, sub_state: "idle"}, false, ["stop", "clear"]],
        [worker, false, ["stop"]],
        [{...worker, state: "recovering", sub_state: null}, false, ["stop"]],
        [{...worker, state: "stopped", sub_state: null}, false, ["start"]],
        [{...worker, state: "needs_you", sub_state: null}, false, ["start", "stop", "clear"]],
    ] as const)("report %j offline=%s", (report, offline, actions) => {
        const expected: string[] = [...actions];
        if (report && !offline) {
            if (report.state === "running" && report.sub_state === "busy" && offer.stop_task) expected.push("stop_task")
            if (report.state === "running" && report.sub_state === "busy" && offer.change_model) expected.push("change_model");
            if (report.state === "running" && report.sub_state === "idle") {
                if (offer.compact) expected.push("compact");
                if (offer.change_model) expected.push("change_model");
            }
            if (offer.autocompact) expected.push("change_autocompact");
        }
        expect(workerActions({...agent, worker: report}, offline, offer)).toEqual(expected);
    });
    it("treats null sub_state as idle and excludes BYOC", () => {
        expect(workerActions({...agent, worker: {...worker, sub_state: null}}, false, offer)).toEqual(["stop", "clear", ...(offer.compact ? ["compact"] : []), ...(offer.change_model ? ["change_model"] : []), ...(offer.autocompact ? ["change_autocompact"] : [])]);
        expect(workerActions({...agent, control_mode: "byoc"}, false, offer)).toEqual([]);
    });
});
it("W3b adapter offer uses matching static capabilities even when unavailable", () => {
    expect(adapterOffer(agent, [])).toEqual(noOffer);
    expect(adapterOffer(agent, [{host_id: worker.host_id, report: null} as WorkerHost])).toEqual(noOffer);
    const host = {host_id: worker.host_id, report: {adapters: [{adapter: worker.adapter, available: false, capabilities: {compact: true, stop_task: true, change_model: true}, autocompact: {min: 1, max: 9}}]}} as WorkerHost;
    expect(adapterOffer(agent, [host])).toEqual(allOffer);
    expect(adapterOffer({...agent, worker: {...worker, adapter: "codex-app-server"}}, [host])).toEqual(noOffer);
});
describe("P6 report-based roster state", () => {
    it.each([["starting", null, "Starting"], ["running", "busy", "Working"], ["running", "idle", "Idle"], ["recovering", null, "Recovering"], ["stopped", null, "Stopped"], ["needs_you", null, "Needs you"]] as const)("%s/%s reads %s regardless of room presence", (state, sub_state, label) => { expect(memberBadge({ ...agent, worker: { ...worker, state, sub_state } }).label).toBe(label); });
    it("null report waits for an admission, and mail pause does not change the app state", () => { expect(memberBadge({ ...agent, worker: null }).label).toBe("Not reported yet"); expect(memberBadge({ ...agent, mail_paused: true }).label).toBe("Working · mail paused"); });
    it("ownership comes solely from control_mode and host presence is separate", () => { expect(isManaged(agent)).toBe(true); expect(isManaged({ ...agent, control_mode: "byoc" })).toBe(false); expect(hostOffline(agent, [])).toBe(true); expect(hostOffline(agent, [{ host_id: "svc_host" } as WorkerHost])).toBe(false); expect(cardChipText(agent, "Claude Code")).toBe("Managed · Claude Code"); });
    it("retains human and BYOC state words and only a current task fact", () => { expect(memberBadge({ ...agent, kind: "human", human_status: undefined, presence: "online" }).label).toBe("Online"); expect(memberBadge({ ...agent, control_mode: "byoc" }).label).toBe("Offline"); expect(rowStatus({ ...agent, control_mode: "byoc", presence: "online", activity: {status: "busy", historical: false} as Member["activity"], runtime: { title: { text: "Review patch" } } as Member["runtime"] }).fact?.text).toBe("Review patch"); expect(rowStatus({ ...agent, worker: { ...worker, state: "stopped" } }).fact).toBeUndefined(); });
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
 expect(memberBadge(member).label).toBe(presence==="online"?"Idle · mail paused":"Mail paused");
});

describe("AUTORESUME L-15 limited workers", () => {
    const limited = {...agent, worker: {...worker, state: "limited", sub_state: null, reason: "Claude Code reached its usage limit.", resumes_at: "2026-10-29T16:00:00Z"} as Worker} as Member;
    it("shows the Limit reached badge in a warning tone", () => expect(memberBadge(limited)).toEqual({label: "Limit reached", tone: "warning"}));
    it("offers Start (shown as Try now) and Stop, then the actions offered in every state", () => {
        expect(workerActions(limited, false, allOffer)).toEqual(["start", "stop", "change_autocompact"]);
        expect(workerActions(limited, false, noOffer)).toEqual(["start", "stop"]);
    });
    it("shows an unknown state's own word, keeps the member and offers no lifecycle cells", () => {
        const odd = {...agent, worker: {...worker, state: "hibernating", sub_state: null}} as Member;
        expect(memberBadge(odd)).toEqual({label: "hibernating", tone: "outline"});
        expect(workerActions(odd, false, noOffer)).toEqual([]);
    });
});
