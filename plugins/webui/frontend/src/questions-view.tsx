import {useOpenFailure} from "./open-failure";
import {useEffect, useId, useLayoutEffect, useRef, useState, type ReactNode} from "react";
import {createPortal} from "react-dom";
import {Avatar} from "./avatar";
import {questionCount, type QuestionStore} from "./question-batch";
import {QuestionForm, type QuestionController} from "./question-form";
import {PagingError, ScrollMore} from "./scroll-more";
import type {Member, Message, QuestionBatchPage, RoomSnapshot} from "./types";
import {MentionMarkdown} from "./mentions";
import type {RoomController} from "./state";
import {Alert, Badge, Button, Time, usePhone} from "./ui";
import {Icon} from "./icons";
import {failureShown} from "./failure";
import {joinFirstPage, scrollParent, slideShift, trimFarEnd} from "./first-page-merge";
import {t, useT} from "./i18n";
import {say, type Text} from "./words";

type Tab = "open" | "answered";
interface Results {items: Message[]; next: number; hasMore: boolean; total: number | null}

/** Rows kept in a list; the pages read again to fill the first rows are the same size as the first read. */
export const questionRowLimit = 300;
const questionPageSize = 50;
/** Answered is read newest first from the top of the sequence range. */
const newest = Number.MAX_SAFE_INTEGER;

/** The first page read again joins the loaded rows without losing any that moved past the page boundary. */
export function mergeFirstQuestionPage(old: Results | undefined, fresh: Results, headDropped = false): Results {
  if (!old) return fresh;
  const {rows, keptTail, overlapped} = joinFirstPage(old.items, fresh.items, item => item.id);
  // A list scrolled past its start has none of the first page: the reader keeps their place, with the new total.
  if (headDropped && !overlapped) return {...old, total: fresh.total};
  const merged: Results = keptTail ? {items: rows, next: old.next, hasMore: old.hasMore, total: fresh.total} : {...fresh, items: rows};
  // Past the limit the far end drops; a question list continues after any row by that row's sequence.
  const cut = trimFarEnd(rows, questionRowLimit, row => row.accepted_sequence);
  return cut ? {...merged, items: cut.rows, next: cut.cursor!, hasMore: true} : merged;
}

/** The message's first lines shown before Show more. */
const clampLines = 5;
/**
 * The asker's message in the detail card: its first five lines, the last fading out, with Show more under it when it is longer. The message
 * element itself has no scroll box and no tabindex; a clip around it hides the rest. The clamp is judged again when the card's width
 * changes. The parent keys it by message, so another question set starts clamped.
 */
export function ClampedMessage({children}: {children: ReactNode}) {
  const t = useT();
  const id = useId();
  const text = useRef<HTMLDivElement>(null);
  const button = useRef<HTMLButtonElement>(null);
  const [expanded, setExpanded] = useState(false);
  const [long, setLong] = useState(false);
  useLayoutEffect(() => {
    const element = text.current;
    if (!element) return;
    const judge = () => setLong(element.getBoundingClientRect().height > (Number.parseFloat(getComputedStyle(element).lineHeight) || 20) * clampLines + 1);
    judge();
    if (typeof ResizeObserver === "undefined") return;
    const observer = new ResizeObserver(judge);
    observer.observe(element);
    return () => observer.disconnect();
  }, [children]);
  const shown = expanded || !long;
  return <div className="question-detail-message">
    <div className="question-source-clip" data-clamped={!shown}>
      <div className="question-source" dir="auto" id={id} ref={text}>{children}</div>
    </div>
    {long && <Button variant="link" type="button" className="question-link question-show-more" ref={button} aria-expanded={expanded} aria-controls={id}
      onClick={() => { const next = !expanded; setExpanded(next); if (!next) requestAnimationFrame(() => button.current?.scrollIntoView({block: "nearest"})); }}>
      {expanded ? t("message.showLess") : t("message.showMore")}</Button>}
  </div>;
}

/** What the Questions view needs from the room controller. */
export interface QuestionsController extends QuestionController {
  questionBatches(input: {state: Tab; after?: number; before?: number; limit?: number}): Promise<QuestionBatchPage>;
  refreshQuestionCount(): Promise<void>;
  currentQuestion(message: Message): Message;
  questionGone(messageID: string): boolean;
  retainMessageWindow:RoomController["retainMessageWindow"];
  releaseMessageWindow:RoomController["releaseMessageWindow"];
}

/** Keeps the open-question count current: on each room refresh and each batch change. */
export function useQuestionCount(controller: QuestionsController, snapshot: RoomSnapshot | undefined, revision: number | undefined): void {
  useEffect(() => { if (snapshot?.caller.member_id) void controller.refreshQuestionCount(); }, [controller, snapshot?.caller.member_id, revision]);
}

// A visibly marked excerpt: the first question's opening words in quotes.
function excerpt(message: Message): string {
  const prompt = message.question_batch?.questions[0]?.prompt ?? message.content.text;
  const points = Array.from(prompt.replace(/\s+/g, " ").trim());
  return `“${points.slice(0, 120).join("")}${points.length > 120 ? "…" : ""}”`;
}

/**
 * The personal Questions view shows open batches
 * waiting for this person's answer, oldest first, and the ones answered.
 * Server-filtered and paged; selecting one opens its full form in place.
 */
/** The switch's selected half takes focus; false while the switch has not rendered. */
export function focusSelectedHalf(controls: {querySelector(selector: string): {focus(): void} | null}): boolean {
  const half = controls.querySelector('.segmented [aria-pressed="true"]');
  half?.focus();
  return half != null;
}
export function questionsSwitchName(phone: boolean): string { return phone ? t("questionsView.title") : t("questionsView.show"); }
export function QuestionsView({snapshot, revision, controller, store, memberByID, open, openMessage, onChannel, headingControls}: {
  snapshot: RoomSnapshot; revision: number | undefined; controller: QuestionsController; store: QuestionStore; memberByID: Map<string, Member>;
  /** Opens a source message in its channel; false when it is gone. */
  open: (message: Message) => Promise<boolean | undefined>;
  openMessage: (messageID: string, channelID: string) => unknown;
  onChannel?:(id:string)=>void;
  /** The conversation heading owns page controls; omitted only by isolated unit renders. */
  headingControls?: Element | null;
}) {
  const t = useT();
  const [tab, setTab] = useState<Tab>("open");
  const phone = usePhone();
  const [results, setResults] = useState<Results>();
  // On a phone the heading is visually hidden, so opening the view puts focus on the switch's selected half, once.
  const focusedOnOpen = useRef(false);
  useEffect(() => {
    if (!phone || !headingControls || focusedOnOpen.current) return;
    if (!focusSelectedHalf(headingControls)) return;
    focusedOnOpen.current = true;
  }, [phone, headingControls, results]);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<Text>();
  const [notice, setNotice] = useState<string>();
  // The one open row. Its message is kept so the row stays put when a read no longer lists it.
  const [openID, setOpenID] = useState<string>();
  const held = useRef<Message>(undefined);
  // The row open now, read by responses that arrive late: they act on their own row, and close another only if it is still the open one.
  const openRef = useRef<string>(undefined);
  // Counts tab visits: an answer that arrives after the person left its tab keeps its room bookkeeping but shows nothing.
  const visit = useRef(0);
  const mine = visit.current;
  const anchor = useRef<{id: string; top: number}>(undefined);
  const current = useRef<Results>(undefined);
  const latest = useRef(0);
  const closedAt = useRef<number>(undefined);
  const status = useRef<HTMLParagraphElement>(null);
  const listRef = useRef<HTMLOListElement>(null);
  const slid = useRef<{scroller: HTMLElement; shift: number}>(undefined);
  const headDropped = useRef(false);
  // Messages the room reported gone: they stay out of the list across later reads.
  const goneIDs = useRef(new Set<string>());
  useLayoutEffect(() => { const slide = slid.current; slid.current = undefined; if (slide) slide.scroller.scrollTop -= slide.shift; }, [results]);
  const viewerID = snapshot.caller.member_id ?? "";
  const windowOwner=useRef(Symbol("questions"));
  useEffect(()=>{controller.retainMessageWindow(windowOwner.current,[...(results?.items??[]),...(openID&&held.current?[held.current]:[])]);},[controller,results,openID]);
  useEffect(()=>()=>controller.releaseMessageWindow(windowOwner.current),[controller]);

  const pageOf = (page: QuestionBatchPage): Results => ({items: page.items, next: tab === "answered" ? page.next_before_sequence ?? 0 : page.next_after_sequence ?? 0, hasMore: page.has_more, total: page.total ?? 0});
  const readPage = (cursor: number | undefined) => controller.questionBatches(tab === "answered" ? {state: tab, before: cursor ?? newest, limit: questionPageSize} : {state: tab, after: cursor ?? 0, limit: questionPageSize});
  // "first": the first read of a tab; "more": the next page; "refresh": the first page again, merged into what is loaded.
  const run = async (mode: "first" | "more" | "refresh") => {
    const base = current.current;
    if (mode === "more" && (!base?.hasMore || busy)) return;
    const request = ++latest.current;
    setBusy(true); setError(undefined);
    try {
      const page = await readPage(mode === "more" ? base!.next : undefined);
      if (request !== latest.current) return;
      const read = pageOf(page);
      // Past the limit the rows already passed drop off the start; refreshing or changing tab reads them again.
      const all = mode === "more" ? [...base!.items, ...read.items] : [];
      if (mode === "first") headDropped.current = false;
      if (all.length > questionRowLimit) headDropped.current = true;
      if (all.length > questionRowLimit) slid.current = slideShift(listRef.current, all.length - questionRowLimit);
      const next: Results = mode === "more" ? {...read, items: all.slice(-questionRowLimit)}
        : mode === "refresh" ? mergeFirstQuestionPage(current.current, read, headDropped.current) : read;
      const kept: Results = goneIDs.current.size ? {...next, items: next.items.filter(item => !goneIDs.current.has(item.id))} : next;
      current.current = kept; setResults(kept);
    } catch (cause) {
      if (request === latest.current) setError(failureShown(cause));
    } finally { if (request === latest.current) setBusy(false); }
  };

  // A tab (or a new controller) starts its list; a question event for the person reads the first page again.
  const started = useRef<{tab: Tab; controller: QuestionsController}>(undefined);
  useEffect(() => {
    const fresh = started.current?.tab !== tab || started.current?.controller !== controller;
    started.current = {tab, controller};
    if (fresh) { visit.current++; held.current = undefined; openRef.current = undefined; setOpenID(undefined); }
    void run(fresh ? "first" : "refresh");
    // A newer read owns the list; an older page still in flight is dropped.
    return () => { latest.current++; };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [revision, tab, controller]);

  // Opening a row closes the one before it: the activated header keeps its place, and the panel is brought into view.
  useLayoutEffect(() => {
    const at = anchor.current; anchor.current = undefined;
    if (!at || openID !== at.id) return;
    const row = listRef.current?.querySelector(`[data-question-id="${CSS.escape(at.id)}"]`);
    const header = row?.querySelector<HTMLElement>(".question-row-header");
    const scroller = scrollParent(listRef.current);
    if (!header || !scroller) return;
    const moved = header.getBoundingClientRect().top - at.top;
    if (Math.abs(moved) >= 0.5) scroller.scrollTop += moved;
    const panel = row?.querySelector<HTMLElement>(".question-row-panel");
    if (!panel) return;
    const view = scroller.getBoundingClientRect();
    const below = panel.getBoundingClientRect().bottom - view.bottom;
    if (below > 0) scroller.scrollTop += Math.min(below, Math.max(0, header.getBoundingClientRect().top - view.top));
  }, [openID]);

  // After the person's own submit or dismissal the row has left: focus goes to the next header, the previous one, or the status line.
  useEffect(() => {
    if (openID || closedAt.current === undefined) return;
    const sequence = closedAt.current;
    const rows = (results?.items ?? []).map((item) => controller.currentQuestion(item)).filter((item) => item.question_batch?.state === "open");
    const next = rows.find((item) => item.accepted_sequence > sequence) ?? rows.at(-1);
    const target = next
      ? listRef.current?.querySelector<HTMLElement>(`[data-question-id="${CSS.escape(next.id)}"] .question-row-header`)
      : status.current;
    if (target) {
      closedAt.current = undefined;
      target.focus();
    }
  }, [openID, results, controller, revision]);

  const name = (id: string) => memberByID.get(id)?.display_name ?? id;
  const channelName = (id: string) => snapshot.channels.find((channel) => channel.id === id)?.name;
  const archived = (id: string) => {
    const channel = snapshot.channels.find((item) => item.id === id);
    return Boolean(channel && (channel.status === "archived" || channel.archived_at));
  };
  const close = () => { held.current = undefined; openRef.current = undefined; setOpenID(undefined); };
  // A message that is gone leaves the list with a notice.
  const gone = (message: Message) => {
    goneIDs.current.add(message.id);
    if (current.current) { current.current = {...current.current, items: current.current.items.filter(item => item.id !== message.id)}; setResults(current.current); }
    // The row leaves in whatever visit it is open again; only the notice belongs to the visit that asked.
    if (openRef.current === message.id) close();
    if (mine === visit.current) setNotice(t("questionsView.gone"));
  };
  // The person closed the set from its open row: it leaves, with a confirmation.
  const finished = (message: Message, text: string) => {
    if (mine !== visit.current) return;
    setNotice(text);
    if (openRef.current !== message.id) return;
    closedAt.current = message.accepted_sequence;
    close();
  };
  const toggle = (message: Message, header: HTMLElement) => {
    setNotice(undefined);
    if (openID === message.id) { close(); return; }
    anchor.current = {id: message.id, top: header.getBoundingClientRect().top};
    held.current = message; openRef.current = message.id; setOpenID(message.id);
  };
  const switchTab = (next: Tab) => {
    if (next === tab) return;
    setNotice(undefined);
    closedAt.current = undefined; visit.current++;
    current.current = undefined; setResults(undefined); close(); setTab(next);
  };

  const listed = results?.items.map((item) => controller.currentQuestion(item))
    // The open list follows terminal truth at once, before its next read; the open row stays until it closes.
    .filter((item) => tab !== "open" || item.question_batch?.state === "open" || item.id === openID);
  // A row no read lists any more keeps its place by sequence until it closes.
  const keptRow = openID && held.current?.id === openID && listed && !listed.some((item) => item.id === openID) ? controller.currentQuestion(held.current) : undefined;
  const items = keptRow && listed ? (() => {
    const at = listed.findIndex((item) => tab === "answered" ? item.accepted_sequence < keptRow.accepted_sequence : item.accepted_sequence > keptRow.accepted_sequence);
    return at < 0 ? [...listed, keptRow] : [...listed.slice(0, at), keptRow, ...listed.slice(at)];
  })() : listed;
  // The open row counts toward the cap: the row at the far end makes room for it.
  if (items && items.length > questionRowLimit) {
    let far = items.length - 1;
    while (far > 0 && items[far].id === openID) far--;
    items.splice(far, 1);
  }
  const controls = <div className="segmented" role="group" aria-label={questionsSwitchName(phone)}>
      <Button variant={tab === "open" ? "default" : "outline"} size="sm" type="button" aria-pressed={tab === "open"} onClick={() => switchTab("open")}>{t("questionsView.needsAnswer")}
        {tab === "open" && (results?.total ?? 0) > 0 && <Badge className="question-count-badge" count tone="accent" aria-label={t("questionsView.waiting", {count: results!.total})}>{results!.total}</Badge>}</Button>
      <Button variant={tab === "answered" ? "default" : "outline"} size="sm" type="button" aria-pressed={tab === "answered"} onClick={() => switchTab("answered")}>{t("questionsView.answered")}</Button>
    </div>;
  return <section className="questions-view messages-region" aria-label={t("questionsView.title")} aria-busy={busy}>
    {headingControls === undefined ? controls : headingControls ? createPortal(controls, headingControls) : null}
    {notice && <p className="question-status" role="status" ref={status} tabIndex={-1}>{notice}</p>}
    {items?.length === 0 && !error && <p className="empty" role="status">{tab === "open" ? t("questionsView.noneOpen") : t("questionsView.noneAnswered")}</p>}
    {items && items.length > 0 && <ol className="question-rows" ref={listRef}>
      {items.map((message) => {
        const asker = memberByID.get(message.sender_member_id);
        const isOpen = message.id === openID;
        return <QuestionRow key={message.id} message={message} asker={name(message.sender_member_id)} inactive={asker?.membership === "dismissed"}
          channel={`# ${channelName(message.channel_id) ?? t("questionsView.deletedChannel")}`} preview={excerpt(message)} open={isOpen} onToggle={toggle}>
          <QuestionPanel message={message} viewerID={viewerID} archived={archived(message.channel_id)} names={name} controller={controller} store={store}
            members={memberByID} channels={snapshot.channels} open={open} openMessage={openMessage} onChannel={onChannel} onGone={gone}
            onAnswered={() => finished(message, t("questionsView.answersSent", {asker: name(message.sender_member_id)}))}
            onDismissed={() => finished(message, t("questionsView.dismissed", {asker: name(message.sender_member_id)}))} />
        </QuestionRow>;
      })}
    </ol>}
    {error ? <Alert tone="error" title={t("questionsView.loadFailed")} detail={say(error)} action={{label:t("questionsView.retry"),onClick:()=>void run(results ? "refresh" : "first")}} />
      : results?.hasMore && <ScrollMore cursor={results.next} enabled={!busy} load={() => void run("more")} label={busy ? t("questionsView.loading") : t("questionsView.more")} />}
    {!results && !error && <p className="empty" role="status">{t("questionsView.loading")}</p>}
  </section>;
}

/** One set: a two-line header that opens and closes its panel in place. The panel is built only while open. */
function QuestionRow({message, asker, inactive, channel, preview, open, onToggle, children}: {
  message: Message; asker: string; inactive: boolean; channel: string; preview: ReactNode; open: boolean;
  onToggle: (message: Message, header: HTMLElement) => void; children: ReactNode;
}) {
  const t = useT();
  const id = useId();
  return <li className="question-row" data-question-id={message.id} data-open={open || undefined}>
    <Button variant="ghost" type="button" className="question-row-header h-auto rounded-none border-0 font-normal hover:bg-(--row-hover) aria-expanded:bg-(--row-hover)" id={`${id}-header`} aria-expanded={open} aria-controls={`${id}-panel`}
      onClick={(event) => onToggle(message, event.currentTarget)}>
      <Avatar memberID={message.sender_member_id} size={24} />
      <span className="question-row-line">
        <bdi className="question-row-name" dir="auto">{asker}</bdi>
        <span className="question-row-meta">
          <span className="question-row-channel" dir="auto">{channel}</span>
          {inactive && <span className="question-row-fact"> · {t("questionsView.inactive")}</span>}
          <span className="question-row-fact"> · {questionCount(message.question_batch?.questions.length ?? 0)}</span>
        </span>
      </span>
      <span className="question-row-time"><Time value={message.created_at} /></span>
      <span className="question-row-chevron" aria-hidden="true"><Icon name={open ? "caret-down" : "chevronRight"} /></span>
      {!open && <span className="question-row-excerpt" dir="auto">{preview}</span>}
    </Button>
    {open && <div className="question-row-panel" role="region" id={`${id}-panel`} aria-labelledby={`${id}-header`}>{children}</div>}
  </li>;
}

/** An open row's contents: the way to the message, the asker's message, and the answer form. */
function QuestionPanel({message, viewerID, archived, names, controller, store, members, channels, open, openMessage, onChannel, onGone, onAnswered, onDismissed}: {
  message: Message; viewerID: string; archived: boolean; names: (id: string) => string; controller: QuestionsController; store: QuestionStore;
  members: Map<string, Member>; channels: RoomSnapshot["channels"];
  open: (message: Message) => Promise<boolean | undefined>; openMessage: (messageID: string, channelID: string) => unknown; onChannel?: (id: string) => void;
  onGone: (message: Message) => void; onAnswered: () => void; onDismissed: () => void;
}) {
  const t = useT();
  const opening = useOpenFailure(message.id);
  return <>
    <div className="question-detail-open">
      <Button variant="link" type="button" className="question-link" onClick={() => opening.run(async () => { if (await open(message) === false) onGone(message); })}>{t("questionsView.openMessage")}</Button>
      {opening.failed && <span className="question-open-failure">{opening.retry}</span>}
    </div>
    {controller.questionGone(message.id) ? <p className="question-notice result-failure" role="status">{t("questionsView.deleted")}</p> : <>
      <ClampedMessage key={message.id}>{message.mentions?.length ? <MentionMarkdown message={message} members={members} channels={channels} selfID={viewerID} controller={controller as RoomController} onChannel={onChannel}/> : message.content.text}</ClampedMessage>
      <div className="question-detail-questions">
        <QuestionForm message={message} viewerID={viewerID} channelArchived={archived} names={names} controller={controller}
          store={store} variant="detail" openMessage={openMessage} onAnswered={onAnswered} onDismissed={onDismissed} />
      </div>
    </>}
  </>;
}
