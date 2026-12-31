import {Icon} from "./icons";
import {useMessageFromCard} from "./message-from-card";
import {memberContext} from "./composition";
import {adapterName, newestPendingCommand, PendingWorkerStatus} from "./worker-ui";
import {MemberPresence} from "./member-presence";
import {useCallback, useEffect, useRef, useState, useSyncExternalStore, type ReactNode} from "react";
import {failureShown} from "./failure";
import {Avatar} from "./avatar";
import {connectorBuildDiffers, connectorBuildNoteText} from "./composition";
import {limitHue} from "./member-card-state";
import {adapterOffer, cardChipText, hostOffline, isManaged, memberBadge, ownerLimitHold, workerActivity} from "./member-row-state";
import type {RoomController} from "./state";
import {usageModelGroup, usageWindowName} from "./usage-window-label";
import {say, type Text} from "./words";
import {fullTime, formatResumeTime, formatTime} from "./time-format";
import type {LimitResumePolicy, Member, RuntimeLimitWindow, WorkerHost, WorkerCommand} from "./types";
import {useCopyFailureTooltip, useCopyFeedback} from "./copy-feedback";
import {Alert, Badge, Button, IconButton, InfoTip, Time, TruncatedText, useNarrow} from "./ui";
import {formattingLocale, t, useT} from "./i18n";
import {useWorkerResources, type WorkerResourceFact} from "./resources-ui";

/** A translated sentence with a React node inside it: the template is rendered with a marker where the node goes. */
function withSlot(key: string, node: ReactNode): ReactNode {
  const [before, after = ""] = t(key, {time: "\u0001"}).split("\u0001");
  return <>{before}{node}{after}</>;
}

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
export type CardAction = "model" | "autocompact" | "conversation" | "commands" | "message";
export function cardOffers(member: Member, operator: boolean, hostsLoaded: boolean, hosts: WorkerHost[]) {
  const online = hostsLoaded && !hostOffline(member, hosts);
  const offer = adapterOffer(member, hosts);
  const workerState = member.worker?.state;
  return {model: operator && isManaged(member) && online && (workerState === "running" || workerState === "limited" || workerState === "stopped" || workerState === "needs_you") && offer.change_model,
    autocompact: operator && isManaged(member) && online && Boolean(member.worker) && offer.autocompact,
    conversation: operator && isManaged(member) && online && Boolean(member.worker), commands: operator && isManaged(member)};
}
export function BoundMemberCard({member, controller, titleID, onClose, onAction, part = "all"}: {member: Member; controller: RoomController; titleID?: string; onClose?: () => void;
  /** A sheet shows the header as its own heading, then the rest as its body. */
  part?: "all" | "header" | "rest"; onAction?: (action: CardAction) => void}) {
  const t = useT();
  const workers = useSyncExternalStore(controller.workers.subscribe, controller.workers.current, controller.workers.current);
  const [, tick] = useState(0);
  useEffect(() => { const timer = window.setInterval(() => tick(value => value + 1), 30_000); return () => window.clearInterval(timer); }, []);
  const room = useSyncExternalStore(useCallback(listener => controller.subscribe(listener), [controller]), useCallback(() => controller.current(), [controller]), useCallback(() => controller.current(), [controller]));
  const operator = room.snapshot?.caller.role === "operator";
  const project = useSyncExternalStore(useCallback(listener => controller.project.subscribe(listener), [controller]), useCallback(() => controller.project.current(), [controller]), useCallback(() => controller.project.current(), [controller]));
  const offers = cardOffers(member, operator, workers.hostsLoaded, workers.hosts);
  const watchesResources = part !== "header" && operator && isManaged(member);
  const resourceFact = useWorkerResources(controller.runtime, member.id, watchesResources);
  const resources = watchesResources && member.worker?.state === "running" ? resourceFact : undefined;
  const messaging = useMessageFromCard();
  const canMessage = Boolean(onAction && messaging?.canMessage(member.id));
  const retry = operator && ownerLimitHold(member);
  const [retrying, setRetrying] = useState(false), [retryError, setRetryError] = useState<Text>();
  const tryNow = async () => {
    setRetrying(true);
    setRetryError(undefined);
    try { await controller.retryMemberLimit(member.id); }
    catch (error) { setRetryError(failureShown(error)); }
    finally { setRetrying(false); }
  };
  const change = (action: CardAction) => onAction ? () => onAction(action) : undefined;
  const pending = newestPendingCommand(workers.openCommands, member.id);
  return <>{part !== "rest" && <MemberCardHeader member={member} limitResume={project.limitResume} pending={pending?.command} hosts={workers.hostsLoaded ? workers.hosts : undefined} titleID={titleID} onClose={onClose} />}
    {part !== "header" && <>{pending && <PendingWorkerStatus item={pending} busy={member.worker?.state === "running" && member.worker.sub_state === "busy"}/>}{isManaged(member) && <WorkerCardResult member={member} controller={controller}/>}
      <MemberCardBody member={member} resources={resources} managerOffline={workers.hostsLoaded && hostOffline(member, workers.hosts)} changes={{[t("memberCard.fact.model")]: offers.model ? change("model") : undefined, [t("memberCard.fact.autocompact")]: offers.autocompact ? change("autocompact") : undefined}}/>
      {retryError && <Alert tone="error" title={say(retryError)}/>}
      {retry && <div className="member-card-footer"><Button size="sm" disabled={retrying} onClick={()=>void tryNow()}>{t("member.tryNow")}</Button></div>}
      {(offers.conversation || offers.commands || canMessage) && <div className="member-card-footer">
        {(offers.conversation || offers.commands) && <Button size="sm" onClick={() => onAction?.(offers.conversation ? "conversation" : "commands")}>{offers.conversation ? t("memberCard.conversation") : t("memberCard.actions")}</Button>}
        {canMessage && <Button size="sm" variant="outline" aria-label={t("memberCard.messageName", {name: member.display_name})} onClick={() => onAction?.("message")}>{t("memberCard.message")}</Button>}
      </div>}</>}</>;
}

function commandKind(kind: string): string | undefined {
  switch (kind) {
    case "create": return t("memberCard.cmd.create");
    case "add_existing": return t("memberCard.cmd.add_existing");
    case "pause": return t("memberCard.cmd.pause");
    case "resume": return t("memberCard.cmd.resume");
    case "start": return t("memberCard.cmd.start");
    case "stop": return t("memberCard.cmd.stop");
    case "clear": return t("memberCard.cmd.clear");
    case "compact": return t("memberCard.cmd.compact");
    case "change_model": return t("memberCard.cmd.change_model");
    case "change_autocompact": return t("memberCard.cmd.change_autocompact");
    case "stop_task": return t("memberCard.cmd.stop_task");
    case "remove": return t("memberCard.cmd.remove");
    default: return undefined;
  }
}
function commandState(state: string): string | undefined {
  switch (state) {
    case "pending": return t("memberCard.state.pending");
    case "done": return t("memberCard.state.done");
    case "refused": return t("memberCard.state.refused");
    case "failed": return t("memberCard.state.failed");
    case "unknown": return t("memberCard.state.unknown");
    default: return undefined;
  }
}

/** The result lifetime starts at its hint's read, even if the card opens later. */
export function WorkerCardResult({member, controller}: {member: Member; controller: RoomController}) {
  const t = useT();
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
  return shown ? <Alert tone={shown.state === "unknown" ? "warning" : "error"} title={shown.result_text ? t("memberCard.resultTitleText", {kind: commandKind(shown.kind), state: commandState(shown.state), text: shown.result_text}) : t("memberCard.resultTitle", {kind: commandKind(shown.kind), state: commandState(shown.state)})}/> : null;
}

export function WorkerCardCommands({member, controller}: {member: Member; controller: RoomController}) {
  const t = useT();
  const workers = useSyncExternalStore(controller.workers.subscribe, controller.workers.current, controller.workers.current);
  const room = useSyncExternalStore(useCallback(listener => controller.subscribe(listener), [controller]), useCallback(() => controller.current(), [controller]), useCallback(() => controller.current(), [controller]));
  const [retry, setRetry] = useState(0);
  const [history, setHistory] = useState<{items: WorkerCommand[]; hasMore: boolean; older: boolean}>({items: [], hasMore: false, older: false});
  const [error, setError] = useState<Text>();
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
    }, cause => {if (active && alive.current && version === firstRead.current) setError(failureShown(cause));})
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
    } catch (cause) {if (alive.current && version === firstRead.current) setError(failureShown(cause));}
    finally {if (alive.current && version === firstRead.current) setLoading(false);}
  }
  const sender = (command: WorkerCommand) => command.sender.kind === "operator" ? t("memberCard.byCommandLine") : room.snapshot?.members.find(item => item.id === command.sender.member_id && item.membership !== "dismissed" && !item.dismissed_at)?.display_name;
  return <section className="worker-history">
        {error && <><p role="alert">{t("memberCard.loadActionsFailed", {error: say(error)})}</p><Button variant="outline" size="sm" onClick={() => setRetry(value => value + 1)}>{t("memberCard.tryAgain")}</Button></>}
        {!error && !loading && history.items.length === 0 && <p>{t("memberCard.noActions")}</p>}
        <ol>{history.items.map(command => <li key={command.command_id}>
          <p>{t("memberCard.resultTitle", {kind: commandKind(command.kind), state: commandState(command.state)})}</p>
          <p><Time value={command.created_at}/> · {command.sender.kind === "operator" ? sender(command) : sender(command) ? t("memberCard.byMember", {name: sender(command)}) : t("memberCard.byRemoved")}</p>
          {command.result_text?.trim() && <p>{command.result_text}</p>}
        </li>)}</ol>
        {history.hasMore && <Button variant="outline" size="sm" disabled={loading} onClick={() => void more()}>{t("memberCard.showMore")}</Button>}
    </section>;
}

/** Why the turn failed: the app's own message as plain text behind an info icon, with a button that copies it exactly. */
function TurnFailureDetail({detail}: {detail: string}) {
  const t = useT();
  const {outcome, copy} = useCopyFeedback(detail);
  const copied = outcome === "copied";
  const status = outcome ? t(copied ? "ui.copied" : "ui.copyFailed") : "";
  const button = useCopyFailureTooltip(outcome === "failed" ? status : "");
  return <InfoTip kind="info" label="" name={t("memberCard.turnFailed")} interactive>
    <p className="turn-failure-detail" dir="auto" tabIndex={0}>{detail}</p>
    <IconButton ref={button} icon={copied ? "check" : "copy"} label={t("memberCard.copyDetail")} variant="ghost" data-tooltip={copied ? status : t("memberCard.copyDetail")} onClick={() => copy(detail)} />
    <span className="visually-hidden" role="status">{status}</span>
  </InfoTip>;
}

/** The avatar, the name and what they are (their status chip, and for an agent whether managed and in which app). */
export function MemberCardHeader({member, hosts, titleID, onClose, pending, limitResume}: {member: Member; limitResume?: LimitResumePolicy; pending?: Pick<WorkerCommand, "kind" | "state">; hosts?: WorkerHost[]; titleID?: string; onClose?: () => void}) {
  const t = useT();
  const narrow = useNarrow();
  const badge = memberBadge(member, pending);
  const busyActivity = member.kind === "agent" && (badge.kind === "busy" || badge.showsBusy);
  const presenceOnly = badge.kind === "online" || badge.kind === "offline";
  // A limited worker says when it resumes; its reason repeats the badge, so it is not added.
  const resumes = isManaged(member) && member.worker?.state === "limited" && member.worker.resumes_at ? member.worker.resumes_at : undefined;
  const hold = ownerLimitHold(member);
  let activityText = badge.label;
  if (hold) {
    if (limitResume === "never") activityText = t("memberCard.badgeWaitingForYou", {label: badge.label});
    else if (hold.resets_at) activityText = t("memberCard.badgeResumes", {label: badge.label, time: formatResumeTime(hold.resets_at)});
    else activityText = t("memberCard.badgeTriesAgain", {label: badge.label, time: formatResumeTime(hold.retry_at)});
  } else if (isManaged(member) && member.worker?.state === "limited") {
    activityText = resumes
      ? t("memberCard.badgeResumes", {label: badge.label, time: formatResumeTime(resumes)})
      : t("memberCard.badgeWaitingForYou", {label: badge.label});
  }
  const managerOffline = Boolean(hosts && hostOffline(member, hosts));
  const app = appName(member);
  const chipText = cardChipText(member, app);
  return <><div className="member-card-head" data-managed={isManaged(member) || undefined}>
    <Avatar memberID={member.id} size={40} />
    <div className="member-card-identity">
      <div className="member-card-name-line"><strong id={titleID} className="member-card-name" dir="auto" data-detect-ignore title={isManaged(member) ? member.display_name : undefined}>{member.display_name}</strong></div>
      <div className="member-card-chips">
        {!managerOffline && (member.kind !== "human" || !presenceOnly) && <Badge tone={badge.tone} dot={busyActivity ? "activity" : presenceOnly} data-agent-activity={member.kind === "agent" || undefined} data-fixed={!presenceOnly && !resumes && (badge.kind === "busy" || badge.kind === "idle") || undefined} className={presenceOnly ? "person-presence-dot" : undefined} aria-hidden={presenceOnly || undefined}>{presenceOnly ? null : <span>{activityText}</span>}</Badge>}
        {managerOffline && <Badge tone="neutral">{t("memberCard.managerOfflineReported")} <Time value={member.worker!.reported_at}/></Badge>}
        {managerOffline && member.mail_paused && <Badge tone="neutral">{t("memberRow.messagesPaused")}</Badge>}
        {!isManaged(member) && <MemberPresence member={member}/>}
        {!managerOffline && member.kind !== "human" && chipText && <Badge tone="neutral">{chipText}</Badge>}
      </div>
      {isManaged(member) && !managerOffline && member.worker?.state !== "limited" && member.worker?.reason && <p className="member-card-reason">{member.worker.reason}{member.worker.reason_detail && <TurnFailureDetail detail={member.worker.reason_detail}/>}</p>}
    </div>
    {onClose && <IconButton icon="close" label={t("memberCard.close")} variant="ghost" className="member-card-close" onClick={onClose} />}
  </div>
  {isManaged(member) && member.presence === "offline" && <MemberPresence member={member}/>}
  {member.description && <p className="member-card-description" data-managed={isManaged(member) || undefined} title={isManaged(member) && !narrow ? member.description : undefined}>{member.description}</p>}
  {!managerOffline && workerActivity(member) && <p className="worker-activity" title={workerActivity(member)}>{workerActivity(member)}</p>}</>;

}

export function autocompactFact(value: "auto" | number | null): string | undefined {
  return value === null ? undefined : value === "auto" ? t("memberCard.autocompactDefault") : t("memberCard.autocompactTokens", {value: new Intl.NumberFormat(formattingLocale(), {maximumFractionDigits: 3, useGrouping: false}).format(value / 1000)});
}
type Fact = {label: string; value: React.ReactNode; historical?: boolean; role?: "note"; resources?: WorkerResourceFact};

/** What shows under the header: the one note about earlier sessions, then the facts it describes. */
export function MemberCardBody({member, formatTime: render, changes = {}, managerOffline = false, resources}: {member: Member; managerOffline?: boolean; resources?: WorkerResourceFact; formatTime?: (value: string) => ReactNode; changes?: Record<string, (() => void) | undefined>}) {
  const t = useT();
  const modelLabel = t("memberCard.fact.model");
  const hidden = managerOffline ? [modelLabel, t("memberCard.fact.usage"), t("memberCard.fact.limits"), t("memberCard.fact.subagents")] : [];
  const facts = memberFacts(member, render ?? ((value) => <Time value={value} />)).filter(fact => !hidden.includes(fact.label));
  for (const [label,edit] of Object.entries(changes)) if (edit && !facts.some(fact => fact.label === label)) facts.splice(label === modelLabel ? 0 : facts[0]?.label === modelLabel ? 1 : 0, 0, {label, value: t("memberCard.notReported")});
  if (resources) {
    const index = facts.findIndex(fact => fact.label === t("memberCard.fact.delivery") || fact.role === "note");
    facts.splice(index === -1 ? facts.length : index, 0, {label: t("memberCard.fact.resources"), value: resources.value, resources});
  }
  const note = sessionNote(member, facts);
  return <>{note && <p className="member-card-note">{note}</p>}<dl className="member-facts ui-fact-list">{facts.map(fact => <div key={fact.label} className="fact" data-historical={fact.historical || undefined} role={fact.role}><dt>{fact.label}</dt><dd className={fact.resources ? "member-resource-value" : undefined} data-muted={fact.resources?.muted || undefined} title={fact.resources?.title} data-short={typeof fact.value === "string" && fact.value.length <= 20 ? "" : undefined}>{changes[fact.label] ? <Button variant="ghost" className="member-value-button ui-text-action" aria-label={t("memberCard.factAria", {label: fact.label, value: fact.value})} aria-haspopup="dialog" data-tooltip={fact.label === modelLabel ? t("memberCard.changeModel") : t("memberCard.changeAutocompact")} title={String(fact.value)} onClick={changes[fact.label]}><span dir={fact.label === modelLabel ? "auto" : undefined}>{fact.value}</span><Icon name="caret-down"/></Button> : fact.label === modelLabel ? <bdi dir="auto">{fact.value}</bdi> : fact.value}</dd></div>)}</dl></>;
}

/** The single note about a card's values: an offline member's values, or some earlier session's, are stated once, not per field. */
function sessionNote(member: Member, facts: Fact[]): string | undefined {
  if (member.presence === "offline" && member.kind !== "human") {
    return t("memberCard.noteOffline");
  }
  return member.kind !== "human" && facts.some((fact) => fact.historical) ? t("memberCard.noteEarlier") : undefined;
}

/** Profile facts use the confirmed worker report for managed models and quota. */
export function memberFacts(member: Member, time: (value: string) => ReactNode): Fact[] {
  const runtime = member.runtime;
  const facts: Fact[] = [];
  const human = member.kind === "human";
  const observed = isManaged(member) ? [member.worker?.model, member.worker?.effort].filter(Boolean).join(" · ") : runtime?.model ? [runtime.model.id, runtime.model.effort].filter(Boolean).join(" · ") : undefined;
  if (observed) facts.push({label:t("memberCard.fact.model"), historical:!isManaged(member) && runtime?.model?.historical, value:observed});
  if (isManaged(member) && member.worker) {
    const compact = autocompactFact(member.worker.autocompact);
    if (compact) facts.push({label: t("memberCard.fact.autocompact"), value: compact});
    // A managed worker's usage windows come in its own report, shown like an owner-run agent's limits.

  }
  const context = memberContext(member);
  if (context) {
    const {used_tokens, window_tokens} = context;
    facts.push({label: t("memberCard.fact.context"), historical: context.historical, value: window_tokens
      ? <Bar label={t("memberCard.contextUsed")} percent={used_tokens / window_tokens * 100} text={t("memberCard.contextOf", {used: tokens(used_tokens), total: tokens(window_tokens), percent: Math.round(used_tokens / window_tokens * 100)})} />
      : t("memberCard.contextTokens", {used: tokens(used_tokens)})});
  }
  if (isManaged(member) && member.worker && !member.worker.limits.length) facts.push({label:t("memberCard.fact.limits"),value:t("memberCard.limitsNotReported", {adapter: adapterName(member.worker.adapter)})});
  const windows = isManaged(member) ? member.worker?.limits ?? [] : runtime?.limits ?? [];
  if (windows.length) facts.push({label: t("memberCard.fact.usage"), historical: windows.some(window => window.historical), value: <span className="member-usage">{[...windows].sort((a,b) => usageOrder(a) - usageOrder(b) || a.window_minutes - b.window_minutes || a.bucket_id.localeCompare(b.bucket_id) || a.slot.localeCompare(b.slot)).map(window => {
    const label = limitLabel(window, windows);
    const caption = t("memberCard.usageCaption", {label, percent: Math.round(window.used_percent)});
    return <span className="member-usage-block" key={`${window.bucket_id}:${window.slot}`} data-historical={window.historical || undefined}>
      <Bar label={t("memberCard.limitLabel", {label})} percent={window.used_percent} hue={limitHue(window.used_percent)} valueText={limitText(window.used_percent, window.resets_at)}
        text={window.resets_at ? <>{caption} · <span className="limit-reset" title={fullTime(window.resets_at)}>{t("memberCard.resets", {time: formatTime(window.resets_at)})}</span></> : caption}/>
    </span>;
  })}</span>});
  if (runtime?.plan) facts.push({label: t("memberCard.fact.plan"), value: runtime.plan.name, historical: runtime.plan.historical});
  if (runtime?.credits) {
    const credits = runtime.credits.unlimited ? t("memberCard.unlimited") : runtime.credits.balance ?? (runtime.credits.has_credits === false ? t("memberCard.noneLeft") : runtime.credits.has_credits ? t("memberCard.available") : t("memberCard.unknown"));
    facts.push({label: t("memberCard.fact.credits"), value: credits, historical: runtime.credits.historical});
  }
  if (runtime?.session_cost) facts.push({label: t("memberCard.fact.sessionCost"), value: new Intl.NumberFormat(formattingLocale(), {style: "currency", currency: "USD", minimumFractionDigits: 2, maximumFractionDigits: 2, useGrouping: false}).format(runtime.session_cost.usd), historical: runtime.session_cost.historical});
  if (runtime?.subagents) facts.push({label: t("memberCard.fact.subagents"), value: t("memberCard.subagentsRunning", {count: runtime.subagents.running}), historical: runtime.subagents.historical});
  if (runtime?.compaction && runtime.compaction.in_progress !== null) {
    facts.push({label: t("memberCard.fact.compaction"), historical: runtime.compaction.historical, value: runtime.compaction.in_progress ? t("memberCard.inProgress")
      : runtime.compaction.last_finished_at ? withSlot("memberCard.lastFinished", time(runtime.compaction.last_finished_at)) : t("memberCard.notRunning")});
  }
  if (runtime?.branch) facts.push({label: t("memberCard.fact.branch"), value: runtime.branch.name, historical: runtime.branch.historical});
  if (runtime?.cwd) facts.push({label: t("memberCard.fact.folder"), historical: runtime.cwd.historical, value: <TruncatedText text={runtime.cwd.path} middle copyLabel={t("memberCard.copyFolder")} />});
  if (runtime?.title && runtime.title.text !== null) facts.push({label: t("memberCard.fact.conversation"), value: runtime.title.text, historical: runtime.title.historical});
  if (human) {
    if (member.human_status?.automatic) facts.push({label: t("memberCard.fact.status"), value: t("memberCard.setAutomatically")});
  } else {
    const activity = member.activity;
    // The status word is the card's badge; only what the badge cannot say is a row.
    if (activity?.reason || activity?.observed_at) {
      facts.push({label: t("memberCard.fact.activity"), historical: activity.historical, value: <>
        {activity.observed_at ? withSlot("memberCard.observed", time(activity.observed_at)) : null}
        {activity.reason && <span className="activity-reason">{activity.reason.summary}{activity.reason.retry_at ? <> {withSlot("memberCard.until", time(activity.reason.retry_at))}</> : ""}</span>}</>});
    }
    if (member.mail_paused) facts.push({label: t("memberCard.fact.delivery"), value: t("memberCard.paused")});
    if (connectorBuildDiffers(member)) facts.push({label: t("memberCard.fact.appConnection"), role: "note", value: connectorBuildNoteText()});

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
  return resetsAt ? t("memberCard.usedPercentResets", {percent: Math.round(used), time: render(resetsAt)}) : t("memberCard.usedPercent", {percent: Math.round(used)});
}

/** "Weekly limit"; several windows of one kind are told apart by bucket and slot. */
function limitLabel(window: RuntimeLimitWindow, all: RuntimeLimitWindow[]): string {
  const group = usageModelGroup(window);
  const shared = !group && all.filter((other) => other.kind === window.kind && other.window_minutes === window.window_minutes).length > 1;
  const suffix = group ?? (shared ? `${window.bucket_label ?? window.bucket_id} ${window.slot}` : undefined);
  return usageWindowName(window, suffix, true);
}

const oneDecimal = (value: number): string => new Intl.NumberFormat(formattingLocale(), {maximumFractionDigits: 1}).format(Math.round(value * 10) / 10);
function tokens(count: number): string {
  return count >= 1_000_000 ? t("memberCard.countM", {value: oneDecimal(count / 1_000_000)}) : count >= 1000 ? t("memberCard.countK", {value: oneDecimal(count / 1000)}) : new Intl.NumberFormat(formattingLocale()).format(count);
}

function usageOrder(window: RuntimeLimitWindow): number { return window.kind === "five_hour" ? 0 : window.kind === "weekly" ? 1 : 2 + window.window_minutes; }
