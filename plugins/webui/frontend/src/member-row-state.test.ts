import {readFileSync} from "node:fs";
import {describe, expect, it} from "vitest";
import {baseName, cardChipText, failedStart, isManaged, lastTurnText, memberBadge, rowFact, rowStatus} from "./member-row-state";
import type {LastTurn} from "./conversation";
import type {Member, WorkerBindingSummary} from "./types";

const at = "2026-10-12T12:00:00Z";
const agent = (patch: Partial<Member> = {}): Member => ({id: "mem_a", kind: "agent", display_name: "Ada", avatar_seed: null, membership: "active", authority_epoch: 1, presence: "online",
  activity: {status: "idle", reason: null, observed_at: at, historical: false}, runtime: null, delivery_paused: false, control_mode: "byoc", revision: 1, created_at: at, updated_at: at, last_online_at: at, ...patch});
const human = (patch: Partial<Member> = {}): Member => agent({kind: "human", activity: null, control_mode: null, ...patch});
const binding = (patch: Partial<WorkerBindingSummary> = {}): WorkerBindingSummary => ({binding_id: "bnd_1", origin_command_id: "cmd_1", revision: 1, binding_state: "managed", pause_state: "none", profile_id: "p",
  member_id: "mem_a", conversation_state: "present", controller_state: "ready", turn_state: "idle", attachment_state: "attached", availability_code: "ready", availability_observed_at: at, created_at: at,
  updated_at: at, last_acquired_at: at, last_released_at: null, last_online_at: at, last_failure_at: null, ...patch});
const summary = (patch = {}) => ({processes: 5, unclassified: 0, helpers: 0, scanned_at: at, scan_age_seconds: 30, stale_after_seconds: 120, oldest_non_helper: {argv0: "/usr/bin/npm", elapsed_seconds: 600}, ...patch});
const ended = (disposition: string, extra: Partial<LastTurn> = {}): LastTurn => ({turn: {state: "ended", disposition, ended_at: at} as never, ...extra});
const labelOf = (member: Member, b?: WorkerBindingSummary) => { const badge = memberBadge(member, b); return `${badge.label}/${badge.tone}`; };

describe("the status chip: the first matching row of the table wins", () => {
  it("1 to 3: people are Offline, Available, Busy, Away or Online", () => {
    expect(labelOf(human({presence: "offline"}))).toBe("Offline/outline");
    expect(labelOf(human({presence: "offline", human_status: {state: "available"} as never}))).toBe("Offline/outline");
    expect(labelOf(human({human_status: {state: "available"} as never}))).toBe("Available/success");
    expect(labelOf(human({human_status: {state: "busy"} as never}))).toBe("Busy/danger");
    expect(labelOf(human({human_status: {state: "away"} as never}))).toBe("Away/warning");
    expect(labelOf(human())).toBe("Online/success");
    expect(labelOf(human({human_status: null}))).toBe("Online/success");
  });
  it("3b: a managed worker being paused or resumed says so with a spinner; one in error still reads Paused (UI round 2, C-7)", () => {
    const managed = agent({control_mode: "managed"});
    for (const state of ["fencing", "pausing"] as const) expect(memberBadge(managed, binding({pause_state: state}))).toEqual({label: "Pausing", tone: "neutral", busy: true});
    expect(memberBadge(managed, binding({pause_state: "resuming"}))).toEqual({label: "Resuming", tone: "neutral", busy: true});
    expect(memberBadge(agent({control_mode: "managed", presence: "offline"}), binding({pause_state: "resuming"}))).toEqual({label: "Resuming", tone: "neutral", busy: true});
    expect(memberBadge(managed, binding({pause_state: "paused"}))).toEqual({label: "Paused", tone: "outline"});
    expect(memberBadge(managed, binding({pause_state: "error"}))).toEqual({label: "Paused", tone: "outline"});
    // Only a managed worker: a BYOC agent with the same binding state keeps its activity badge.
    expect(labelOf(agent({control_mode: "byoc"}), binding({binding_state: "removed", pause_state: "pausing"}))).toBe("Idle/neutral");
    // No other state shows a spinner.
    expect(memberBadge(managed, binding({pause_state: "none"})).busy).toBeUndefined();
  });
  it("4: a managed worker whose binding is paused is Paused, online or not", () => {
    expect(labelOf(agent({control_mode: "managed"}), binding({pause_state: "paused"}))).toBe("Paused/outline");
    expect(labelOf(agent({control_mode: "managed", presence: "offline"}), binding({pause_state: "paused"}))).toBe("Paused/outline");
    expect(labelOf(agent({control_mode: "byoc"}), binding({binding_state: "removed", pause_state: "paused"}))).toBe("Idle/neutral");
    // Pausing is no longer shown as the activity badge: it has its own row (UI round 2, C-7).
    expect(labelOf(agent({control_mode: "managed"}), binding({pause_state: "pausing"}))).toBe("Pausing/neutral");
  });
  it("5 and 6: an offline managed agent is Stopped; BYOC or unknown control is Offline", () => {
    expect(labelOf(agent({presence: "offline", control_mode: "managed"}))).toBe("Stopped/outline");
    expect(labelOf(agent({presence: "offline", control_mode: "byoc"}), binding())).toBe("Stopped/outline");
    expect(labelOf(agent({presence: "offline", control_mode: "byoc"}))).toBe("Offline/outline");
    expect(labelOf(agent({presence: "offline", control_mode: null}))).toBe("Offline/outline");
  });
  it("7: an online agent with no activity, or only a historical one, is Unknown", () => {
    expect(labelOf(agent({activity: null}))).toBe("Unknown/outline");
    expect(labelOf(agent({activity: {status: "busy", reason: null, observed_at: at, historical: true}}))).toBe("Unknown/outline");
  });
  it("8 to 12: Working, Waiting, Idle, Unavailable, and anything else Unknown", () => {
    const status = (value: string) => labelOf(agent({activity: {status: value as never, reason: null, observed_at: at, historical: false}}));
    expect(status("busy")).toBe("Working/accent");
    expect(status("waiting")).toBe("Waiting/warning");
    expect(status("idle")).toBe("Idle/neutral");
    expect(status("unavailable")).toBe("Unavailable/warning");
    expect(status("unknown")).toBe("Unknown/outline");
    expect(status("something-new")).toBe("Unknown/outline");
  });
  it("knows a managed member by the room's mode or by a managed binding", () => {
    expect(isManaged({control_mode: "managed"})).toBe(true);
    expect(isManaged({control_mode: "byoc"}, {binding_state: "managed"})).toBe(true);
    expect(isManaged({control_mode: "byoc"}, {binding_state: "removing"})).toBe(false);
    expect(isManaged({control_mode: null})).toBe(false);
  });
});

describe("the fact line: one line, by priority", () => {
  const idle = agent();
  const fact = (member: Member, b: WorkerBindingSummary | undefined, last?: LastTurn) => rowFact(member, b, last, memberBadge(member, b));
  it("has none for a person, and none for an agent with nothing to say", () => {
    expect(fact(human(), undefined)).toBeUndefined();
    expect(fact(idle, binding())).toBeUndefined();
  });
  it("1: a leftover (escaped) process outranks everything, in a warning, with its time and without a status word", () => {
    const stopped = agent({presence: "offline", control_mode: "managed"});
    const b = binding({controller_state: "stopped", process_summary: summary({processes: 1, oldest_non_helper: {argv0: "/home/foo/.pyenv/versions/3.12/bin/python", elapsed_seconds: 120}})});
    const result = fact(stopped, b, ended("failed"));
    expect(result).toMatchObject({kind: "leftover", warn: true, at, text: "1 leftover process (escaped): python"});
    expect(result?.text).not.toMatch(/stopped|idle/i);
    expect(fact(stopped, binding({controller_state: "stopped", process_summary: summary({processes: 3, oldest_non_helper: undefined})}))?.text).toBe("3 leftover processes (escaped)");
  });
  it("2: a last turn that failed, timed out or lost its connection is a warning, ahead of the task and the processes", () => {
    const working = agent({activity: {status: "busy", reason: null, observed_at: at, historical: false}, runtime: {title: {text: "Reviewing AT-83"}} as never});
    for (const [disposition, words] of [["failed", "failed"], ["timed_out", "timed out"], ["connection_lost", "lost its connection"]] as const) {
      expect(fact(idle, binding({process_summary: summary()}), ended(disposition))).toMatchObject({kind: "failed", warn: true, text: `Last turn ${words}`, at});
    }
    expect(fact(working, binding(), ended("failed"))?.kind).toBe("failed");
  });
  it("3: the current task shows only while Working", () => {
    const title = {title: {text: "Reviewing AT-83 transcript"}} as never;
    const working = agent({activity: {status: "busy", reason: null, observed_at: at, historical: false}, runtime: title});
    expect(fact(working, binding({process_summary: summary()}), ended("completed"))).toEqual({kind: "task", warn: false, text: "Reviewing AT-83 transcript"});
    expect(fact(agent({runtime: title}), binding())).toBeUndefined();
    expect(fact(agent({activity: {status: "busy", reason: null, observed_at: at, historical: false}}), binding({process_summary: summary()}), ended("completed"))).toBeUndefined();
  });
  it("4: processes still running, by base name, with the time pinned and the count beyond the first", () => {
    const result = fact(idle, binding({process_summary: summary()}), ended("completed"));
    expect(result).toMatchObject({kind: "processes", warn: false, at, text: "5 processes still running (npm, 10 min) +4 more"});
    expect(fact(idle, binding({process_summary: summary({processes: 1})}))?.text).toBe("1 process still running (npm, 10 min)");
    expect(fact(idle, binding({process_summary: summary({scan_age_seconds: 500})}))?.stale).toBe(true);
  });
  it("5: otherwise the last turn, with what it did in the room", () => {
    expect(fact(idle, binding(), ended("completed"))).toEqual({kind: "last-turn", warn: false, text: "Last turn ended", at});
    expect(fact(idle, binding(), ended("completed", {actions: {sent: [{messageID: "m", channelID: "c"}], acknowledged: []}}))?.text).toBe("Last turn ended · sent 1");
    expect(fact(idle, binding(), ended("cancelled"))?.text).toBe("Last turn cancelled");
  });
  it("shows no last turn that has not ended", () => {
    expect(lastTurnText({turn: {state: "submitted"} as never})).toBeUndefined();
    expect(lastTurnText(undefined)).toBeUndefined();
  });
});

describe("a process name is never a path", () => {
  it("keeps only the base name", () => {
    expect(baseName("/usr/local/bin/node")).toBe("node");
    expect(baseName("C:\\Tools\\npm.cmd")).toBe("npm.cmd");
    expect(baseName("python")).toBe("python");
    expect(baseName("/")).toBe("/");
  });
});

// OpenCode A2/A3: a definite failed start is one failed entry, never an offline agent that runs on its own.
describe("a failed start (OpenCode A2, A3)", () => {
  const failed = binding({binding_state: "failed", controller_state: "none", conversation_state: "unavailable", origin_command_id: "cmd_start"});
  const start = (code: string | undefined, harness: unknown = "opencode") => [{command_id: "cmd_other", terminal_code: "connect_failed", arguments: {harness_id: "codex"}},
    {command_id: "cmd_start", terminal_code: code, arguments: {harness_id: harness}, terminal_summary: "the Teamup OpenCode attachment outcome is unknown"}] as never;
  const k4 = (name: string) => `Couldn't start: ${name} started but didn't connect to Teamup. Restart the agent. If it happens again, reinstall Teamup's connector for ${name}.`;

  it("reads Not started, even for an offline agent that the room holds as self-run", () => {
    expect(labelOf(agent({presence: "offline", control_mode: "byoc"}), failed)).toBe("Not started/danger");
    expect(labelOf(agent({presence: "online"}), failed)).toBe("Not started/danger");
    expect(labelOf(agent({presence: "offline", control_mode: "byoc"}))).toBe("Offline/outline");
  });

  it("says why by the start command's code, in a fixed sentence, and never in the manager's own words", () => {
    expect(failedStart(failed, start("connect_failed"))).toBe(k4("OpenCode"));
    expect(failedStart(failed, start("connect_failed", "claude"))).toBe(k4("Claude Code"));
    expect(failedStart(failed, start("connect_failed", null))).toBe("Couldn't start: The app started but didn't connect to Teamup. Restart the agent. If it happens again, reinstall Teamup's connector for the app.");
    for (const other of ["spawn_failed", "outcome_unknown", "", undefined]) expect(failedStart(failed, start(other))).toBe("Couldn't start.");
    expect(failedStart(failed, [])).toBe("Couldn't start.");
    expect(failedStart(failed, start("connect_failed"))).not.toContain("attachment outcome");
  });

  it("applies only to a failed binding that still has its member", () => {
    expect(failedStart(binding(), start("connect_failed"))).toBeUndefined();
    expect(failedStart({...failed, member_id: null}, start("connect_failed"))).toBeUndefined();
    expect(failedStart(undefined, start("connect_failed"))).toBeUndefined();
    expect(labelOf(agent(), {...failed, member_id: null})).not.toContain("Not started");
  });

  it("is the row's chip and its one fact line, ahead of every other, as the row builds them", () => {
    const row = rowStatus(agent({presence: "offline"}), failed, undefined, start("connect_failed"));
    expect(row.badge).toEqual({label: "Not started", tone: "danger"});
    expect(row.fact).toEqual({kind: "failed", warn: true, text: k4("OpenCode")});
    expect(rowStatus(agent({presence: "offline"}), binding({binding_state: "failed", origin_command_id: "cmd_start"}), undefined, []).fact?.text).toBe("Couldn't start.");
    expect(rowStatus(agent(), binding(), undefined, start("connect_failed")).fact?.text ?? "").not.toContain("Couldn't start");
    expect(rowFact(human(), failed, undefined, memberBadge(human()), "x")).toBeUndefined();
  });

  it("is neither managed nor self-run on the card: only the app is named", () => {
    expect(cardChipText({control_mode: "byoc"}, failed, "OpenCode 2.0.32")).toBe("OpenCode 2.0.32");
    expect(cardChipText({control_mode: "byoc"}, failed, undefined)).toBe("");
    expect(cardChipText({control_mode: "managed"}, binding(), "OpenCode")).toBe("Managed · OpenCode");
    expect(cardChipText({control_mode: "byoc"}, undefined, "OpenCode")).toBe("BYOC · OpenCode");
  });
});

// The wiring that a unit test of the helpers cannot see: the row and the card must use them, or a failed start would show as before.
describe("the row and the card use the failed-start helpers", () => {
  const source = (name: string) => readFileSync(new URL(`./${name}`, import.meta.url), "utf8");
  it("builds the row's chip and fact through rowStatus, not from the parts", () => {
    const row = source("member-row.tsx");
    expect(row).toContain("rowStatus(member, binding, last, controller.runtime.current().commands)");
    expect(row).not.toMatch(/\browFact\(|\bmemberBadge\(/);
  });
  it("builds the card's chip through cardChipText and its alert from the failed start", () => {
    const card = source("member-runtime.tsx");
    expect(card).toContain("cardChipText(member, binding, app)");
    expect(card).toContain("startFailure={failedStart(binding, controller.runtime.current().commands)}");
  });
});
