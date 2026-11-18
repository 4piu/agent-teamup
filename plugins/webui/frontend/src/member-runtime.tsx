import {roomPermissions} from "./admin";
import {memberContext} from "./composition";
import {adapterName, newestPendingCommand, PendingWorkerStatus} from "./worker-ui";
import {MemberPresence} from "./member-presence";
import {useCallback, useEffect, useRef, useState, useSyncExternalStore, type ReactNode} from "react";
import {failureText} from "./failure";
import {Avatar} from "./avatar";
import {connectorBuildDiffers, connectorBuildNote} from "./composition";
import {limitHue} from "./member-card-state";
import {adapterOffer, cardChipText, hostOffline, isManaged, memberBadge, workerActivity} from "./member-row-state";
import type {RoomController} from "./state";
import {fullTime, formatResumeTime, formatTime} from "./time-format";
import type {Member, RuntimeLimitWindow, WorkerHost, WorkerCommand} from "./types";
import {Alert, Badge, Button, IconButton, Time, TruncatedText, useNarrow} from "./ui";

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
export type CardAction = "details" | "model" | "autocompact" | "conversation" | "commands";
export function cardOffers(member: Member, operator: boolean, administrator: boolean, hostsLoaded: boolean, hosts: WorkerHost[]) {
  const online = hostsLoaded && !hostOffline(member, hosts);
  const offer = adapterOffer(member, hosts);
  return {details: administrator && member.membership !== "dismissed" && !member.dismissed_at && !(hostsLoaded && hostOffline(member, hosts)),
    model: operator && isManaged(member) && online && member.worker?.state === "running" && offer.change_model,
    autocompact: operator && isManaged(member) && online && Boolean(member.worker) && offer.autocompact,
    conversation: operator && isManaged(member) && online && Boolean(member.worker), commands: operator && isManaged(member)};
}
export function BoundMemberCard({member, controller, titleID, onClose, onAction, part = "all"}: {member: Member; controller: RoomController; titleID?: string; onClose?: () => void;
  /** A sheet shows the header as its own heading, then the rest as its body. */
  part?: "all" | "header" | "rest"; onAction?: (action: CardAction) => void}) {
  const workers = useSyncExternalStore(controller.workers.subscribe, controller.workers.current, controller.workers.current);
  const [, tick] = useState(0);
  useEffect(() => { const timer = window.setInterval(() => tick(value => value + 1), 30_000); return () => window.clearInterval(timer); }, []);
  const room = useSyncExternalStore(useCallback(listener => controller.subscribe(listener), [controller]), useCallback(() => controller.current(), [controller]), useCallback(() => controller.current(), [controller]));
  const offers = cardOffers(member, room.snapshot?.caller.role === "operator", Boolean(room.snapshot && roomPermissions(room.snapshot).roomAdministration), workers.hostsLoaded, workers.hosts);
  const edit = (action: CardAction, label: string) => onAction && <IconButton className="member-fact-edit" icon="edit" label={label} variant="ghost" onClick={() => onAction(action)}/>;
  const pending = newestPendingCommand(workers.openCommands, member.id);
  return <>{part !== "rest" && <MemberCardHeader member={member} pending={pending?.command} hosts={workers.hostsLoaded ? workers.hosts : undefined} titleID={titleID} onClose={onClose} edit={offers.details && edit("details", "Edit details")} />}
    {part !== "header" && <>{pending && <PendingWorkerStatus item={pending} busy={member.worker?.state === "running" && member.worker.sub_state === "busy"}/>}{isManaged(member) && <WorkerCardResult member={member} controller={controller}/>}
      <MemberCardBody member={member} edits={{Model: offers.model ? edit("model", "Change model") : undefined, "Auto-compact": offers.autocompact ? edit("autocompact", "Change auto-compact limit") : undefined}}/>
      {(offers.conversation || offers.commands) && <div className="member-card-footer">{offers.conversation && <Button size="sm" onClick={() => onAction?.("conversation")}>Open conversation</Button>}{offers.commands && <Button variant="outline" size="sm" onClick={() => onAction?.("commands")}>Commands</Button>}</div>}</>}</>;
}

const commandKinds: Record<string, string> = {create: "Create", add_existing: "Add existing conversation", pause: "Pause room delivery", resume: "Resume room delivery", start: "Start", stop: "Stop", clear: "Clear conversation", compact: "Compact", change_model: "Change model", change_autocompact: "Change auto-compact limit", stop_task: "Stop current task", remove: "Remove from room"};
const commandStates = {pending: "Waiting for the host", done: "Done", refused: "Refused", failed: "Failed", unknown: "Result unknown"};

/** The result lifetime starts at its hint's read, even if the card opens later. */
export function WorkerCardResult({member, controller}: {member: Member; controller: RoomController}) {
  const workers = useSyncExternalStore(controller.workers.subscribe, controller.workers.current, controller.workers.current);
  const result = workers.results[member.id];
  const [, tick] = useState(0);
  useEffect(() => {
    if (!result) return;
    const remaining = result.expiresAt - controller.workers.now();
    if (remaining <= 0) return;
    const timer = window.setTimeout(() => tick(value => value + 1), remaining);
    return () => window.clearTimeout(timer);
  }, [result, controller]);
  const shown = result && result.expiresAt > controller.workers.now() ? result.command : undefined;
  return shown ? <Alert tone={shown.state === "unknown" ? "warning" : "error"} title={`${commandKinds[shown.kind]} · ${commandStates[shown.state]}${shown.result_text ? `: ${shown.result_text}` : ""}`}/> : null;
}

export function WorkerCardCommands({member, controller}: {member: Member; controller: RoomController}) {
  const workers = useSyncExternalStore(controller.workers.subscribe, controller.workers.current, controller.workers.current);
  const room = useSyncExternalStore(useCallback(listener => controller.subscribe(listener), [controller]), useCallback(() => controller.current(), [controller]), useCallback(() => controller.current(), [controller]));
  const [retry, setRetry] = useState(0);
  const [history, setHistory] = useState<{items: WorkerCommand[]; hasMore: boolean; older: boolean}>({items: [], hasMore: false, older: false});
  const [error, setError] = useState<string>();
  const [loading, setLoading] = useState(false);
  const alive = useRef(true), firstRead = useRef(0);
  useEffect(() => {alive.current = true; return () => {alive.current = false;};}, []);
  const hint = workers.commandHints[member.id];
  useEffect(() => {
    const version = ++firstRead.current;
    let active = true;
    setLoading(true);
    void controller.workers.history(member.id).then(page => {
      if (!active || !alive.current || version !== firstRead.current) return;
      setHistory(previous => {
        const ids = new Set(page.items.map(item => item.command_id));
        return {items: [...page.items, ...(previous.older ? previous.items.filter(item => !ids.has(item.command_id)) : [])], hasMore: previous.older ? previous.hasMore : page.has_more, older: previous.older};
      });
      setError(undefined);
    }, cause => {if (active && alive.current && version === firstRead.current) setError(failureText(cause));})
      .finally(() => {if (active && alive.current && version === firstRead.current) setLoading(false);});
    return () => {active = false;};
  }, [retry, hint, controller, member.id]);
  async function more() {
    if (loading) return;
    const version = firstRead.current;
    const before = history.items.at(-1)?.command_id;
    setLoading(true);
    try {
      const page = await controller.workers.history(member.id, before);
      if (!alive.current || version !== firstRead.current) return;
      setHistory(previous => {const ids = new Set(previous.items.map(item => item.command_id)); return {items: [...previous.items, ...page.items.filter(item => !ids.has(item.command_id))], hasMore: page.has_more, older: true};});
      setError(undefined);
    } catch (cause) {if (alive.current && version === firstRead.current) setError(failureText(cause));}
    finally {if (alive.current && version === firstRead.current) setLoading(false);}
  }
  const sender = (command: WorkerCommand) => command.sender.kind === "operator" ? "by the command line" : room.snapshot?.members.find(item => item.id === command.sender.member_id && item.membership !== "dismissed" && !item.dismissed_at)?.display_name;
  return <section className="worker-history">
        {error && <><p role="alert">Couldn't load the commands. {error}</p><Button variant="outline" size="sm" onClick={() => setRetry(value => value + 1)}>Try again</Button></>}
        {!error && !loading && history.items.length === 0 && <p>No commands yet.</p>}
        <ol>{history.items.map(command => <li key={command.command_id}>
          <p>{commandKinds[command.kind]} · {commandStates[command.state]}</p>
          <p><Time value={command.created_at}/> · {command.sender.kind === "operator" ? sender(command) : sender(command) ? `by ${sender(command)}` : "by a removed member"}</p>
          {command.result_text?.trim() && <p>{command.result_text}</p>}
        </li>)}</ol>
        {history.hasMore && <Button variant="outline" size="sm" disabled={loading} onClick={() => void more()}>Show more</Button>}
    </section>;
}

/** The avatar, the name and what they are (their status chip, and for an agent whether managed and in which app). */
export function MemberCardHeader({member, hosts, titleID, onClose, pending, edit}: {member: Member; pending?: Pick<WorkerCommand, "kind" | "state">; hosts?: WorkerHost[]; titleID?: string; onClose?: () => void; edit?: ReactNode}) {
  const narrow = useNarrow();
  const badge = memberBadge(member, pending);
  const presenceOnly = badge.label === "Online" || badge.label === "Offline";
  // A limited worker says when it resumes (AUTORESUME L-15); its reason repeats the badge, so it is not added.
  const resumes = isManaged(member) && member.worker?.state === "limited" && member.worker.resumes_at ? member.worker.resumes_at : undefined;
  const app = appName(member);
  const chipText = cardChipText(member, app);
  return <div className="member-card-head" data-managed={isManaged(member) || undefined}>
    <Avatar memberID={member.id} size={40} />
    <div className="member-card-identity">
      <div className="member-card-name-line"><strong id={titleID} className="member-card-name" data-detect-ignore>{member.display_name}</strong>{edit}</div>
      {!isManaged(member) && member.description && <p className="member-card-description">{member.description}</p>}
      <div className="member-card-chips">
        {member.kind !== "human" && <Badge tone={badge.tone} dot={presenceOnly || badge.label.startsWith("Working")} className={presenceOnly ? "person-presence-dot" : undefined} aria-hidden={presenceOnly || undefined} data-historical={hosts && hostOffline(member, hosts) || undefined}>{presenceOnly ? null : <>{badge.label}{resumes ? ` · resumes ${formatResumeTime(resumes)}` : isManaged(member) && member.worker?.reason !== null && member.worker?.reason !== undefined ? ` · ${member.worker.reason}` : ""}</>}</Badge>}
        {hosts && hostOffline(member, hosts) && <Badge tone="outline">Host offline · last reported <Time value={member.worker!.reported_at}/></Badge>}
        {!isManaged(member) && <MemberPresence member={member}/>}
        {member.kind !== "human" && chipText && <Badge tone="outline">{chipText}</Badge>}
      </div>
      {isManaged(member) && member.presence === "offline" && <MemberPresence member={member}/>}
      {isManaged(member) && member.description && <p className="member-card-description" title={isManaged(member) && !narrow ? member.description : undefined}>{member.description}</p>}
      {workerActivity(member) && <p className="worker-activity" title={workerActivity(member)}>{workerActivity(member)}</p>}
    </div>
    {onClose && <IconButton icon="close" label="Close" variant="ghost" className="member-card-close" onClick={onClose} />}
  </div>;
}

export function autocompactFact(value: "auto" | number | null): string | undefined {
  return value === null ? undefined : value === "auto" ? "Compacts at the app's default" : `Compacts at ${Number((value / 1000).toFixed(3))}k tokens`;
}
type Fact = {label: string; value: React.ReactNode; historical?: boolean; role?: "note"};

/** What shows under the header: the one note about earlier sessions and the facts. */
export function MemberCardBody({member, formatTime: render, edits = {}}: {member: Member; formatTime?: (value: string) => ReactNode; edits?: Record<string, ReactNode>}) {
  const facts = memberFacts(member, render ?? ((value) => <Time value={value} />));
  for (const [label,edit] of Object.entries(edits)) if (edit && !facts.some(fact => fact.label === label)) facts.splice(label === "Model" ? 0 : facts[0]?.label === "Model" ? 1 : 0, 0, {label, value: "Not reported"});
  const note = sessionNote(member, facts, render ?? ((value) => <Time value={value} />));
  return <><dl className="member-facts">{facts.map(fact => <div key={fact.label} className="fact" data-historical={fact.historical || undefined} role={fact.role}><dt>{fact.label}</dt><dd>{fact.value}{edits[fact.label]}</dd></div>)}</dl>{note && <p className="member-card-note">{note}</p>}</>;
}

/** The single note about a card's values: an offline member's values, or some earlier session's, are stated once, not per field. */
export function sessionNote(member: Member, facts: Fact[], time: (value: string) => ReactNode): ReactNode {
  if (member.presence === "offline" && member.kind !== "human") {
    return <>{member.last_online_at ? <>Last seen online {time(member.last_online_at)} · values below are from that session</> : "Values below are from the last session"}</>;
  }
  return member.kind !== "human" && facts.some((fact) => fact.historical) ? "Some values below are from an earlier session." : undefined;
}

/** Profile facts use the confirmed worker report for managed models and quota. */
export function memberFacts(member: Member, time: (value: string) => ReactNode): Fact[] {
  const runtime = member.runtime;
  const facts: Fact[] = [];
  const human = member.kind === "human";
  const observed = isManaged(member) ? [member.worker?.model, member.worker?.effort].filter(Boolean).join(" · ") : runtime?.model ? [runtime.model.id, runtime.model.effort].filter(Boolean).join(" · ") : undefined;
  if (observed) facts.push({label:"Model", historical:!isManaged(member) && runtime?.model?.historical, value:observed});
  if (isManaged(member) && member.worker) {
    const compact = autocompactFact(member.worker.autocompact);
    if (compact) facts.push({label: "Auto-compact", value: compact});
    // A managed worker's usage windows come in its own report, shown like an owner-run agent's limits.

  }
  const context = memberContext(member);
  if (context) {
    const {used_tokens, window_tokens} = context;
    facts.push({label: "Context", historical: context.historical, value: window_tokens
      ? <Bar label="Context used" percent={used_tokens / window_tokens * 100} text={`${tokens(used_tokens)} of ${tokens(window_tokens)} tokens (${Math.round(used_tokens / window_tokens * 100)}%)`} />
      : `${tokens(used_tokens)} tokens`});
  }
  if (isManaged(member) && member.worker && !member.worker.limits.length) facts.push({label:"Limits",value:`not reported by ${adapterName(member.worker.adapter)}`});
  const windows = isManaged(member) ? member.worker?.limits ?? [] : runtime?.limits ?? [];
  if (windows.length) facts.push({label: "Usage", historical: windows.some(window => window.historical), value: <span className="member-usage">{[...windows].sort((a,b) => usageOrder(a) - usageOrder(b) || a.window_minutes - b.window_minutes || a.bucket_id.localeCompare(b.bucket_id) || a.slot.localeCompare(b.slot)).map(window => {
    const label = limitLabel(window, windows);
    return <span className="member-usage-segment" key={`${window.bucket_id}:${window.slot}`} data-historical={window.historical || undefined}>
      <span>{label}</span><span className="member-usage-meter"><Bar label={`${label} limit`} percent={window.used_percent} hue={limitHue(window.used_percent)} valueText={limitText(window.used_percent, window.resets_at)} text={null}/></span>
      <span title={window.resets_at ? fullTime(window.resets_at) : undefined}>{Math.round(window.used_percent)}%{window.resets_at ? ` · ${formatTime(window.resets_at)}` : ""}</span>
    </span>;
  })}</span>});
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
    if (member.mail_paused) facts.push({label: "Delivery", value: "Paused"});
    if (connectorBuildDiffers(member)) facts.push({label: "Connector", role: "note", value: connectorBuildNote});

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

/** "Weekly limit"; several windows of one kind are told apart by bucket and slot. */
function limitLabel(window: RuntimeLimitWindow, all: RuntimeLimitWindow[]): string {
  const kind = window.kind === "five_hour" ? "5-hour" : window.kind === "weekly" ? "Weekly" : `${window.window_minutes}-minute`;
  const shared = all.filter((other) => other.kind === window.kind && other.window_minutes === window.window_minutes).length > 1;
  return shared ? `${kind} (${window.bucket_label ?? window.bucket_id} ${window.slot})` : kind;
}

function tokens(count: number): string {
  return count >= 1_000_000 ? `${Math.round(count / 100_000) / 10}M` : count >= 1000 ? `${Math.round(count / 100) / 10}k` : String(count);
}

function usageOrder(window: RuntimeLimitWindow): number { return window.kind === "five_hour" ? 0 : window.kind === "weekly" ? 1 : 2 + window.window_minutes; }
