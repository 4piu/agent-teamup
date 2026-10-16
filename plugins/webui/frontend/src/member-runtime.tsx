import {useEffect, useState} from "react";
import type {RoomController} from "./state";
import type {Member, MemberRuntime, RuntimeLimitWindow, WorkerBindingSummary} from "./types";

/** A usage limit at or above this share is called out in the row itself. */
const limitWarningPercent = 80;

const harnessNames: Record<string, string> = {"claude-code": "Claude Code", codex: "Codex", opencode: "OpenCode", copilot: "Copilot"};

/**
 * What the people panel shows of an agent's session (owner, 2026-10-13:
 * "Consider what important information the user may want to see ... This
 * is not a place for flat-out debugging attributes"). The row is a glance:
 * model and effort, a small context meter, and a usage limit only when one
 * is close to running out. "More" adds the rest in plain words. Where and
 * when each value was observed belongs to diagnostics, not here; values
 * from an earlier session retain that distinction in a tooltip, not a label
 * repeated beside every value.
 */
export function BoundMemberRuntimeSummary({member, controller}: {member: Member; controller: RoomController}) {
  const [bindings, setBindings] = useState(() => controller.runtime.current().bindings);
  useEffect(() => controller.runtime.subscribe((runtime) => setBindings(runtime.bindings)), [controller]);
  return <MemberRuntimeSummary runtime={member.runtime} effective={bindings.find((binding) => binding.member_id === member.id)?.effective_settings} />;
}

export function MemberRuntimeSummary({runtime, effective}: {runtime: Member["runtime"]; effective?: WorkerBindingSummary["effective_settings"]}) {
  const next = nextTurnSetting(runtime, effective);
  if (!runtime && !next) return null;
  const formatTime = shortWhen;
  const glance = runtime ? glanceOf(runtime, formatTime, next) : next ? [{content: nextTurnContent(next)}] : [];
  const more = runtime ? moreOf(runtime, formatTime) : [];
  if (glance.length === 0 && more.length === 0) return null;
  return <>
    {glance.length > 0 && <span className="runtime-glance">
      {glance.map((part, index) => <span key={index} className="runtime-part" data-warning={part.warning} data-historical={part.historical}
        title={part.historical ? "Last observation from an earlier session." : undefined}>
        {part.content}</span>)}
    </span>}
    {more.length > 0 && <details className="runtime-details"><summary>More</summary>
      <dl className="fact-grid">{more.map(([label, value, last]) =>
        <div key={label} className="fact" data-historical={last}><dt>{label}</dt><dd title={last ? "Last observation from an earlier session." : undefined}>{value}</dd></div>)}</dl>
    </details>}
  </>;
}

export function nextTurnSetting(runtime: Member["runtime"], effective?: WorkerBindingSummary["effective_settings"]): string | undefined {
  if (!effective) return undefined;
  const observed = runtime?.model;
  if (observed && Date.parse(effective.observed_at) <= Date.parse(observed.observed_at)) return undefined;
  const modelChanged = effective.model !== null && effective.model !== observed?.id;
  const effortChanged = effective.reasoning_effort !== null && effective.reasoning_effort !== observed?.effort;
  if (!modelChanged && !effortChanged) return undefined;
  return [effective.model ?? observed?.id, effective.reasoning_effort ?? observed?.effort].filter(Boolean).join(" · ");
}

/**
 * Each retained value keeps its own historical flag for the tooltip; a
 * current value is never called old because another is. A limit from an
 * earlier session is not raised as a current warning.
 */
function nextTurnContent(next: string, observed?: string): React.ReactNode {
  return <>{observed}{observed && " "}<span aria-label="next turn">›</span> {next}</>;
}

function glanceOf(runtime: MemberRuntime, formatTime: (value: string) => string, next?: string): Array<{content: React.ReactNode; warning?: boolean; historical?: boolean}> {
  const parts: Array<{content: React.ReactNode; warning?: boolean; historical?: boolean}> = [];
  const observed = runtime.model ? [runtime.model.id, runtime.model.effort].filter(Boolean).join(" · ") : undefined;
  if (observed || next) parts.push({content: next ? nextTurnContent(next, observed) : observed, historical: runtime.model?.historical});
  if (runtime.context?.window_tokens) {
    const percent = Math.round(runtime.context.used_tokens / runtime.context.window_tokens * 100);
    parts.push({content: <><meter min={0} max={runtime.context.window_tokens} value={runtime.context.used_tokens} aria-label="Context used" />{percent}% context</>, historical: runtime.context.historical});
  }
  const pressing = runtime.limits.filter((window) => !window.historical).sort((left, right) => right.used_percent - left.used_percent)[0];
  if (pressing && pressing.used_percent >= limitWarningPercent) {
    parts.push({warning: true, content: `${limitLabel(pressing, runtime.limits)} ${Math.round(pressing.used_percent)}%${pressing.resets_at ? `, resets ${formatTime(pressing.resets_at)}` : ""}`});
  }
  if (runtime.subagents && runtime.subagents.running > 0 && !runtime.subagents.historical) {
    parts.push({content: `${runtime.subagents.running} ${runtime.subagents.running === 1 ? "subagent" : "subagents"}`});
  }
  if (runtime.compaction?.in_progress && !runtime.compaction.historical) parts.push({content: "Compacting…"});
  return parts;
}

function moreOf(runtime: MemberRuntime, formatTime: (value: string) => string): Array<[string, React.ReactNode, boolean]> {
  const rows: Array<[string, React.ReactNode, boolean]> = [];
  // The conversation's title in its app (Claude Code's session name, for
  // one); a detail, not its own line under the name (owner, 2026-10-13).
  if (runtime.title && runtime.title.text !== null) rows.push(["Conversation", runtime.title.text, runtime.title.historical]);
  if (runtime.context) {
    rows.push(["Context", runtime.context.window_tokens
      ? `${tokens(runtime.context.used_tokens)} of ${tokens(runtime.context.window_tokens)} tokens (${Math.round(runtime.context.used_tokens / runtime.context.window_tokens * 100)}%)`
      : `${tokens(runtime.context.used_tokens)} tokens`, runtime.context.historical]);
  }
  for (const window of runtime.limits) {
    rows.push([limitLabel(window, runtime.limits), <><meter min={0} max={100} value={window.used_percent} aria-label={`${limitLabel(window, runtime.limits)} used`} />
      {` ${Math.round(window.used_percent)}% used${window.resets_at ? `, resets ${formatTime(window.resets_at)}` : ""}`}</>, window.historical]);
  }
  if (runtime.plan) rows.push(["Plan", runtime.plan.name, runtime.plan.historical]);
  if (runtime.credits) {
    const credits = runtime.credits.unlimited ? "Unlimited" : runtime.credits.balance ?? (runtime.credits.has_credits === false ? "None left" : runtime.credits.has_credits ? "Available" : "Unknown");
    rows.push(["Credits", credits, runtime.credits.historical]);
  }
  if (runtime.session_cost) rows.push(["Session cost", `$${runtime.session_cost.usd.toFixed(2)}`, runtime.session_cost.historical]);
  if (runtime.subagents) rows.push(["Subagents", `${runtime.subagents.running} running`, runtime.subagents.historical]);
  if (runtime.compaction && runtime.compaction.in_progress !== null) {
    rows.push(["Compaction", runtime.compaction.in_progress ? "In progress"
      : runtime.compaction.last_finished_at ? `Last finished ${formatTime(runtime.compaction.last_finished_at)}` : "Not running", runtime.compaction.historical]);
  }
  if (runtime.branch) rows.push(["Branch", runtime.branch.name, runtime.branch.historical]);
  if (runtime.cwd) rows.push(["Folder", <code>{runtime.cwd.path}</code>, runtime.cwd.historical]);
  if (runtime.harness) rows.push(["App", [harnessNames[runtime.harness.id] ?? runtime.harness.id, runtime.harness.version].filter(Boolean).join(" "), runtime.harness.historical]);
  return rows;
}

/** "Weekly limit"; several windows of one kind are told apart by bucket and slot. */
function limitLabel(window: RuntimeLimitWindow, all: RuntimeLimitWindow[]): string {
  const kind = window.kind === "five_hour" ? "5-hour limit" : window.kind === "weekly" ? "Weekly limit" : `${window.window_minutes}-minute limit`;
  const shared = all.filter((other) => other.kind === window.kind && other.window_minutes === window.window_minutes).length > 1;
  return shared ? `${kind} (${window.bucket_label ?? window.bucket_id} ${window.slot})` : kind;
}

/** A short time for a narrow panel: the time today, the weekday this week, else the date. */
function shortWhen(value: string): string {
  const date = new Date(value);
  if (Number.isNaN(date.valueOf())) return value;
  const now = new Date();
  const time = new Intl.DateTimeFormat(undefined, {timeStyle: "short"}).format(date);
  if (date.toDateString() === now.toDateString()) return time;
  if (Math.abs(date.valueOf() - now.valueOf()) < 6 * 86_400_000) return `${new Intl.DateTimeFormat(undefined, {weekday: "short"}).format(date)} ${time}`;
  return new Intl.DateTimeFormat(undefined, {month: "short", day: "numeric"}).format(date);
}

function tokens(count: number): string {
  return count >= 1_000_000 ? `${Math.round(count / 100_000) / 10}M` : count >= 1000 ? `${Math.round(count / 100) / 10}k` : String(count);
}
