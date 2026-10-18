import {useEffect, useRef, useState} from "react";
import {Avatar} from "./avatar";
import {IconButton} from "./icons";
import {questionCount, type QuestionStore} from "./question-batch";
import {QuestionForm, type QuestionController} from "./question-form";
import {PagingError, ScrollMore} from "./scroll-more";
import type {Member, Message, QuestionBatchPage, RoomSnapshot} from "./types";
import "./questions.css";
import {MentionMarkdown,MentionPreview} from "./mentions";
import type {RoomController} from "./state";

type Tab = "open" | "answered";
interface Results {items: Message[]; next: number; hasMore: boolean; total: number}

/** What the Questions view needs from the room controller. */
export interface QuestionsController extends QuestionController {
  questionBatches(input: {state: Tab; after?: number; limit?: number}): Promise<QuestionBatchPage>;
  refreshQuestionCount(): Promise<void>;
  currentQuestion(message: Message): Message;
  questionGone(messageID: string): boolean;
}

/** Keeps the open-question count current: on each room refresh and each batch change. */
export function useQuestionCount(controller: QuestionsController, snapshot: RoomSnapshot | undefined, revision: number | undefined): void {
  useEffect(() => { if (snapshot?.caller.member_id) void controller.refreshQuestionCount(); }, [controller, snapshot, revision]);
}

/**
 * Re-reads a queue from its start through the last item already shown, so
 * a refresh keeps the range the reader loaded, as For you does. Each page
 * continues from the previous one's cursor; nothing is skipped.
 */
export async function readQueueRange(read: (after: number) => Promise<QuestionBatchPage>, through: number | undefined): Promise<Results> {
  let page = await read(0);
  const items = [...page.items];
  while (through !== undefined && page.has_more && (items.at(-1)?.accepted_sequence ?? 0) < through) {
    const cursor = page.next_after_sequence;
    page = await read(cursor);
    if (page.items.length > 0 && page.items[0].accepted_sequence <= cursor) throw new Error("Teamup returned an invalid question cursor.");
    items.push(...page.items);
  }
  return {items, next: page.next_after_sequence, hasMore: page.has_more, total: page.total};
}

// A visibly marked excerpt: the first question's opening words in quotes.
function excerpt(message: Message): string {
  const prompt = message.question_batch?.questions[0]?.prompt ?? message.content.text;
  const points = Array.from(prompt.replace(/\s+/g, " ").trim());
  return `“${points.slice(0, 120).join("")}${points.length > 120 ? "…" : ""}”`;
}

/**
 * The personal Questions view (spec09 §16, contract QA§3): open batches
 * waiting for this person's answer, oldest first, and the ones answered.
 * Server-filtered and paged; selecting one opens its full form in place.
 */
export function QuestionsView({snapshot, revision, controller, store, memberByID, open, openMessage, onChannel}: {
  snapshot: RoomSnapshot; revision: number | undefined; controller: QuestionsController; store: QuestionStore; memberByID: Map<string, Member>;
  /** Opens a source message in its channel; false when it is gone. */
  open: (message: Message) => Promise<boolean | undefined>;
  openMessage: (messageID: string, channelID: string) => void;
  onChannel?:(id:string)=>void;
}) {
  const [tab, setTab] = useState<Tab>("open");
  const [results, setResults] = useState<Results>();
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  const [notice, setNotice] = useState<string>();
  const [selected, setSelected] = useState<Message>();
  const current = useRef<Results>(undefined);
  const latest = useRef(0);
  const back = useRef<string>(undefined);
  const detailHeading = useRef<HTMLHeadingElement>(null);
  const listRef = useRef<HTMLOListElement>(null);
  const viewerID = snapshot.caller.member_id ?? "";

  const run = async (more: boolean) => {
    const base = current.current;
    if (more && (!base?.hasMore || busy)) return;
    const request = ++latest.current;
    setBusy(true); setError(undefined);
    try {
      const read = (after: number) => {
        if (request !== latest.current) throw new Error("The question list refresh was superseded.");
        return controller.questionBatches({state: tab, after});
      };
      let next: Results;
      if (more) {
        const page = await read(base!.next);
        next = {items: [...base!.items, ...page.items], next: page.next_after_sequence, hasMore: page.has_more, total: page.total};
      } else next = await readQueueRange(read, base?.items.at(-1)?.accepted_sequence);
      if (request !== latest.current) return;
      current.current = next; setResults(next);
    } catch (cause) {
      if (request === latest.current) setError(cause instanceof Error ? cause.message : "Could not load your questions.");
    } finally { if (request === latest.current) setBusy(false); }
  };

  useEffect(() => {
    void run(false);
    // A newer refresh owns the list; an older page still in flight is dropped.
    return () => { latest.current++; };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [snapshot, revision, tab, controller]);
  useEffect(() => { if (selected) detailHeading.current?.focus(); }, [selected?.id]);
  useEffect(() => {
    if (selected || !back.current) return;
    const id = back.current; back.current = undefined;
    listRef.current?.querySelector<HTMLElement>(`[data-question-id="${CSS.escape(id)}"] .question-row-main`)?.focus();
  }, [selected, results]);

  const name = (id: string) => memberByID.get(id)?.display_name ?? id;
  const channelName = (id: string) => snapshot.channels.find((channel) => channel.id === id)?.name;
  const archived = (id: string) => {
    const channel = snapshot.channels.find((item) => item.id === id);
    return Boolean(channel && (channel.status === "archived" || channel.archived_at));
  };
  const show = async (message: Message) => {
    setNotice(undefined);
    try { if (await open(message) === false) setNotice("That message is no longer in the room."); }
    catch (cause) { setNotice(cause instanceof Error ? cause.message : "Could not open that message."); }
  };
  const switchTab = (next: Tab) => {
    if (next === tab) return;
    current.current = undefined; setResults(undefined); setSelected(undefined); setTab(next);
  };

  if (selected) {
    const message = controller.currentQuestion(selected);
    const asker = memberByID.get(message.sender_member_id);
    return <section className="questions-view messages-region" aria-labelledby="question-detail-heading">
      <div className="question-detail-bar">
        <button type="button" className="question-link" onClick={() => { back.current = selected.id; setSelected(undefined); }}>All questions</button>
      </div>
      <h3 id="question-detail-heading" ref={detailHeading} tabIndex={-1} className="question-detail-heading">
        {name(message.sender_member_id)}{asker?.membership === "dismissed" && <span className="question-inactive"> · no longer active</span>}</h3>
      <p className="question-detail-meta"><span># {channelName(message.channel_id) ?? "deleted channel"}</span>
        <time dateTime={message.created_at} title={new Date(message.created_at).toLocaleString()}>{new Date(message.created_at).toLocaleString()}</time>
        <button type="button" className="question-link" onClick={() => void show(message)}>Open the message</button></p>
      {notice && <p className="question-notice result-failure" role="alert"><span>{notice}</span><IconButton icon="close" label="Dismiss" onClick={() => setNotice(undefined)} /></p>}
      {controller.questionGone(message.id) ? <p className="question-notice result-failure" role="status">These questions were deleted with their channel.</p> : <>
        {message.mentions?.length?<div className="question-source"><MentionMarkdown message={message} members={memberByID} channels={snapshot.channels} selfID={viewerID} controller={controller as RoomController} onChannel={onChannel}/></div>:<p className="question-source">{message.content.text}</p>}
        <QuestionForm message={message} viewerID={viewerID} channelArchived={archived(message.channel_id)} names={name} controller={controller}
          store={store} variant="detail" openMessage={openMessage} />
      </>}
    </section>;
  }

  const items = results?.items.map((item) => controller.currentQuestion(item))
    // The open list follows terminal truth at once, before its next read.
    .filter((item) => tab !== "open" || item.question_batch?.state === "open");
  return <section className="questions-view messages-region" aria-label="Questions" aria-busy={busy}>
    <div className="segmented" role="group" aria-label="Show">
      <button type="button" aria-pressed={tab === "open"} onClick={() => switchTab("open")}>Needs your answer
        {tab === "open" && (results?.total ?? 0) > 0 && <span className="question-count-badge" aria-label={`, ${results!.total} waiting`}>{results!.total}</span>}</button>
      <button type="button" aria-pressed={tab === "answered"} onClick={() => switchTab("answered")}>Answered</button>
    </div>
    {notice && <p className="question-notice result-failure" role="alert"><span>{notice}</span><IconButton icon="close" label="Dismiss" onClick={() => setNotice(undefined)} /></p>}
    {items?.length === 0 && !error && <p className="empty" role="status">{tab === "open" ? "No questions waiting for you." : "No answered questions yet."}</p>}
    {items && items.length > 0 && <ol className="question-rows" ref={listRef}>
      {items.map((message) => {
        const asker = memberByID.get(message.sender_member_id);
        return <li key={message.id} data-question-id={message.id} className="question-row">
          <button type="button" className="question-row-main" onClick={() => setSelected(message)}>
            <Avatar memberID={message.sender_member_id} size={24} />
            <span className="question-row-body">
              <span className="question-row-head"><strong title={name(message.sender_member_id)}>{name(message.sender_member_id)}</strong>
                {asker?.membership === "dismissed" && <span>no longer active</span>}
                <span># {channelName(message.channel_id) ?? "deleted channel"}</span>
                <time dateTime={message.created_at} title={new Date(message.created_at).toLocaleString()}>{new Date(message.created_at).toLocaleDateString()}</time></span>
              <span className="question-row-summary"><span>{questionCount(message.question_batch?.questions.length ?? 0)}</span>
                <span className="question-row-excerpt">{excerpt(message)}</span></span>
            </span>
          </button>
          {message.mentions?.length&&<span className="question-row-mentions"><MentionPreview message={message} limit={120} members={memberByID} channels={snapshot.channels} selfID={viewerID} controller={controller as RoomController} onChannel={onChannel}/></span>}
          <IconButton icon="message" label={`Open the message in # ${channelName(message.channel_id) ?? "deleted channel"}`} onClick={() => void show(message)} />
        </li>;
      })}
    </ol>}
    {error ? <PagingError message="Couldn't load questions." details={error} retry={() => void run(Boolean(results))} />
      : results?.hasMore && <ScrollMore cursor={results.next} enabled={!busy} load={() => void run(true)} label={busy ? "Loading…" : "More questions"} />}
    {!results && !error && <p className="empty" role="status">Loading…</p>}
  </section>;
}
