import {MemberPresence} from "./member-presence";
import {useContext, useEffect, useMemo, useState, useSyncExternalStore, type ReactNode} from "react";
import {Avatar} from "./avatar";
import {connectorBuildDiffers, connectorBuildNote} from "./composition";
import {conversationAccess, type LastTurn} from "./conversation";
import {ConversationOpener} from "./conversation-ui";
import {limitHue} from "./member-card-state";
import {baseName, cardChipText, failedStart, isManaged, lastTurnText, memberBadge} from "./member-row-state";
import {duration} from "./process-ui";
import type {RoomController} from "./state";
import {fullTime, formatTime} from "./time-format";
import type {Member, RuntimeLimitWindow, WorkerBindingSummary} from "./types";
import {Alert, Badge, Button, IconButton, Time, TruncatedText} from "./ui";

const harnessNames: Record<string, string> = {"claude-code": "Claude Code", codex: "Codex", opencode: "OpenCode", copilot: "Copilot"};

/** The app and its version, as the harness reports them: "Claude Code 2.1.288". */
export function appName(member: Pick<Member, "runtime">): string | undefined {
  const harness = member.runtime?.harness;
  return harness ? [harnessNames[harness.id] ?? harness.id, harness.version].filter(Boolean).join(" ") : undefined;
}

/**
 * A member's profile card (artboards 1 and 6): who they are and how they are doing, from what Teamup observed, with the
 * actions at the foot. A popover on a wide screen and a sheet below 640 px put the same content in front of the person.
 */
export function BoundMemberCard({member, controller, titleID, onClose, part = "all"}: {member: Member; controller: RoomController; titleID?: string; onClose?: () => void;
  /** A sheet shows the header as its own heading, then the rest as its body. */
  part?: "all" | "header" | "rest"}) {
  const [bindings, setBindings] = useState(() => controller.runtime.current().bindings);
  useEffect(() => controller.runtime.subscribe((runtime) => setBindings(runtime.bindings)), [controller]);
  const binding = bindings.find((value) => value.member_id === member.id);
  const lastTurn = useLastTurn(controller, binding, member.id);
  return <>
    {part !== "rest" && <MemberCardHeader member={member} binding={binding} titleID={titleID} onClose={onClose} />}
    {part !== "header" && <>
      <MemberCardBody member={member} binding={binding} effective={binding?.effective_settings} last={lastTurn} startFailure={failedStart(binding, controller.runtime.current().commands)} />
      <MemberCardFooter member={member} controller={controller} onDone={onClose} />
    </>}
  </>;
}

/** The worker's newest turn, kept fresh by the same store that feeds the row's fact line. */
function useLastTurn(controller: RoomController, binding: WorkerBindingSummary | undefined, memberID: string): LastTurn | undefined {
  const canTurns = useMemo(() => binding ? conversationAccess({...controller.runtime.current(), bindings: [binding]}, memberID)?.canTurns ?? false : false, [binding, controller, memberID]);
  useEffect(() => { if (canTurns && binding) controller.lastTurns.observe(binding); }, [canTurns, binding, controller]);
  useSyncExternalStore(controller.lastTurns.subscribe, controller.lastTurns.snapshot, controller.lastTurns.snapshot);
  return canTurns && binding ? controller.lastTurns.get(binding.binding_id) : undefined;
}

/** The avatar, the name and what they are (their status chip, and for an agent whether managed and in which app). */
export function MemberCardHeader({member, binding, titleID, onClose}: {member: Member; binding?: WorkerBindingSummary; titleID?: string; onClose?: () => void}) {
  const badge = memberBadge(member, binding);
  const app = appName(member);
  // A start that failed is neither managed nor self-run: only the app it was for is named.
  const chipText = cardChipText(member, binding, app);
  return <div className="member-card-head">
    <Avatar memberID={member.id} size={40} />
    <div className="member-card-identity">
      <strong id={titleID} className="member-card-name" data-detect-ignore>{member.display_name}</strong>
      {member.description && <p className="member-card-description">{member.description}</p>}
      <div className="member-card-chips">
        {member.kind !== "human" && <Badge tone={badge.tone} dot={badge.label === "Working"}>{badge.label}</Badge>}
        <MemberPresence member={member}/>
        {member.kind !== "human" && chipText && <Badge tone="outline">{chipText}</Badge>}
      </div>
    </div>
    {onClose && <IconButton icon="close" label="Close" variant="ghost" className="member-card-close" onClick={onClose} />}
  </div>;
}

type Fact = {label: string; value: React.ReactNode; historical?: boolean; role?: "note"};

/** What shows under the header: the leftover-process alert, the one note about earlier sessions, and the facts. */
export function MemberCardBody({member, effective, binding, last, startFailure, formatTime: render}: {member: Member; startFailure?: string; effective?: WorkerBindingSummary["effective_settings"]; binding?: WorkerBindingSummary;
  last?: LastTurn; formatTime?: (value: string) => ReactNode}) {
  const facts = memberFacts(member, effective, render ?? ((value) => <Time value={value} />), last);
  const leftover = leftoverAlert(binding);
  const note = sessionNote(member, facts, render ?? ((value) => <Time value={value} />));
  return <>
    {startFailure && <Alert tone="warning" title={startFailure} detail="Remove it to clear it, then add it again." className="member-card-alert" />}
    {leftover && <Alert tone="warning" title={leftover} className="member-card-alert" />}
    {note && <p className="member-card-note">{note}</p>}
    <dl className="member-facts">{facts.map((fact) =>
      <div key={fact.label} className="fact" data-historical={fact.historical || undefined} role={fact.role}>
        <dt>{fact.label}</dt><dd>{fact.value}</dd></div>)}</dl>
  </>;
}

/** "1 leftover process still running: python · 2 min": the escaped processes of a worker that is no longer running. */
export function leftoverAlert(binding: WorkerBindingSummary | undefined): string | undefined {
  const summary = binding?.process_summary;
  const count = (summary?.processes ?? 0) + (summary?.unclassified ?? 0);
  if (!binding || !summary || count === 0 || (binding.binding_state === "managed" && binding.controller_state === "ready")) return undefined;
  const oldest = summary.oldest_non_helper;
  return `${count} leftover ${count === 1 ? "process" : "processes"} still running${oldest ? `: ${baseName(oldest.argv0)}` : ""} · ${duration(summary.scan_age_seconds)}`;
}

/** The single note about a card's values: an offline member's values, or some earlier session's, are stated once, not per field. */
export function sessionNote(member: Member, facts: Fact[], time: (value: string) => ReactNode): ReactNode {
  if (member.presence === "offline" && member.kind !== "human") {
    return <>{member.last_online_at ? <>Last seen online {time(member.last_online_at)} · values below are from that session</> : "Values below are from the last session"}</>;
  }
  return member.kind !== "human" && facts.some((fact) => fact.historical) ? "Some values below are from an earlier session." : undefined;
}

/** Conversation, the card's one action, where the manager offers it; every other action is in the member's row menu. */
export function MemberCardFooter({member, controller, onDone}: {member: Member; controller: RoomController; onDone?: () => void}) {
  const open = useContext(ConversationOpener);
  const [available, setAvailable] = useState(() => Boolean(conversationAccess(controller.runtime.current(), member.id)));
  useEffect(() => controller.runtime.subscribe((runtime) => setAvailable(Boolean(conversationAccess(runtime, member.id)))), [controller, member.id]);
  const conversation = open && available && member.kind === "agent";
  if (!conversation) return null;
  return <div className="member-card-footer">
    <Button className="conversation-button" onClick={() => { onDone?.(); open(member); }}>Conversation</Button>
  </div>;
}

/** The card's rows in reading order; pure, so each field can be pinned. `time` renders a moment (a <Time> in the card). */
export function memberFacts(member: Member, effective: WorkerBindingSummary["effective_settings"] | undefined, time: (value: string) => ReactNode, last?: LastTurn): Fact[] {
  const runtime = member.runtime;
  const facts: Fact[] = [];
  const human = member.kind === "human";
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
      ? <Bar label="Context used" percent={used_tokens / window_tokens * 100} text={`${tokens(used_tokens)} of ${tokens(window_tokens)} tokens (${Math.round(used_tokens / window_tokens * 100)}%)`} />
      : `${tokens(used_tokens)} tokens`});
  }
  for (const window of runtime?.limits ?? []) {
    const label = limitLabel(window, runtime!.limits);
    facts.push({label, historical: window.historical, value: <LimitBar label={label} used={window.used_percent} resetsAt={window.resets_at} />});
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
      : runtime.compaction.last_finished_at ? <>Last finished {time(runtime.compaction.last_finished_at)}</> : "Not running"});
  }
  if (runtime?.branch) facts.push({label: "Branch", value: runtime.branch.name, historical: runtime.branch.historical});
  if (runtime?.cwd) facts.push({label: "Folder", historical: runtime.cwd.historical, value: <TruncatedText text={runtime.cwd.path} middle mono copyLabel="Copy folder path" />});
  if (runtime?.title && runtime.title.text !== null) facts.push({label: "Conversation", value: runtime.title.text, historical: runtime.title.historical});
  if (human) {
    if (member.human_status?.automatic) facts.push({label: "Status", value: "Set automatically"});
  } else {
    const activity = member.activity;
    // The status word is the card's badge; only what the badge cannot say is a row.
    if (activity?.reason || activity?.observed_at) {
      facts.push({label: "Activity", historical: activity.historical, value: <>
        {activity.observed_at ? <>Observed {time(activity.observed_at)}</> : null}
        {activity.reason && <span className="activity-reason">{activity.reason.summary}{activity.reason.retry_at ? <> · until {time(activity.reason.retry_at)}</> : ""}</span>}</>});
    }
    facts.push({label: "Delivery", value: member.delivery_paused ? "Paused" : "Active"});
    if (connectorBuildDiffers(member)) facts.push({label: "Connector", role: "note", value: connectorBuildNote});
    const turn = lastTurnText(last);
    if (turn) facts.push({label: "Last turn", value: <>{turn.text.replace(/^Last turn /, "").replace(/^./, (character) => character.toUpperCase())} · {time(turn.at)}</>});
  }
  return facts;
}

function Bar({label, percent, text, valueText, hue}: {label: string; percent: number; text: ReactNode; valueText?: string; hue?: number}) {
  const clamped = Math.min(100, Math.max(0, percent));
  const value = valueText ?? (typeof text === "string" ? text : undefined);
  return <span className="limit-bar">
    <span role="meter" className="limit-track" aria-label={label} aria-valuemin={0} aria-valuemax={100} aria-valuenow={Math.round(clamped)} aria-valuetext={value}>
      <span className="limit-fill" data-gradient={hue !== undefined || undefined} style={{width: `${clamped}%`, ...(hue === undefined ? {} : {"--limit-hue": hue} as React.CSSProperties)}} /></span>
    <span className="limit-text">{text}</span></span>;
}

/** A usage-limit bar: the fill runs green to red with the share used; the number and reset time sit under the bar. */
export function LimitBar({label, used, resetsAt, formatTime: render}: {label: string; used: number; resetsAt: string | null; formatTime?: (value: string) => string}) {
  const text = limitText(used, resetsAt, render);
  return <Bar label={label} percent={used} hue={limitHue(used)} valueText={text} text={resetsAt ? <span title={fullTime(resetsAt)}>{text}</span> : text} />;
}

/** "72% used, resets 3:00 PM": the bar's visible text. Its accessible value is the same text. */
export function limitText(used: number, resetsAt: string | null, render: (value: string) => string = (value) => formatTime(value)): string {
  return `${Math.round(used)}% used${resetsAt ? `, resets ${render(resetsAt)}` : ""}`;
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

function tokens(count: number): string {
  return count >= 1_000_000 ? `${Math.round(count / 100_000) / 10}M` : count >= 1000 ? `${Math.round(count / 100) / 10}k` : String(count);
}
