import {useCallback, useEffect, useId, useLayoutEffect, useMemo, useRef, useState, useSyncExternalStore} from "react";
import {fullKey, type ConversationController, type ConversationItem, type ConversationState, type Entry, type Excerpt, type RoomActions} from "./conversation";
import {Avatar} from "./avatar";
import {Icon} from "./icons";
import {renderMarkdown} from "./markdown";
import {RenderedHTML} from "./message-row";
import {duration, ProcessesSection} from "./process-ui";
import type {RoomController} from "./state";
import type {Member, WorkerBindingSummary} from "./types";
import {Badge, Button, ListRow, Popover, Textarea, Time} from "./ui";
import {formatTime} from "./time-format";
import {buildRows, cancelRestore, enterSends, firstWords, processCount, queuedItems, scrollPlan, sendLabel, toolSummary, TurnEndAnnouncer, workingNow,
  type QueuedItem, type Row} from "./transcript";

// The managed worker's conversation drawn as a chat transcript (contract AT-83 §3, §4, §6). The rows, the Queued strip and the
// key rule are decided in transcript.ts; this file only draws them and keeps the reading position.

// ---- Scrolling --------------------------------------------------------------------------------------------

const bottomSlack = 48;

/**
 * Opens at the latest row, follows new rows while the reader is at the bottom, keeps the reader's row when older rows are
 * prepended or the content resizes, and never moves a reader who scrolled up (they get "Jump to latest").
 */
function useTranscriptScroll(first: string | undefined, last: string | undefined, resetKey: string) {
  const scroller = useRef<HTMLDivElement>(null);
  const list = useRef<HTMLOListElement>(null);
  const atBottom = useRef(true);
  const anchor = useRef<{id: string; offset: number}>(undefined);
  const lastTop = useRef(0);
  // The position our own correction set, so the scroll event it causes is not mistaken for the reader moving.
  const corrected = useRef<number>(undefined);
  const previous = useRef<{first?: string; last?: string; resetKey: string}>({resetKey});
  const [away, setAway] = useState(false);

  const record = useCallback((chooseAnchor: boolean) => {
    const element = scroller.current;
    if (!element) return;
    atBottom.current = element.scrollHeight - element.scrollTop - element.clientHeight <= bottomSlack;
    setAway(!atBottom.current);
    if (!chooseAnchor && anchor.current) return;
    const top = element.getBoundingClientRect().top;
    // The first row that starts inside the view; growth above it is then compensated exactly. A row taller than the view is the fallback.
    const rows = [...element.querySelectorAll<HTMLElement>("[data-row-id]")];
    const visible = rows.find((row) => row.getBoundingClientRect().top >= top - 0.5) ?? rows.find((row) => row.getBoundingClientRect().bottom > top);
    anchor.current = visible ? {id: visible.dataset.rowId!, offset: visible.getBoundingClientRect().top - top} : undefined;
  }, []);
  const place = useCallback((element: HTMLElement, top: number) => {
    const before = element.scrollTop;
    element.scrollTop = top;
    lastTop.current = element.scrollTop;
    corrected.current = element.scrollTop === before ? undefined : element.scrollTop;
  }, []);
  const toBottom = useCallback(() => { const element = scroller.current; if (element) place(element, element.scrollHeight); }, [place]);
  const restore = useCallback(() => {
    const element = scroller.current, kept = anchor.current;
    const row = kept && element?.querySelector<HTMLElement>(`[data-row-id="${CSS.escape(kept.id)}"]`);
    if (!element || !kept || !row) return false;
    place(element, element.scrollTop + row.getBoundingClientRect().top - element.getBoundingClientRect().top - kept.offset);
    return true;
  }, [place]);

  useLayoutEffect(() => {
    const element = scroller.current;
    if (!element) return;
    const before = previous.current;
    const plan = before.resetKey !== resetKey ? "bottom" : scrollPlan({atBottom: atBottom.current, first: before.first, last: before.last}, {first, last});
    if (plan === "bottom") { toBottom(); atBottom.current = true; }
    else if (plan === "anchor") restore();
    previous.current = {first, last, resetKey};
    record(plan !== "keep");
  }, [first, last, resetKey, record, restore, toBottom]);

  // Late layout (Markdown, an expanded row, the composer or the keyboard) must not move the reader.
  useLayoutEffect(() => {
    const element = scroller.current, content = list.current;
    if (!element || !content || typeof ResizeObserver === "undefined") return;
    const observer = new ResizeObserver(() => { if (atBottom.current) toBottom(); else restore(); });
    observer.observe(element);
    observer.observe(content);
    return () => observer.disconnect();
  }, [restore, toBottom]);

  // Content that grows under a reader at the bottom is not the reader scrolling away: only an upward scroll, or arriving back
  // within reach of the bottom, changes whether the view follows.
  const onScroll = useCallback(() => {
    const element = scroller.current;
    if (!element) return;
    if (corrected.current !== undefined && Math.abs(element.scrollTop - corrected.current) <= 1) { corrected.current = undefined; return; }
    const up = element.scrollTop < lastTop.current - 1;
    lastTop.current = element.scrollTop;
    const gap = element.scrollHeight - element.scrollTop - element.clientHeight;
    if (atBottom.current && !up && gap > bottomSlack) return;
    record(true);
  }, [record]);
  const jump = useCallback(() => { atBottom.current = true; setAway(false); toBottom(); }, [toBottom]);
  return {scroller, list, onScroll, jump, away};
}

// ---- The coarse-pointer rule ---------------------------------------------------------------------------------

const coarseQuery = "(pointer: coarse)";
/** The stable media query, read at mount and on its change event; never inferred from one pointer event. */
function useCoarsePointer(): boolean {
  const subscribe = useCallback((notify: () => void) => {
    const query = window.matchMedia?.(coarseQuery);
    query?.addEventListener("change", notify);
    return () => query?.removeEventListener("change", notify);
  }, []);
  return useSyncExternalStore(subscribe, () => window.matchMedia?.(coarseQuery).matches ?? false, () => false);
}

// ---- The body ---------------------------------------------------------------------------------------------

export function ConversationBody({conversation, state, member, binding, selfID, nameOf, canSend, canSteer = false, controller, onShowMessage}: {conversation: ConversationController; state: ConversationState;
  member: Member; binding?: WorkerBindingSummary; selfID?: string; nameOf: (memberID: string) => string | undefined; canSend: boolean; canSteer?: boolean; controller: RoomController;
  onShowMessage: (messageID: string, channelID?: string) => void}) {
  const [draft, setDraft] = useState("");
  const [notice, setNotice] = useState<string>();
  const draftRef = useRef(draft);
  draftRef.current = draft;
  const area = useRef<HTMLTextAreaElement>(null);
  const rows = useMemo(() => buildRows(state.entries, state.history, {selfID, nameOf, workerName: member.display_name, formatTime: formatTime, roomActions: state.roomActions, roomActionFailures: state.roomActionFailures}),
    [state.entries, state.history, state.roomActions, state.roomActionFailures, selfID, nameOf, member.display_name]);
  const queued = useMemo(() => queuedItems(state.entries, (id) => id && id === selfID ? "You" : (id && nameOf(id)) || "Someone"), [state.entries, selfID, nameOf]);
  const working = workingNow(state.entries);
  const processes = processCount(binding);
  const { scroller, list, onScroll, jump, away } = useTranscriptScroll(rows[0]?.id, rows.at(-1)?.id, conversation.bindingID);

  const announcer = useRef(new TurnEndAnnouncer());
  const [announcement, setAnnouncement] = useState("");
  useEffect(() => {
    if (state.status !== "ready") return;
    const text = announcer.current.observe(rows);
    if (text) setAnnouncement(text);
  }, [rows, state.status]);

  const afterRemoval = (cancelled?: QueuedItem) => {
    if (cancelled) {
      const restored = cancelRestore(draftRef.current, cancelled);
      setDraft(restored.draft);
      setNotice(restored.notice);
    }
    area.current?.focus();
  };

  // Steer: the head's own action. A refusal for a stale capability refreshes the worker summary the offer came from.
  const steer = async (item: QueuedItem) => {
    const result = await conversation.steer(item.turnID);
    if (result === "stale") void controller.runtime.refreshWorkers();
    if (result === "accepted") area.current?.focus();
  };

  return <>
    {state.status === "loading" && <p role="status" className="conversation-note">Loading the conversation…</p>}
    {state.status === "error" && <div className="conversation-note" data-kind="warn" role="alert"><p>{state.error}</p><Button variant="outline" size="sm" type="button" onClick={() => void conversation.refresh()}>Try again</Button></div>}
    {state.refreshError && <p className="conversation-note" data-kind="warn" role="status">Could not refresh: {state.refreshError}</p>}
    {state.nextCursor && <div className="conversation-more">
      <Button variant="ghost" type="button" disabled={state.loadingOlder} onClick={() => void conversation.loadOlder()}>{state.loadingOlder ? "Loading earlier…" : "Load earlier"}</Button>
      {state.olderError && <p role="alert" className="conversation-error">{state.olderError}</p>}</div>}
    <div className="transcript-frame">
      <div className="transcript-scroll" ref={scroller} onScroll={onScroll} tabIndex={0} role="log" aria-live="off" aria-label={`Conversation with ${member.display_name}`}>
        {state.status === "ready" && rows.length === 0 && queued.length === 0 && <p className="conversation-note conversation-empty">
          {state.history.available ? `No turns yet. Send ${member.display_name} a direct message below to start one.` : "No turns are recorded here yet."}</p>}
        <ol className="transcript" ref={list}>{rows.map((row) => <TranscriptRow key={row.id} row={row} state={state} conversation={conversation} member={member} onShowMessage={onShowMessage} />)}</ol>
      </div>
      {away && <Button variant="default" type="button" className="jump-latest primary" onClick={jump}>Jump to latest</Button>}
    </div>
    <div className="visually-hidden" role="status">{announcement}</div>
    {(working || processes > 0) && <div className="transcript-now">
      {working && <p className="working-now"><Icon name="spinner" /><span>{member.display_name} is working…{working.live?.tool ? ` ${working.live.tool.name}${toolSummary(working.live).preview ? `: ${toolSummary(working.live).preview}` : ""}` : ""}</span></p>}
      {processes > 0 && binding && <ProcessesNow binding={binding} count={processes} controller={controller} />}
    </div>}
    {queued.length > 0 && <QueuedStrip items={queued} state={state} conversation={conversation} onRemoved={afterRemoval} onSteer={canSteer ? steer : undefined} />}
    {canSend ? <Composer conversation={conversation} state={state} member={member} controller={controller} binding={binding} draft={draft} setDraft={(value) => { setDraft(value); setNotice(undefined); }} area={area} notice={notice} />
      : <p className="conversation-note">This session manager does not offer direct messages to workers.</p>}
  </>;
}

function ProcessesNow({binding, count, controller}: {binding: WorkerBindingSummary; count: number; controller: RoomController}) {
  const [open, setOpen] = useState(false);
  const id = useId();
  const age = binding.process_summary ? `checked ${duration(binding.process_summary.scan_age_seconds)} ago` : "";
  return <div className="processes-now">
    <Button variant="ghost" type="button" className="processes-toggle" aria-expanded={open} aria-controls={id} onClick={() => setOpen(!open)}>{count} {count === 1 ? "process" : "processes"} still running{age ? ` · ${age}` : ""}</Button>
    {open && <div id={id}><ProcessesSection bindingID={binding.binding_id} controller={controller} /></div>}
  </div>;
}

// ---- Rows ------------------------------------------------------------------------------------------------

function TranscriptRow({row, state, conversation, member, onShowMessage}: {row: Row; state: ConversationState; conversation: ConversationController; member: Member;
  onShowMessage: (messageID: string, channelID?: string) => void}) {
  switch (row.kind) {
    case "notice": return <li className="t-line" data-row-id={row.id} data-tone={row.tone}><span>{row.text}</span></li>;
    case "event": return <EventLine row={row} />;
    case "sender": return <SenderBubble row={row} />;
    case "assistant": return <AssistantBubble row={row} state={state} conversation={conversation} member={member} />;
    case "tools": return <ToolGroup row={row} state={state} conversation={conversation} />;
    case "note": return <li className="t-line" data-row-id={row.id} data-tone={row.tone}><span>{row.text}{row.at ? ` · ${formatTime(row.at)}` : ""}</span></li>;
    case "end": return <EndDivider row={row} onShowMessage={onShowMessage} onRetryActions={(key) => void conversation.retryRoomActions(key)} />;
  }
}

function EventLine({row}: {row: Extract<Row, {kind: "event"}>}) {
  const [open, setOpen] = useState(false);
  const id = useId();
  if (!row.raw) return <li className="t-line" data-row-id={row.id}><span>{row.label}</span></li>;
  return <li className="t-line" data-row-id={row.id}>
    <Button variant="ghost" type="button" className="t-disclosure" aria-expanded={open} aria-controls={id} onClick={() => setOpen(!open)}>{row.label}</Button>
    {open && <pre id={id} className="t-raw">{row.raw}</pre>}
  </li>;
}

function SenderBubble({row}: {row: Extract<Row, {kind: "sender"}>}) {
  return <li className="t-row" data-side="sender" data-row-id={row.id}>
    <div className="t-bubble" data-self={row.self || undefined}>
      <span className="visually-hidden">{row.author}{row.at ? `, ${formatTime(row.at)}` : ""}: </span>
      <div className="t-meta" aria-hidden="true"><strong>{row.author}</strong>{row.at && <Time value={row.at} />}</div>
      {row.unmatched && <p className="t-label">Message as delivered</p>}
      {row.steered && <p className="t-label">Steered into this turn</p>}
      <p className="t-text">{row.text.text || "The text of this message is not available."}</p>
      {row.text.truncated && <p className="t-label">Shortened · {row.text.bytes} bytes</p>}
    </div>
  </li>;
}

function Full({entry, item, part, excerpt, state, conversation, children}: {entry: Entry; item: ConversationItem; part: "text" | "arguments" | "result"; excerpt: Excerpt;
  state: ConversationState; conversation: ConversationController; children: (text: string) => React.ReactNode}) {
  const full = state.full[fullKey(entry, item, part)];
  const more = useCallback(() => void conversation.showFull(entry, item, part), [conversation, entry, item, part]);
  return <>
    {children(full?.state === "ready" ? full.text : excerpt.text)}
    {excerpt.truncated && full?.state !== "ready" && <p className="item-more">
      {full?.state === "loading" ? <span role="status">Loading the full text…</span>
        : full?.state === "too_large" ? <span>Too large to show here: {full.bytes} bytes, more than the {full.budget} byte limit.</span>
        : full?.state === "unavailable" ? <span role="alert">History unavailable: {full.summary}</span>
        : <>
          {full?.state === "failed" && <span role="alert">{full.message} </span>}
          <Button variant="ghost" size="sm" type="button" onClick={more}>Show full</Button> <span className="item-size">{excerpt.bytes} bytes</span></>}</p>}
  </>;
}

function AssistantBubble({row, state, conversation, member}: {row: Extract<Row, {kind: "assistant"}>; state: ConversationState; conversation: ConversationController; member: Member}) {
  return <li className="t-row" data-side="worker" data-row-id={row.id}>
    <span className="t-avatar"><Avatar memberID={member.id} size={28} /></span>
    <div className="t-bubble">
      <span className="visually-hidden">{member.display_name}{row.at ? `, ${formatTime(row.at)}` : ""}: </span>
      <Full entry={row.entry} item={row.item} part="text" excerpt={row.text} state={state} conversation={conversation}>{(text) => <Markdown text={text} />}</Full>
    </div>
  </li>;
}

/** Assistant text through the sanitized room Markdown renderer: raw HTML in it stays inert text. */
function Markdown({text}: {text: string}) {
  const html = useMemo(() => renderMarkdown(text), [text]);
  return <div className="markdown t-markdown"><RenderedHTML html={html} /></div>;
}

function ToolGroup({row, state, conversation}: {row: Extract<Row, {kind: "tools"}>; state: ConversationState; conversation: ConversationController}) {
  const [open, setOpen] = useState(false);
  const id = useId();
  if (row.items.length === 1) return <li className="t-tools" data-row-id={row.id}><ToolRow entry={row.entry} item={row.items[0]} state={state} conversation={conversation} /></li>;
  return <li className="t-tools" data-row-id={row.id}>
    <Button variant="ghost" type="button" className="t-disclosure t-group" aria-expanded={open} aria-controls={id} onClick={() => setOpen(!open)}>{row.items.length} tool calls</Button>
    {open && <ul id={id} className="t-tool-list">{row.items.map((item) => <li key={item.id}><ToolRow entry={row.entry} item={item} state={state} conversation={conversation} /></li>)}</ul>}
  </li>;
}

const toolGlyph = {ok: "✓", fail: "✕", run: "…", neutral: "•"} as const;

function ToolRow({entry, item, state, conversation}: {entry: Entry; item: ConversationItem; state: ConversationState; conversation: ConversationController}) {
  const [open, setOpen] = useState(false);
  const id = useId();
  const summary = toolSummary(item);
  return <div className="t-tool" data-icon={summary.icon}>
    <Button variant="ghost" type="button" className="t-disclosure t-tool-head" aria-expanded={open} aria-controls={id} onClick={() => setOpen(!open)}>
      <span className="t-glyph" aria-hidden="true">{toolGlyph[summary.icon]}</span>
      <strong>{item.tool?.name ?? "Tool"}</strong>
      {summary.preview && <code className="t-preview">{summary.preview}</code>}
      {summary.status && <span className="t-status">{summary.status}</span>}
    </Button>
    {open && <div id={id} className="t-tool-body">
      {item.tool?.arguments && <><span className="item-label">Arguments</span>
        <Full entry={entry} item={item} part="arguments" excerpt={item.tool.arguments} state={state} conversation={conversation}>{(text) => <pre>{text}</pre>}</Full></>}
      {item.tool?.result && <><span className="item-label">Result</span>
        <Full entry={entry} item={item} part="result" excerpt={item.tool.result} state={state} conversation={conversation}>{(text) => <pre>{text}</pre>}</Full></>}
      {!item.tool?.arguments && !item.tool?.result && <p className="turn-note">No arguments or result were recorded.</p>}
    </div>}
  </div>;
}

function EndDivider({row, onShowMessage, onRetryActions}: {row: Extract<Row, {kind: "end"}>; onShowMessage: (messageID: string, channelID?: string) => void; onRetryActions: (key: string) => void}) {
  return <li className="t-end" data-tone={row.tone} data-row-id={row.id}>
    <span className="t-end-summary"><span className="t-end-text">{row.text}</span>{row.actions && <RoomActionLinks actions={row.actions} onShowMessage={onShowMessage} />}</span>
    {row.actionsFailed && row.actionsKey && <span className="turn-note" role="alert"><span>Couldn't load what this turn did.</span> <Button variant="ghost" size="sm" type="button" onClick={() => onRetryActions(row.actionsKey!)}>Retry</Button></span>}
    {row.events.length > 0 && <ul className="turn-events">{row.events.map((event, index) => <li key={index}>{event}</li>)}</ul>}
    {row.notes.map((note) => <span key={note} className="turn-note">{note}</span>)}
  </li>;
}

function RoomActionLinks({actions, onShowMessage}: {actions: RoomActions; onShowMessage: (messageID: string, channelID?: string) => void}) {
  const count = actions.sent.length + actions.acknowledged.length;
  if (count === 0) return null;
  return <Popover label="Room action messages" trigger={<Button variant="ghost" size="sm" type="button">View</Button>}>
    <ul className="t-action-menu">
      {actions.sent.map((item, index) => <li key={`sent-${item.messageID}`}><Button variant="ghost" type="button" onClick={() => onShowMessage(item.messageID, item.channelID)}>Sent message {index + 1}</Button></li>)}
      {actions.acknowledged.map((item, index) => <li key={`ack-${item.messageID}`}><Button variant="ghost" type="button" onClick={() => onShowMessage(item.messageID)}>Acknowledged message {index + 1}</Button></li>)}
    </ul>
  </Popover>;
}

// ---- The Queued strip ------------------------------------------------------------------------------------

function QueuedStrip({items, state, conversation, onRemoved, onSteer}: {items: QueuedItem[]; state: ConversationState; conversation: ConversationController; onRemoved: (cancelled?: QueuedItem) => void;
  onSteer?: (item: QueuedItem) => void}) {
  const heading = useId();
  // The FIFO head is the first message the manager still holds to deliver (waiting or being delivered); uncertain and
  // harness-queued ones are past that queue. Steer is offered on the head only, and only while it is waiting.
  const head = items.find((item) => item.state === "waiting" || item.state === "delivering");
  return <section className="queued-strip" aria-labelledby={heading}>
    <h3 id={heading}>Queued</h3>
    {!onSteer && <p className="turn-note">Messages run after the current turn.</p>}
    <ul className="ui-list">{items.map((item) => {
      const action = state.actions[item.turnID];
      const named = firstWords(item.text.text) || item.line;
      const stateLabel = item.state === "delivering" ? "Delivering" : item.line;
      const detail = item.state === "uncertain" ? "Send again may deliver it twice; Discard drops it." : undefined;
      const actions = <div className="turn-actions">
          {onSteer && item === head && item.state === "waiting" && <Button variant="default" type="button" className="primary" disabled={action?.busy} aria-label={`Steer: ${named}`} onClick={() => onSteer(item)}>Steer</Button>}
          {item.state === "waiting" && <Button variant="outline" type="button" disabled={action?.busy} aria-label={`Cancel message: ${named}`} onClick={() => void conversation.cancel(item.turnID).then((done) => { if (done) onRemoved(item); })}>Cancel</Button>}
          {item.state === "uncertain" && <>
            <Button variant="default" type="button" className="primary" disabled={action?.busy} aria-label={`Send again: ${named}`} onClick={() => void conversation.resend(item.turnID).then((done) => { if (done) onRemoved(); })}>Send again</Button>
            <Button variant="ghost" type="button" disabled={action?.busy} aria-label={`Discard message: ${named}`} onClick={() => void conversation.discard(item.turnID).then((done) => { if (done) onRemoved(); })}>Discard</Button></>}
          {action?.busy && <span role="status">Working…</span>}
        </div>;
      return <ListRow key={item.turnID} className="queued-item" title={item.text.text || "The text of this message is not available."}
        meta={<Badge tone={item.state === "uncertain" ? "warning" : item.state === "delivering" ? "accent" : "neutral"}>{stateLabel}</Badge>}
        body={action?.error && <span role="alert" className="conversation-error"><span>{action.error}</span> <Button variant="ghost" size="sm" type="button" onClick={() => conversation.dismissActionError(item.turnID)}>Dismiss</Button></span>}
        footer={detail} trailing={actions} dataAttributes={{"data-state": item.state}} />;
    })}</ul>
  </section>;
}

// ---- The composer ----------------------------------------------------------------------------------------

function Composer({conversation, state, member, controller, binding, draft, setDraft, area, notice}: {conversation: ConversationController; state: ConversationState; member: Member;
  controller: RoomController; binding?: WorkerBindingSummary; draft: string; setDraft: (value: string) => void; area: React.RefObject<HTMLTextAreaElement | null>; notice?: string}) {
  const [limit, setLimit] = useState<number>();
  const hintID = useId();
  const coarse = useCoarsePointer();
  useEffect(() => { let live = true; controller.attachmentLimits().then((value) => { if (live) setLimit(value.max_message_bytes); }, () => undefined); return () => { live = false; }; }, [controller]);
  const bytes = useMemo(() => new TextEncoder().encode(draft).length, [draft]);
  const tooLong = limit !== undefined && bytes > limit;
  const { composer } = state;
  // While a message is being admitted the text stays selectable and focus stays: read-only, never `disabled` (AT-78 §4.2).
  const locked = composer.sending || Boolean(composer.uncertain);
  const canSend = draft.trim().length > 0 && !locked && !tooLong;
  const send = async () => {
    if (!canSend) return;
    if (await conversation.send(draft)) { setDraft(""); area.current?.focus(); }
  };
  return <form className="conversation-composer" onSubmit={(event) => { event.preventDefault(); void send(); }}>
    <label htmlFor={`${hintID}-text`}>Direct message to {member.display_name}</label>
    <Textarea id={`${hintID}-text`} ref={area} rows={3} value={draft} readOnly={locked} aria-disabled={locked || undefined} aria-describedby={hintID}
      onChange={(event) => { if (!locked) setDraft(event.target.value); }}
      onKeyDown={(event) => { if (enterSends(event.nativeEvent, coarse)) { event.preventDefault(); void send(); } }} />
    <p id={hintID} className="conversation-hint">Goes to {member.display_name} only. It is not a room message{limit !== undefined && bytes > limit * 0.9 ? `; ${bytes} of ${limit} bytes` : ""}.
      {coarse ? " Enter adds a line; use the button to send." : " Enter sends; Shift+Enter adds a line."}</p>
    {notice && <p role="status" className="turn-note">{notice}</p>}
    {tooLong && <p role="alert" className="conversation-error">Too long: {bytes} of {limit} bytes.</p>}
    {composer.error && <p role="alert" className="conversation-error">{composer.error}</p>}
    <div className="conversation-composer-actions">
      {composer.uncertain ? <>
        <Button variant="default" type="button" className="primary" onClick={() => void conversation.retrySend().then((sent) => { if (sent) { setDraft(""); area.current?.focus(); } })}>Retry the same message</Button>
        <Button variant="ghost" type="button" onClick={() => conversation.forgetSend()}>Check the conversation instead</Button></>
        : <Button variant="default" type="submit" className="primary" disabled={!canSend}>{composer.sending ? "Sending…" : sendLabel(binding?.turn_state)}</Button>}
    </div>
  </form>;
}
