import {duration} from "./process-ui";
import {endedWords, roomActionText, type LastTurn} from "./conversation";
import type {BadgeTone} from "./ui";
import type {Member, ServiceCommand, WorkerBindingSummary} from "./types";

export interface RowBadge { label: string; tone: BadgeTone; /** The state is still changing: the chip carries a spinner. */ busy?: boolean }

const humanBadges = {available: {label: "Available", tone: "success"}, busy: {label: "Busy", tone: "danger"}, away: {label: "Away", tone: "warning"}} as const;

/** Whether the manager still holds this agent as a managed worker: the room says so, or its binding is managed. */
export function isManaged(member: Pick<Member, "control_mode">, binding?: Pick<WorkerBindingSummary, "binding_state">): boolean {
  return member.control_mode === "managed" || binding?.binding_state === "managed";
}

/**
 * "Couldn't start: {why}" for an agent whose start the manager definitely failed: its binding is in the failed state, and the room
 * still holds the member the start created. The reason is the sentence the manager gave for the start command, never raw text.
 */
export function failedStart(binding: Pick<WorkerBindingSummary, "binding_state" | "member_id" | "origin_command_id"> | undefined, commands: Pick<ServiceCommand, "command_id" | "terminal_summary">[]): string | undefined {
  if (!binding || binding.binding_state !== "failed" || !binding.member_id) return undefined;
  const why = commands.find((command) => command.command_id === binding.origin_command_id)?.terminal_summary?.trim();
  return why ? `Couldn't start: ${why}` : "Couldn't start.";
}

/** The one status chip of a member's row, by the first row of the contract's table that matches. */
export function memberBadge(member: Member, binding?: WorkerBindingSummary): RowBadge {
  const online = member.presence === "online";
  if (member.kind === "human") {
    if (!online) return {label: "Offline", tone: "outline"};
    const declared = member.human_status?.state;
    return declared && declared in humanBadges ? humanBadges[declared as keyof typeof humanBadges] : {label: "Online", tone: "success"};
  }
  // A start that failed is one failed entry, not an offline agent that runs on its own.
  if (member.kind === "agent" && binding?.binding_state === "failed" && binding.member_id) return {label: "Not started", tone: "danger"};
  const managed = isManaged(member, binding);
  // A worker being paused or resumed says so with a spinner; one that needs attention after a pause or resume still reads Paused.
  if (managed && (binding?.pause_state === "fencing" || binding?.pause_state === "pausing")) return {label: "Pausing", tone: "neutral", busy: true};
  if (managed && binding?.pause_state === "resuming") return {label: "Resuming", tone: "neutral", busy: true};
  if (managed && (binding?.pause_state === "paused" || binding?.pause_state === "error")) return {label: "Paused", tone: "outline"};
  if (!online) return managed ? {label: "Stopped", tone: "outline"} : {label: "Offline", tone: "outline"};
  const activity = member.activity;
  if (!activity || activity.historical) return {label: "Unknown", tone: "outline"};
  switch (activity.status) {
    case "busy": return {label: "Working", tone: "accent"};
    case "waiting": return {label: "Waiting", tone: "warning"};
    case "idle": return {label: "Idle", tone: "neutral"};
    case "unavailable": return {label: "Unavailable", tone: "warning"};
    default: return {label: "Unknown", tone: "outline"};
  }
}

export type FactKind = "leftover" | "failed" | "task" | "processes" | "last-turn";
/** The row's one fact line: its text (the only part that shortens) and the time that stays pinned beside it. */
export interface RowFact { kind: FactKind; text: string; warn: boolean; at?: string; stale?: boolean }

/** The base name of an executable, never a full path (P2). */
export function baseName(argv0: string): string {
  const parts = argv0.split(/[\\/]/).filter(Boolean);
  return parts.at(-1) ?? argv0;
}

const failedDispositions = ["failed", "timed_out", "connection_lost"];

/** Processes the manager found: how many, and the oldest that is not a helper. The root is gone when the worker is not running. */
function processes(binding: WorkerBindingSummary | undefined) {
  const summary = binding?.process_summary;
  const count = (summary?.processes ?? 0) + (summary?.unclassified ?? 0);
  if (!binding || !summary || count === 0) return undefined;
  return {summary, count, rootGone: binding.binding_state !== "managed" || binding.controller_state !== "ready",
    stale: summary.scan_age_seconds > summary.stale_after_seconds};
}

/** "Last turn ended · sent 2, acknowledged 1", without its time: the time is pinned beside the text. */
export function lastTurnText(last: LastTurn | undefined): {text: string; warn: boolean; at: string} | undefined {
  const turn = last?.turn;
  if (!turn || turn.state !== "ended" || !turn.ended_at) return undefined;
  const disposition = turn.disposition ?? "unmapped";
  return {text: [`Last turn ${endedWords[disposition] ?? "ended"}`, roomActionText(last.actions)].filter(Boolean).join(" · "), warn: failedDispositions.includes(disposition), at: turn.ended_at};
}

/**
 * At most one fact line, by priority: a leftover (escaped) process; a last turn that failed, timed out or lost its
 * connection; the current task (only while Working); processes still running; the last turn. The status word is never
 * repeated here, and an agent with nothing to say has no line.
 */
export function rowFact(member: Member, binding: WorkerBindingSummary | undefined, last: LastTurn | undefined, badge: RowBadge, startFailure?: string): RowFact | undefined {
  if (member.kind === "human") return undefined;
  if (startFailure) return {kind: "failed", warn: true, text: startFailure};
  const running = processes(binding);
  if (running?.rootGone) {
    const oldest = running.summary.oldest_non_helper;
    const name = oldest ? `: ${baseName(oldest.argv0)}` : "";
    return {kind: "leftover", warn: true, stale: running.stale, at: running.summary.scanned_at,
      text: `${running.count} leftover ${running.count === 1 ? "process" : "processes"} (escaped)${name}`};
  }
  const turn = lastTurnText(last);
  if (turn?.warn) return {kind: "failed", warn: true, text: turn.text, at: turn.at};
  const title = member.runtime?.title?.text;
  if (badge.label === "Working" && title) return {kind: "task", warn: false, text: title};
  if (badge.label !== "Working" && running?.summary.oldest_non_helper) {
    const oldest = running.summary.oldest_non_helper;
    const more = running.count > 1 ? ` +${running.count - 1} more` : "";
    return {kind: "processes", warn: false, stale: running.stale, at: running.summary.scanned_at,
      text: `${running.count} ${running.count === 1 ? "process" : "processes"} still running (${baseName(oldest.argv0)}, ${duration(oldest.elapsed_seconds)})${more}`};
  }
  if (badge.label !== "Working" && turn) return {kind: "last-turn", warn: false, text: turn.text, at: turn.at};
  return undefined;
}
