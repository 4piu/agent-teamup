import {useEffect, useState} from "react";
import {ConversationButton} from "./conversation-ui";
import {connectorBuildDiffers, connectorBuildNote, humanize} from "./composition";
import {activityText, limitHue} from "./member-card-state";
import type {RoomController} from "./state";
import type {Member, RuntimeLimitWindow, WorkerBindingSummary} from "./types";

const harnessNames: Record<string, string> = {"claude-code": "Claude Code", codex: "Codex", opencode: "OpenCode", copilot: "Copilot"};

/**
 * Everything the members list used to show in each row, now in the profile
 * card behind the avatar (AT-46): presence and activity with the time Teamup
 * observed them, the model and the next turn's setting, context, usage-limit
 * bars, and the session's plan, credits, cost, subagents, compaction, branch,
 * folder, conversation title and app. Values from an earlier session say so
 * in words, since a tooltip is not reachable by keyboard or touch.
 */
export function BoundMemberCardBody({member, controller}: {member: Member; controller: RoomController}) {
  const [bindings, setBindings] = useState(() => controller.runtime.current().bindings);
  useEffect(() => controller.runtime.subscribe((runtime) => setBindings(runtime.bindings)), [controller]);
  return <><MemberCardBody member={member} effective={bindings.find((binding) => binding.member_id === member.id)?.effective_settings} />
    <ConversationButton member={member} controller={controller} /></>;
}

type Fact = {label: string; value: React.ReactNode; historical?: boolean; role?: "note"};

export function MemberCardBody({member, effective}: {member: Member; effective?: WorkerBindingSummary["effective_settings"]}) {
  const facts = memberFacts(member, effective, shortWhen);
  return <dl className="fact-grid member-facts">{facts.map((fact) =>
    <div key={fact.label} className="fact" data-historical={fact.historical} role={fact.role}>
      <dt>{fact.label}</dt><dd>{fact.value}{fact.historical && <span className="fact-note"> · earlier session</span>}</dd></div>)}</dl>;
}

/** The card's rows in reading order; pure, so each field can be pinned. */
export function memberFacts(member: Member, effective: WorkerBindingSummary["effective_settings"] | undefined, formatTime: (value: string) => string): Fact[] {
  const runtime = member.runtime;
  const facts: Fact[] = [];
  const human = member.kind === "human";
  facts.push({label: "Kind", value: human ? "Person" : "Agent"});
  if (runtime?.harness) facts.push({label: "App", value: [harnessNames[runtime.harness.id] ?? runtime.harness.id, runtime.harness.version].filter(Boolean).join(" "), historical: runtime.harness.historical});
  facts.push({label: "Presence", value: member.presence === "online" ? "Online"
    : `Offline${member.last_online_at ? ` · last observed online ${formatTime(member.last_online_at)}` : ""}`});
  if (human) {
    if (member.human_status) facts.push({label: "Status", value: humanize(member.human_status.state)});
  } else {
    const activity = member.activity;
    facts.push({label: "Activity", historical: activity?.historical, value: <>{activityText(activity)}
      {activity?.observed_at ? ` · observed ${formatTime(activity.observed_at)}` : " · nothing observed yet"}
      {activity?.reason && <span className="activity-reason">{activity.reason.summary}{activity.reason.retry_at ? ` · until ${formatTime(activity.reason.retry_at)}` : ""}</span>}</>});
    facts.push({label: "Delivery", value: member.delivery_paused ? "Paused" : "Active"});
    if (connectorBuildDiffers(member)) facts.push({label: "Connector", role: "note", value: connectorBuildNote});
  }
  const next = nextTurnSetting(runtime, effective);
  // The observed model and the setting applied for the next turn read inline: "observed › applied" (AT-47).
  const observed = runtime?.model ? [runtime.model.id, runtime.model.effort].filter(Boolean).join(" · ") : undefined;
  if (observed || next) {
    facts.push({label: "Model", historical: runtime?.model?.historical, value: <>
      {observed}{next && <>{observed && " "}<span aria-label="next turn">›</span> {next}</>}</>});
  }
  if (runtime?.context) {
    const {used_tokens, window_tokens} = runtime.context;
    facts.push({label: "Context", historical: runtime.context.historical, value: window_tokens
      ? <><Bar label="Context used" percent={used_tokens / window_tokens * 100} text={`${tokens(used_tokens)} of ${tokens(window_tokens)} tokens (${Math.round(used_tokens / window_tokens * 100)}%)`} />
      </> : `${tokens(used_tokens)} tokens`});
  }
  for (const window of runtime?.limits ?? []) {
    const label = limitLabel(window, runtime!.limits);
    facts.push({label, historical: window.historical, value: <LimitBar label={label} used={window.used_percent} resetsAt={window.resets_at} formatTime={formatTime} />});
  }
  if (runtime?.plan) facts.push({label: "Plan", value: runtime.plan.name, historical: runtime.plan.historical});
  if (runtime?.credits) {
    const credits = runtime.credits.unlimited ? "Unlimited" : runtime.credits.balance ?? (runtime.credits.has_credits === false ? "None left" : runtime.credits.has_credits ? "Available" : "Unknown");
    facts.push({label: "Credits", value: credits, historical: runtime.credits.historical});
  }
  if (runtime?.session_cost) facts.push({label: "Session cost", value: `$${runtime.session_cost.usd.toFixed(2)}`, historical: runtime.session_cost.historical});
  if (runtime?.subagents) facts.push({label: "Subagents", value: `${runtime.subagents.running} running`, historical: runtime.subagents.historical});
  if (runtime?.compaction && runtime.compaction.in_progress !== null) {
    facts.push({label: "Compaction", historical: runtime.compaction.historical, value: runtime.compaction.in_progress ? "In progress"
      : runtime.compaction.last_finished_at ? `Last finished ${formatTime(runtime.compaction.last_finished_at)}` : "Not running"});
  }
  if (runtime?.branch) facts.push({label: "Branch", value: runtime.branch.name, historical: runtime.branch.historical});
  if (runtime?.cwd) facts.push({label: "Folder", value: <code>{runtime.cwd.path}</code>, historical: runtime.cwd.historical});
  if (runtime?.title && runtime.title.text !== null) facts.push({label: "Conversation", value: runtime.title.text, historical: runtime.title.historical});
  return facts;
}

function Bar({label, percent, text, hue}: {label: string; percent: number; text: string; hue?: number}) {
  const clamped = Math.min(100, Math.max(0, percent));
  return <span className="limit-bar">
    <span role="meter" className="limit-track" aria-label={label} aria-valuemin={0} aria-valuemax={100} aria-valuenow={Math.round(clamped)} aria-valuetext={text}>
      <span className="limit-fill" data-gradient={hue !== undefined || undefined} style={{width: `${clamped}%`, ...(hue === undefined ? {} : {"--limit-hue": hue} as React.CSSProperties)}} /></span>
    <span className="limit-text">{text}</span></span>;
}

/** A usage-limit bar: the fill runs green to red with the share used; the number stays beside it. */
export function LimitBar({label, used, resetsAt, formatTime}: {label: string; used: number; resetsAt: string | null; formatTime: (value: string) => string}) {
  return <Bar label={label} percent={used} hue={limitHue(used)} text={limitText(used, resetsAt, formatTime)} />;
}

/** "72% used, resets 3:00 PM": the bar's visible text and its accessible value. */
export function limitText(used: number, resetsAt: string | null, formatTime: (value: string) => string): string {
  return `${Math.round(used)}% used${resetsAt ? `, resets ${formatTime(resetsAt)}` : ""}`;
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
