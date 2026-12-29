import {newRequestKey} from "./request-key";
import {HTTPError, TransportResponseLostError} from "./transport";
import type {Message, Question, QuestionAnswer, QuestionBatch, QuestionBatchResult} from "./types";
import {failureShown} from "./failure";
import type {Text} from "./words";
import {t} from "./i18n";

/** One question's unsent answer: chosen choice IDs and the custom text. */
export interface DraftAnswer { choice_ids: string[]; text: string }
/** Unsent answers by question ID. */
export type QuestionDraft = Record<string, DraftAnswer>;
/** The exact submit body. */
export interface AnswersPayload { answers: QuestionAnswer[] }
export type QuestionCloseAction = "withdraw" | "dismiss";
/** One Submit, frozen before its request is sent and retried only as itself. */
export interface PendingSubmission { key: string; payload: AnswersPayload; created_at: string }

/**
 * Of two copies of a batch, the one with the higher sequence is current; an
 * equal sequence takes the incoming (server) copy. A copy without a batch
 * never erases a known one: a batch belongs to its message for life.
 *
 * Decision: every copy, from history, explicit reads, the queue or a
 * mutation result, passes through this. Serves: a terminal
 * batch never shows as open again (the server's terminal answer is the
 * truth). Evidence: a refresh in flight while Submit returns re-reads the
 * older open copy. Alternative: trusting the latest response, which
 * regresses after that race. Cost: one remembered batch per message.
 */
export function newerBatch(current: QuestionBatch | null | undefined, incoming: QuestionBatch | null | undefined): QuestionBatch | null | undefined {
  if (!incoming) return current ?? incoming;
  if (!current) return incoming;
  return incoming.sequence >= current.sequence ? incoming : current;
}

export const answerOf = (draft: QuestionDraft, questionID: string): DraftAnswer => draft[questionID] ?? {choice_ids: [], text: ""};

/** A choice toggled: single choice replaces the selection, multi-select adds or removes. */
export function choose(draft: QuestionDraft, question: Question, choiceID: string, selected: boolean): QuestionDraft {
  const current = answerOf(draft, question.id);
  const choice_ids = !question.multi_select ? (selected ? [choiceID] : current.choice_ids.filter((id) => id !== choiceID))
    : selected ? [...current.choice_ids.filter((id) => id !== choiceID), choiceID] : current.choice_ids.filter((id) => id !== choiceID);
  return {...draft, [question.id]: {...current, choice_ids}};
}

export function clearSelection(draft: QuestionDraft, question: Question): QuestionDraft {
  return {...draft, [question.id]: {...answerOf(draft, question.id), choice_ids: []}};
}

export function setText(draft: QuestionDraft, question: Question, text: string): QuestionDraft {
  return {...draft, [question.id]: {...answerOf(draft, question.id), text}};
}

// The server's whitespace (Go unicode.IsSpace), so a blank answer is judged
// the same on both sides.
const blank = /^[\t\n\v\f\r \u0085\u00a0\u1680\u2000-\u200a\u2028\u2029\u202f\u205f\u3000]*$/;
export const isBlank = (text: string) => blank.test(text);

/** The draft's chosen IDs that exist, in the question's choice order. */
function chosen(question: Question, answer: DraftAnswer): string[] {
  const ids = question.choices.filter((choice) => answer.choice_ids.includes(choice.id)).map((choice) => choice.id);
  return question.multi_select ? ids : ids.slice(0, 1);
}

/** The index of the first question with neither a choice nor non-blank text, or undefined when complete. */
export function firstMissing(batch: QuestionBatch, draft: QuestionDraft): number | undefined {
  const index = batch.questions.findIndex((question) => {
    const answer = answerOf(draft, question.id);
    return chosen(question, answer).length === 0 && isBlank(answer.text);
  });
  return index < 0 ? undefined : index;
}

/** The submit body: every question in order, text exactly as typed, blank text sent as none. */
export function answerPayload(batch: QuestionBatch, draft: QuestionDraft): AnswersPayload {
  return {answers: batch.questions.map((question) => {
    const answer = answerOf(draft, question.id);
    return {question_id: question.id, choice_ids: chosen(question, answer), text: isBlank(answer.text) ? "" : answer.text};
  })};
}

/** How a question action failed. */
export type QuestionFailure =
  /** The request may have committed: only its exact retry is offered. */
  | {kind: "uncertain"}
  /** Another action closed the batch first. */
  | {kind: "closed"; state?: string; sequence?: number}
  /** The message no longer exists (its channel was deleted). */
  | {kind: "gone"}
  /** A definite refusal: nothing was saved. */
  | {kind: "refused"; message: Text};

export function classifyQuestionFailure(error: unknown): QuestionFailure {
  if (error instanceof TransportResponseLostError) return {kind: "uncertain"};
  if (error instanceof HTTPError) {
    const body = (error.document as {error?: {code?: unknown; details?: {state?: unknown; sequence?: unknown}}} | undefined)?.error;
    if (error.status === 404) return {kind: "gone"};
    if (error.status === 409 && body?.code === "question_batch_closed") return {kind: "closed",
      state: typeof body.details?.state === "string" ? body.details.state : undefined,
      sequence: typeof body.details?.sequence === "number" ? body.details.sequence : undefined};
    return {kind: "refused", message: failureShown(error)};
  }
  // Anything else failed before a request left the browser.
  return {kind: "refused", message: failureShown(error)};
}

/** The browser storage this store can use: localStorage, or a test double. */
export interface StorageLike {
  readonly length: number;
  key(index: number): string | null;
  getItem(key: string): string | null;
  setItem(key: string, value: string): void;
  removeItem(key: string): void;
}

function validDraft(value: unknown): value is QuestionDraft {
  return typeof value === "object" && value !== null && !Array.isArray(value) && Object.values(value).every((answer) =>
    typeof answer === "object" && answer !== null && Array.isArray((answer as DraftAnswer).choice_ids) &&
    (answer as DraftAnswer).choice_ids.every((id) => typeof id === "string") && typeof (answer as DraftAnswer).text === "string");
}

function validPending(value: unknown, key: string): value is PendingSubmission {
  const record = value as PendingSubmission;
  return typeof value === "object" && value !== null && record.key === key && typeof record.created_at === "string" &&
    typeof record.payload === "object" && record.payload !== null && Array.isArray(record.payload.answers);
}

/**
 * Unsent answers and frozen submissions in this browser, per project,
 * answerer and source message.
 *
 * Decision: two kinds of record. One mutable draft per message
 * (`qa-draft:…`), written by any tab, last write wins; and one immutable
 * record per Submit (`qa-pending:…:<key>`), written once before its request
 * is sent and deleted only by a definite outcome or terminal cleanup.
 * Serves: an ordinary draft write can never erase a frozen request, and
 * exact retry survives reloads in any tab. Evidence: with one
 * shared record, a second tab that loaded the draft earlier overwrote a
 * frozen submission. Alternatives: one shared record (loses the pending
 * operation); syncing tabs through the storage event (collaborative editing
 * nobody asked for). Cost: two tabs can show different unsent text until
 * one reloads; each leftover pending record stays until its message is read
 * again and found closed or gone.
 *
 * When storage fails, records live in this page only and `persistent` says
 * so; a storage failure is never a failed submission.
 */
export class QuestionStore {
  private readonly memory = new Map<string, string>();
  private readonly removed = new Set<string>();
  private readonly listeners = new Set<() => void>();
  private writesFailed = false;
  // Creation times strictly increase within this page, so "oldest first" is
  // creation order even for two submissions in one millisecond.
  private lastCreatedMs = 0;

  constructor(private readonly storage: () => StorageLike | undefined, readonly projectID: string, readonly memberID: string) {}

  /** Whether records survive a reload in this browser. */
  get persistent(): boolean { return !this.writesFailed && this.available() !== undefined; }

  subscribe(listener: () => void): () => void {
    this.listeners.add(listener);
    return () => this.listeners.delete(listener);
  }

  draft(messageID: string): QuestionDraft {
    const raw = this.read(this.draftKey(messageID));
    if (raw === null) return {};
    try { const value: unknown = JSON.parse(raw); return validDraft(value) ? value : {}; } catch { return {}; }
  }

  setDraft(messageID: string, draft: QuestionDraft): void {
    this.write(this.draftKey(messageID), JSON.stringify(draft));
    this.notify();
  }

  /** Frozen submissions for the message, oldest first. */
  pending(messageID: string): PendingSubmission[] {
    const prefix = this.pendingPrefix(messageID);
    const keys = new Set([...this.memory.keys()].filter((key) => key.startsWith(prefix)));
    const storage = this.available();
    if (storage) {
      try { for (let index = 0; index < storage.length; index++) { const key = storage.key(index); if (key?.startsWith(prefix)) keys.add(key); } }
      catch { /* this page's records remain */ }
    }
    const records: PendingSubmission[] = [];
    for (const key of keys) {
      if (this.removed.has(key)) continue;
      const raw = this.read(key);
      if (raw === null) continue;
      try { const value: unknown = JSON.parse(raw); if (validPending(value, key.slice(prefix.length))) records.push(value); } catch { /* not a record */ }
    }
    return records.sort((left, right) => left.created_at.localeCompare(right.created_at) || left.key.localeCompare(right.key));
  }

  /** Freezes one Submit under a fresh key. Call before sending its request. */
  addPending(messageID: string, payload: AnswersPayload): PendingSubmission {
    this.lastCreatedMs = Math.max(Date.now(), this.lastCreatedMs + 1);
    const record: PendingSubmission = {key: newRequestKey(), payload: structuredClone(payload), created_at: new Date(this.lastCreatedMs).toISOString()};
    this.write(this.pendingPrefix(messageID) + record.key, JSON.stringify(record));
    this.notify();
    return record;
  }

  removePending(messageID: string, key: string): void {
    this.remove(this.pendingPrefix(messageID) + key);
    this.notify();
  }

  /**
   * An uncertain close action: its key, kept until a definite result or a
   * terminal copy. A reload offers only an exact retry under this key; the
   * body is always `{}`, so the key alone identifies the operation.
   */
  pendingClose(messageID: string, action: QuestionCloseAction): {key: string; created_at: string} | undefined {
    const raw = this.read(this.closeKey(messageID, action));
    if (raw === null) return undefined;
    try {
      const value = JSON.parse(raw) as {key?: unknown; created_at?: unknown};
      return typeof value.key === "string" && typeof value.created_at === "string" ? {key: value.key, created_at: value.created_at} : undefined;
    } catch { return undefined; }
  }

  /** Freezes one close action under a fresh key. Call before sending its request. */
  addPendingClose(messageID: string, action: QuestionCloseAction): {key: string; created_at: string} {
    const record = {key: newRequestKey(), created_at: new Date().toISOString()};
    this.write(this.closeKey(messageID, action), JSON.stringify(record));
    this.notify();
    return record;
  }

  /** A definite close result (done, refused, closed or gone). */
  clearClose(messageID: string, action: QuestionCloseAction): void {
    this.remove(this.closeKey(messageID, action));
    this.notify();
  }

  /** Terminal cleanup: the draft, every frozen submission and any uncertain close action for the message. */
  clear(messageID: string): void {
    for (const record of this.pending(messageID)) this.remove(this.pendingPrefix(messageID) + record.key);
    this.remove(this.draftKey(messageID));
    this.remove(this.closeKey(messageID, "withdraw"));
    this.remove(this.closeKey(messageID, "dismiss"));
    this.notify();
  }

  /** Whether the message has anything stored: a draft, a frozen submission or an uncertain close action. */
  holds(messageID: string): boolean {
    return this.read(this.draftKey(messageID)) !== null || this.pending(messageID).length > 0 || this.pendingClose(messageID, "withdraw") !== undefined || this.pendingClose(messageID, "dismiss") !== undefined;
  }

  private draftKey(messageID: string): string { return `qa-draft:${this.projectID}:${this.memberID}:${messageID}`; }
  private closeKey(messageID: string, action: QuestionCloseAction): string { return `qa-${action}:${this.projectID}:${this.memberID}:${messageID}`; }
  private pendingPrefix(messageID: string): string { return `qa-pending:${this.projectID}:${this.memberID}:${messageID}:`; }

  private available(): StorageLike | undefined {
    try { return this.storage(); } catch { return undefined; }
  }

  // While storage takes writes it is the truth, shared with other tabs.
  // After a failed write this page's own copy comes first.
  private read(key: string): string | null {
    if (this.removed.has(key)) return null;
    const mine = this.memory.get(key);
    if (this.writesFailed && mine !== undefined) return mine;
    const storage = this.available();
    if (storage) { try { const stored = storage.getItem(key); if (stored !== null) return stored; } catch { /* fall back to this page */ } }
    return mine ?? null;
  }

  private write(key: string, value: string): void {
    this.removed.delete(key);
    this.memory.set(key, value);
    const storage = this.available();
    if (!storage) { this.writesFailed = true; return; }
    try { storage.setItem(key, value); } catch { this.writesFailed = true; }
  }

  private remove(key: string): void {
    this.memory.delete(key);
    this.removed.add(key);
    try { this.available()?.removeItem(key); } catch { /* hidden by the removed set */ }
  }

  private notify(): void { for (const listener of this.listeners) listener(); }
}

/** What the store's callers need from the room controller. */
export interface QuestionActions {
  submitQuestionBatch(messageID: string, key: string, payload: AnswersPayload): Promise<QuestionBatchResult>;
  recordQuestionResult(messageID: string, result: QuestionBatchResult, answers?: QuestionAnswer[]): void;
  refreshQuestionMessage(messageID: string): Promise<Message | undefined>;
}

export type SubmitOutcome = {kind: "answered"; result: QuestionBatchResult} | QuestionFailure;

/** Sends one frozen submission exactly as recorded, and settles its records by the outcome. */
async function send(store: QuestionStore, actions: QuestionActions, messageID: string, record: PendingSubmission): Promise<SubmitOutcome> {
  try {
    const result = await actions.submitQuestionBatch(messageID, record.key, record.payload);
    actions.recordQuestionResult(messageID, result, record.payload.answers);
    store.clear(messageID);
    return {kind: "answered", result};
  } catch (error) {
    const failure = classifyQuestionFailure(error);
    if (failure.kind === "uncertain") return failure;
    if (failure.kind === "refused") { store.removePending(messageID, record.key); return failure; }
    // Closed or gone: the batch is terminal, so its records go.
    store.clear(messageID);
    void actions.refreshQuestionMessage(messageID).catch(() => undefined);
    return failure;
  }
}

/** One explicit Submit: frozen under its own fresh key before the request leaves. */
export async function submitAnswers(store: QuestionStore, actions: QuestionActions, messageID: string, payload: AnswersPayload): Promise<SubmitOutcome> {
  return await send(store, actions, messageID, store.addPending(messageID, payload));
}

/**
 * Retry exact: each frozen submission oldest first, with its own key and
 * body, stopping at the first definite outcome. No key is ever replaced.
 */
export async function retryPending(store: QuestionStore, actions: QuestionActions, messageID: string): Promise<SubmitOutcome | undefined> {
  let outcome: SubmitOutcome | undefined;
  for (const record of store.pending(messageID)) {
    outcome = await send(store, actions, messageID, record);
    if (outcome.kind !== "uncertain") return outcome;
  }
  return outcome;
}

/** Terminal cleanup when the effective copy is closed: true when anything was removed. */
export function cleanupClosed(store: QuestionStore, messageID: string, batch: QuestionBatch | null | undefined): boolean {
  if (!batch || batch.state === "open" || !store.holds(messageID)) return false;
  store.clear(messageID);
  return true;
}

/** "N questions" for counts and summaries. */
export const questionCount = (count: number) => t("question.count", {count});
