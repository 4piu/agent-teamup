import {createContext, useCallback, useContext, useEffect, useId, useMemo, useRef, useState, useSyncExternalStore} from "react";
import {badgeOf, canCancel, canSettleUncertain, conversationAccess, controlEventLabel, entryKey, fullKey, historyNotice, itemLabel, lastTurn, lastTurnFact, noteLabel, roomActionText, triggerLabel,
  type Clock, type ConversationController, type ConversationItem, type ConversationState, type Entry, type Excerpt, type LogTurn} from "./conversation";
import {IconButton} from "./icons";
import {useHeldRuntime} from "./member-menu";
import type {RoomController} from "./state";
import type {Member} from "./types";
import "./conversation.css";
import {ProcessesSection} from "./process-ui";

/** Opens a managed worker's Conversation panel; absent where there is no panel to open (a test, a closed room). */
export const ConversationOpener = createContext<((member: Member) => void) | undefined>(undefined);

const realClock: Clock = {now: () => Date.now(), later: (run, ms) => window.setTimeout(run, ms), cancel: (handle) => window.clearTimeout(handle as number)};

function whenText(value: string): string {
  const date = new Date(value);
  if (Number.isNaN(date.valueOf())) return value;
  const time = new Intl.DateTimeFormat(undefined, {timeStyle: "short"}).format(date);
  return date.toDateString() === new Date().toDateString() ? time : `${new Intl.DateTimeFormat(undefined, {month: "short", day: "numeric"}).format(date)}, ${time}`;
}

/** The "Conversation" button on a managed member's profile card. */
export function ConversationButton({member, controller}: {member: Member; controller: RoomController}) {
  const open = useContext(ConversationOpener);
  const [available, setAvailable] = useState(() => Boolean(conversationAccess(controller.runtime.current(), member.id)));
  useEffect(() => controller.runtime.subscribe((runtime) => setAvailable(Boolean(conversationAccess(runtime, member.id)))), [controller, member.id]);
  if (!open || !available || member.kind !== "agent") return null;
  return <button type="button" className="conversation-button" onClick={() => open(member)}>Conversation</button>;
}

/** The activity line's last-turn fact for a managed worker (U2), refreshed when its binding changes. */
export function LastTurnLine({member, controller}: {member: Member; controller: RoomController}) {
  const [binding, setBinding] = useState(() => controller.runtime.current().bindings.find((value) => value.member_id === member.id));
  useEffect(() => controller.runtime.subscribe((runtime) => setBinding(runtime.bindings.find((value) => value.member_id === member.id))), [controller, member.id]);
  const access = useMemo(() => binding ? conversationAccess({...controller.runtime.current(), bindings: [binding]}, member.id) : undefined, [binding, controller, member.id]);
  useEffect(() => { if (access?.canTurns && binding) controller.lastTurns.observe(binding); }, [access?.canTurns, binding, controller]);
  useEffect(() => {
    if (!access?.canTurns || !binding) return;
    let first = true;
    return controller.subscribe(() => {
      if (first) { first = false; return; }
      controller.lastTurns.nudge(binding);
    });
  }, [access?.canTurns, binding, controller]);
  useSyncExternalStore(controller.lastTurns.subscribe, controller.lastTurns.snapshot, controller.lastTurns.snapshot);
  const [now, setNow] = useState(() => Date.now());
  useEffect(() => { const timer = window.setInterval(() => setNow(Date.now()), 30_000); return () => window.clearInterval(timer); }, []);
  const fact = binding && access?.canTurns && member.activity?.status !== "busy" ? lastTurnFact(controller.lastTurns.get(binding.binding_id), now) : undefined;
  if (!fact) return null;
  return <span className="last-turn-fact" data-warn={fact.warn || undefined}>{fact.text}</span>;
}

function useController(controller: RoomController, bindingID: string | undefined, memberID: string): {conversation?: ConversationController; state?: ConversationState} {
  const conversation = useMemo(() => bindingID ? controller.openConversation(bindingID, memberID, realClock) : undefined, [controller, bindingID, memberID]);
  const [state, setState] = useState<ConversationState>();
  useEffect(() => {
    if (!conversation) { setState(undefined); return; }
    setState(conversation.current());
    const unsubscribe = conversation.subscribe(setState);
    conversation.start();
    return () => { unsubscribe(); conversation.stop(); };
  }, [conversation]);
  return {conversation, state};
}

/**
 * A managed worker's conversation as a side panel (full screen on a phone): its turns newest first, each with what
 * triggered it, how it ended and what the worker did in the room, the items inside it on request, and a composer
 * for a direct message that goes to the worker alone.
 */
export function ConversationPanel({member, controller, nameOf, onClose, onShowMessage}: {member: Member; controller: RoomController; nameOf: (memberID: string) => string | undefined; onClose: () => void;
  onShowMessage: (messageID: string, channelID?: string) => void}) {
  const dialog = useRef<HTMLDialogElement>(null);
  const titleID = useId();
  const runtime = useHeldRuntime(controller, true);
  const access = runtime ? conversationAccess(runtime, member.id) : undefined;
  const bindingID = access?.binding.binding_id;
  const {conversation, state} = useController(controller, bindingID, member.id);
  const binding = access?.binding;
  // A change of the worker's own state (it started, finished or paused) is a room event worth reading again for.
  useEffect(() => { conversation?.nudge(); }, [conversation, binding?.revision, binding?.turn_state, member.activity?.status]);
  useEffect(() => {
    if (!conversation) return;
    let first = true;
    return controller.subscribe(() => {
      if (first) { first = false; return; }
      conversation.nudge();
      if (binding && access?.canTurns) controller.lastTurns.nudge(binding);
    });
  }, [access?.canTurns, binding, controller, conversation]);
  useEffect(() => {
    const element = dialog.current;
    if (!element || element.open) return;
    element.showModal();
    return () => { if (element.open) element.close(); };
  }, []);
  const unavailable = runtime?.loaded && runtime.provenanceKnown && !access
    ? "The session manager does not offer this worker's conversation to you, or it does not manage this worker." : undefined;
  return <dialog ref={dialog} className="conversation-panel" aria-labelledby={titleID} onCancel={(event) => { event.preventDefault(); onClose(); }}>
    <header className="conversation-head">
      <h2 id={titleID}>Conversation with {member.display_name}</h2>
      <IconButton icon="close" label="Close" onClick={onClose} autoFocus />
    </header>
    {!runtime?.loaded && <p role="status" className="conversation-note">Loading…</p>}
    {unavailable && <p className="conversation-note" role="alert">{unavailable}</p>}
    {conversation && state && <ConversationBody conversation={conversation} state={state} member={member} nameOf={nameOf} canSend={access?.canSend ?? false} controller={controller} onShowMessage={onShowMessage} />}
  </dialog>;
}

function ConversationBody({conversation, state, member, nameOf, canSend, controller, onShowMessage}: {conversation: ConversationController; state: ConversationState; member: Member;
  nameOf: (memberID: string) => string | undefined; canSend: boolean; controller: RoomController; onShowMessage: (messageID: string, channelID?: string) => void}) {
  const notice = historyNotice(state.history);
  return <>
    <div className="conversation-scroll" tabIndex={0} role="region" aria-label="Turns, newest first">
      <ProcessesSection bindingID={conversation.bindingID} controller={controller}/>
      {notice && <p className="conversation-note" data-kind="history" role="status">{notice}</p>}
      {state.refreshError && <p className="conversation-note" data-kind="warn" role="status">Could not refresh: {state.refreshError}</p>}
      {state.status === "loading" && <p role="status" className="conversation-note">Loading the conversation…</p>}
      {state.status === "error" && <div className="conversation-note" data-kind="warn" role="alert"><p>{state.error}</p><button type="button" onClick={() => void conversation.refresh()}>Try again</button></div>}
      {state.status === "ready" && state.entries.length === 0 && <p className="conversation-note conversation-empty">
        {state.history.available ? `No turns yet. Send ${member.display_name} a direct message below to start one.` : "No turns are recorded here yet."}</p>}
      {state.entries.length > 0 && <ol className="conversation-turns">{state.entries.map((entry) =>
        <TurnCard key={entryKey(entry)} entry={entry} state={state} conversation={conversation} nameOf={nameOf} onShowMessage={onShowMessage} />)}</ol>}
      {state.nextCursor && <div className="conversation-more">
        <button type="button" disabled={state.loadingOlder} onClick={() => void conversation.loadOlder()}>{state.loadingOlder ? "Loading older turns…" : "Load older"}</button>
        {state.olderError && <p role="alert" className="conversation-error">{state.olderError}</p>}</div>}
    </div>
    {canSend ? <Composer conversation={conversation} state={state} member={member} controller={controller} />
      : <p className="conversation-note">This session manager does not offer direct messages to workers.</p>}
  </>;
}

function Composer({conversation, state, member, controller}: {conversation: ConversationController; state: ConversationState; member: Member; controller: RoomController}) {
  const [text, setText] = useState("");
  const [limit, setLimit] = useState<number>();
  const area = useRef<HTMLTextAreaElement>(null);
  const hintID = useId();
  useEffect(() => { let live = true; controller.attachmentLimits().then((value) => { if (live) setLimit(value.max_message_bytes); }, () => undefined); return () => { live = false; }; }, [controller]);
  const bytes = useMemo(() => new TextEncoder().encode(text).length, [text]);
  const tooLong = limit !== undefined && bytes > limit;
  const { composer } = state;
  const canSend = text.trim().length > 0 && !composer.sending && !composer.uncertain && !tooLong;
  const send = async () => {
    if (!canSend) return;
    if (await conversation.send(text)) { setText(""); area.current?.focus(); }
  };
  return <form className="conversation-composer" onSubmit={(event) => { event.preventDefault(); void send(); }}>
    <label htmlFor={`${hintID}-text`}>Direct message to {member.display_name}</label>
    <textarea id={`${hintID}-text`} ref={area} rows={3} value={text} disabled={composer.sending || composer.uncertain} aria-describedby={hintID}
      onChange={(event) => setText(event.target.value)} onKeyDown={(event) => { if (event.key === "Enter" && (event.ctrlKey || event.metaKey)) { event.preventDefault(); void send(); } }} />
    <p id={hintID} className="conversation-hint">Goes to {member.display_name} only. It is not a room message{limit !== undefined && bytes > limit * 0.9 ? `; ${bytes} of ${limit} bytes` : ""}.</p>
    {tooLong && <p role="alert" className="conversation-error">Too long: {bytes} of {limit} bytes.</p>}
    {composer.error && <p role="alert" className="conversation-error">{composer.error}</p>}
    <div className="conversation-composer-actions">
      {composer.uncertain ? <>
        <button type="button" className="primary" onClick={() => void conversation.retrySend().then((sent) => { if (sent) { setText(""); area.current?.focus(); } })}>Retry the same message</button>
        <button type="button" onClick={() => conversation.forgetSend()}>Check the conversation instead</button></>
        : <button type="submit" className="primary" disabled={!canSend}>{composer.sending ? "Sending…" : "Send"}</button>}
    </div>
  </form>;
}

function TurnCard({entry, state, conversation, nameOf, onShowMessage}: {entry: Entry; state: ConversationState; conversation: ConversationController; nameOf: (memberID: string) => string | undefined;
  onShowMessage: (messageID: string, channelID?: string) => void}) {
  const [open, setOpen] = useState(false);
  const itemsID = useId();
  const key = entryKey(entry);
  const badge = badgeOf(entry);
  const events = entry.turns.flatMap((turn) => turn.control_events);
  const actions = roomActionText(state.roomActions[key] === "unknown" ? undefined : state.roomActions[key]);
  const items = entry.native?.items ?? [];
  const pending = entry.turns.filter(canCancel), uncertain = entry.turns.filter(canSettleUncertain);
  const log = lastTurn(entry);
  return <li className="turn" data-source={entry.source} data-tone={badge.tone}>
    <div className="turn-head">
      <span className="chip trigger-chip">{triggerLabel(entry, nameOf)}</span>
      <span className="chip badge-chip" data-tone={badge.tone} title={badge.detail}>{badge.label}</span>
      <time dateTime={entry.at}>{whenText(entry.at)}</time>
    </div>
    {badge.detail && <p className="turn-detail">{badge.detail}</p>}
    {events.length > 0 && <ul className="turn-events">{events.map((event, index) => <li key={index}>{controlEventLabel(event, whenText)}</li>)}</ul>}
    {actions && <RoomActionFact actions={state.roomActions[key] === "unknown" ? undefined : state.roomActions[key]} onShowMessage={onShowMessage} />}
    {entry.notes?.map((note) => <p key={note} className="turn-note">{noteLabel(note)}</p>)}
    {entry.native && <>
      <button type="button" className="turn-toggle" aria-expanded={open} aria-controls={itemsID} onClick={() => setOpen(!open)}>{open ? "Hide" : "Show"} items ({items.length})</button>
      {open && <ol id={itemsID} className="turn-items">{items.length === 0 ? <li className="turn-note">No items are recorded for this turn.</li>
        : items.map((item) => <ItemRow key={item.id} entry={entry} item={item} state={state} conversation={conversation} />)}</ol>}</>}
    {!entry.native && log && <p className="turn-note">Direct message, {log.text_bytes} bytes. Teamup keeps the text only until the worker has taken it.</p>}
    {pending.map((turn) => <MessageAction key={turn.turn_id} turn={turn} state={state} conversation={conversation}>
      <button type="button" disabled={state.actions[turn.turn_id]?.busy} onClick={() => void conversation.cancel(turn.turn_id)}>Cancel</button></MessageAction>)}
    {uncertain.map((turn) => <MessageAction key={turn.turn_id} turn={turn} state={state} conversation={conversation}>
      <p className="turn-detail">Teamup cannot tell whether the worker received this message. Send again may deliver it twice; Discard drops it.</p>
      <button type="button" className="primary" disabled={state.actions[turn.turn_id]?.busy} onClick={() => void conversation.resend(turn.turn_id)}>Send again</button>
      <button type="button" disabled={state.actions[turn.turn_id]?.busy} onClick={() => void conversation.discard(turn.turn_id)}>Discard</button></MessageAction>)}
  </li>;
}

function RoomActionFact({actions, onShowMessage}: {actions: import("./conversation").RoomActions | undefined; onShowMessage: (messageID: string, channelID?: string) => void}) {
  if (!actions) return null;
  if (!actions.sent.length && !actions.acknowledged.length) return <p className="turn-fact">No room action</p>;
  return <p className="turn-fact">Room actions: {[...actions.sent.map((item, index) =>
    <button type="button" className="question-link" key={`sent-${item.messageID}`} onClick={() => onShowMessage(item.messageID, item.channelID)}>sent message {index + 1}</button>),
  ...actions.acknowledged.map((item, index) => <button type="button" className="question-link" key={`ack-${item.messageID}`} onClick={() => onShowMessage(item.messageID)}>acknowledged message {index + 1}</button>)].map((item, index) => <span key={item.key}>{index ? ", " : ""}{item}</span>)}</p>;
}

function MessageAction({turn, state, conversation, children}: {turn: LogTurn; state: ConversationState; conversation: ConversationController; children: React.ReactNode}) {
  const action = state.actions[turn.turn_id];
  return <div className="turn-actions">{children}
    {action?.busy && <span role="status">Working…</span>}
    {action?.error && <p role="alert" className="conversation-error"><span>{action.error}</span> <button type="button" onClick={() => conversation.dismissActionError(turn.turn_id)}>Dismiss</button></p>}</div>;
}

function ItemRow({entry, item, state, conversation}: {entry: Entry; item: ConversationItem; state: ConversationState; conversation: ConversationController}) {
  return <li className="turn-item" data-kind={item.kind}>
    <div className="item-head"><strong>{itemLabel(item)}</strong>
      {item.live && <span className="chip live-chip">live</span>}
      {item.derived && <span className="chip" title="Teamup inferred this; the harness does not say it.">derived</span>}
      {item.tool && <span className="chip" data-tone={item.tool.status === "failed" ? "warn" : "neutral"}>{item.tool.status}</span>}
      {item.at && <time dateTime={item.at}>{whenText(item.at)}</time>}</div>
    {item.kind === "empty_reply" && <p className="turn-note">{item.derived ? "No reply was recorded for this turn." : "The harness recorded a reply with no text and no tool call."}</p>}
    {item.text && <Text entry={entry} item={item} part="text" excerpt={item.text} state={state} conversation={conversation} />}
    {item.tool?.arguments && <Text entry={entry} item={item} part="arguments" label="Arguments" excerpt={item.tool.arguments} state={state} conversation={conversation} />}
    {item.tool?.result && <Text entry={entry} item={item} part="result" label="Result" excerpt={item.tool.result} state={state} conversation={conversation} />}
    {item.tool?.exit_code !== undefined && <p className="turn-note">Exit code {item.tool.exit_code}</p>}
  </li>;
}

function Text({entry, item, part, label, excerpt, state, conversation}: {entry: Entry; item: ConversationItem; part: "text" | "arguments" | "result"; label?: string; excerpt: Excerpt;
  state: ConversationState; conversation: ConversationController}) {
  const full = state.full[fullKey(entry, item, part)];
  const shown = full?.state === "ready" ? full.text : excerpt.text;
  const more = useCallback(() => void conversation.showFull(entry, item, part), [conversation, entry, item, part]);
  return <div className="item-text">
    {label && <span className="item-label">{label}</span>}
    <pre>{shown}</pre>
    {excerpt.truncated && full?.state !== "ready" && <p className="item-more">
      {full?.state === "loading" ? <span role="status">Loading the full text…</span>
        : full?.state === "too_large" ? <span>Too large to show here: {full.bytes} bytes, more than the {full.budget} byte limit.</span>
        : full?.state === "unavailable" ? <span role="alert">History unavailable: {full.summary}</span>
        : <>
          {full?.state === "failed" && <span role="alert">{full.message} </span>}
          <button type="button" onClick={more}>Show full</button> <span className="item-size">{excerpt.bytes} bytes</span></>}</p>}
  </div>;
}
