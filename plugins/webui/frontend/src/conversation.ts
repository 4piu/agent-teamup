import type {ManagerOperationID, RuntimeController} from "./runtime";
import {managerOperation, managerService} from "./runtime";
import {TransportResponseLostError, type RoomTransport} from "./transport";
import type {ServiceCommand, WorkerBindingSummary} from "./types";
import {failureText, OwnWording} from "./failure";

// A managed worker's conversation (contract AT-71 §8): the merged view of the harness's own history and Teamup's
// turn log, the direct-message composer, and the "last turn" fact on the member row. Everything here is DOM-free:
// the panel (conversation-ui.tsx) renders it, and tests drive it with a fake port and clock.

export interface Excerpt { text: string; truncated: boolean; bytes: number }
export type ItemKind = "prompt" | "assistant" | "tool" | "error" | "cancelled" | "empty_reply";
export interface ConversationItem {
  id: string;
  kind: ItemKind;
  at?: string;
  text?: Excerpt;
  tool?: {name: string; status: string; arguments?: Excerpt; result?: Excerpt; exit_code?: number};
  live?: boolean;
  derived?: boolean;
  /** A direct-message prompt without the transport header (AT-83 §2.2); `header_unmatched` marks the raw prompt instead. */
  display_text?: Excerpt;
  header_unmatched?: boolean;
}
export interface NativeTurn {
  key: string;
  native_turn_id?: string;
  inputs: Array<{keys: string[]; at?: string; self?: boolean}>;
  items: ConversationItem[];
  started_at?: string;
  ended_at?: string;
  running: boolean;
  native_terminal?: string;
  /** How many of the turn's earliest steps the manager left out so the page fits; the kept steps are the newest. */
  omitted_items?: number;
  notes?: string[];
}
export interface ControlEvent { kind: string; at: string; result: string }
export type TurnState = "pending" | "submitted" | "ended" | "rejected" | "cancelled_before_submit";
export interface LogTurn {
  turn_id: string;
  trigger: string;
  author_member_id?: string;
  state: TurnState;
  disposition?: string;
  native_terminal?: string;
  error?: string;
  reject_reason?: string;
  /** The kept direct-message payload's state; "uncertain" offers Send again and Discard. */
  delivery?: string;
  control_events: ControlEvent[];
  text_bytes: number;
  created_at: string;
  submitted_at?: string;
  started_at?: string;
  ended_at?: string;
  /** The kept text of a message still waiting or not yet correlated (AT-83 §2); absent once the harness has it. */
  display_text?: Excerpt;
  /** The native turn this message was steered into. */
  steered_into?: string;
}
export interface Entry {
  source: "joined" | "native_only" | "log_only";
  trigger: string;
  turns: LogTurn[];
  native: NativeTurn | null;
  disposition?: string;
  notes?: string[];
  at: string;
}
export interface HistoryState { available: boolean; unavailable?: {code: string; summary: string} }
export interface ConversationPage { entries: Entry[]; history: HistoryState; next_cursor: string | null }

/** A refusal or failure the manager reported, in its own words. */
export class ManagerFailure extends OwnWording {
  constructor(readonly code: string, summary: string) { super(summary); }
}

/** What the controllers need of the manager: one operation at a time, its terminal command back. */
export interface ManagerPort {
  call(operation: ManagerOperationID, fields: Record<string, string | number | boolean | undefined>): Promise<ServiceCommand>;
  /** Retries the exact request whose reply was lost (same idempotency key). */
  retryUncertain(): Promise<ServiceCommand>;
  /** Drops a lost-reply read; a read is repeated from scratch, never retried. */
  discardUncertain(): void;
}

const busyMessages = ["Another command admission", "Worker provenance refresh", "A worker action is already waiting"];

/**
 * The real port: the Web UI's one manager lane (RuntimeController). It waits for the lane to be free, admits the
 * operation, and waits for the command's terminal state, which the runtime's own polling delivers.
 */
export class RuntimePort implements ManagerPort {
  constructor(private readonly runtime: RuntimeController) {}
  private settled(): Promise<void> {
    return new Promise((resolve, reject) => {
      let unsubscribe: () => void = () => {};
      unsubscribe = this.runtime.subscribe((state) => {
        if (!state.open) { queueMicrotask(() => unsubscribe()); reject(new OwnWording("The worker view closed.")); return; }
        if (state.uncertainCommand) { queueMicrotask(() => unsubscribe()); reject(new LostReply()); return; }
        if (!state.admissionBusy && !state.listRefreshing && !state.waitingForList) { queueMicrotask(() => unsubscribe()); resolve(); }
      });
    });
  }
  async call(operation: ManagerOperationID, fields: Record<string, string | number | boolean | undefined>): Promise<ServiceCommand> {
    for (let attempt = 0; ; attempt++) {
      await this.settled();
      try { return await this.terminal(await this.runtime.submitManager(operation, fields)); }
      catch (error) {
        if (attempt < 5 && error instanceof Error && busyMessages.some((prefix) => error.message.startsWith(prefix))) continue;
        throw error;
      }
    }
  }
  retryUncertain(): Promise<ServiceCommand> { return this.runtime.retryUncertainCommand().then((command) => this.terminal(command)); }
  discardUncertain(): void { this.runtime.discardUncertainCommand(); }
  private terminal(command: ServiceCommand): Promise<ServiceCommand> {
    if (isTerminal(command)) return Promise.resolve(command);
    return new Promise((resolve, reject) => {
      let unsubscribe: () => void = () => {};
      unsubscribe = this.runtime.subscribe((state) => {
        const current = state.commands.find((item) => item.command_id === command.command_id);
        if (current && isTerminal(current)) { queueMicrotask(() => unsubscribe()); resolve(current); }
        else if (!state.open) { queueMicrotask(() => unsubscribe()); reject(new OwnWording("The worker view closed.")); }
      });
    });
  }
}
/** The previous manager request's reply was lost; it must be retried exactly or dropped before another is sent. */
export class LostReply extends OwnWording {
  constructor() { super("The previous manager request may have been admitted; its reply was lost."); }
}
const isTerminal = (command: ServiceCommand) => ["succeeded", "failed", "outcome_unknown", "cancelled"].includes(command.state);

/** The result of a succeeded command, or the manager's own failure. */
export function resultOf(command: ServiceCommand): Record<string, unknown> {
  if (command.state === "succeeded" && command.result) return command.result;
  if (command.state === "outcome_unknown") throw new ManagerFailure("outcome_unknown", "The manager did not say whether this was done.");
  throw new ManagerFailure(command.terminal_code ?? command.state, command.terminal_summary ?? "The session manager refused this request.");
}

// ---- Decoding --------------------------------------------------------------------------------------------

const invalid = () => new ManagerFailure("invalid_reply", "The conversation reply is not in a form this Web UI understands.");
const isObject = (value: unknown): value is Record<string, unknown> => typeof value === "object" && value !== null && !Array.isArray(value);

export function decodePage(result: Record<string, unknown>): ConversationPage {
  const entries = result.entries, history = result.history, cursor = result.next_cursor;
  if (!Array.isArray(entries) || !isObject(history) || typeof history.available !== "boolean" || !(cursor === null || typeof cursor === "string")) throw invalid();
  const decoded: Entry[] = [];
  for (const entry of entries) {
    if (!isObject(entry) || typeof entry.at !== "string" || typeof entry.trigger !== "string" || !Array.isArray(entry.turns)) throw invalid();
    const native = entry.native ?? null;
    if (native !== null && (!isObject(native) || typeof native.key !== "string" || !Array.isArray(native.items) || !Array.isArray(native.inputs))) throw invalid();
    for (const turn of entry.turns) if (!isObject(turn) || typeof turn.turn_id !== "string" || typeof turn.state !== "string") throw invalid();
    decoded.push({...(entry as unknown as Entry), native: native as NativeTurn | null,
      turns: (entry.turns as unknown as LogTurn[]).map((turn) => ({...turn, control_events: Array.isArray(turn.control_events) ? turn.control_events : []}))});
  }
  const unavailable = isObject(history.unavailable) && typeof history.unavailable.code === "string" && typeof history.unavailable.summary === "string"
    ? {code: history.unavailable.code, summary: history.unavailable.summary} : undefined;
  return {entries: decoded, history: {available: history.available, ...(unavailable ? {unavailable} : {})}, next_cursor: cursor};
}

export function decodeTurns(result: Record<string, unknown>): LogTurn[] {
  if (!Array.isArray(result.turns)) throw invalid();
  return result.turns.map((turn) => {
    if (!isObject(turn) || typeof turn.turn_id !== "string" || typeof turn.state !== "string") throw invalid();
    const value = turn as unknown as LogTurn;
    return {...value, control_events: Array.isArray(value.control_events) ? value.control_events : []};
  });
}

// ---- Labels (pure) ---------------------------------------------------------------------------------------

export type Tone = "ok" | "warn" | "neutral" | "live";
export interface Badge { label: string; tone: Tone; detail?: string }

/** The key an entry keeps across refreshes: the harness's own turn, else the first Teamup record. */
export function entryKey(entry: Entry): string {
  return entry.native ? `n:${entry.native.key}` : `t:${entry.turns[0]?.turn_id ?? entry.at}`;
}

export function triggerLabel(entry: Entry, nameOf: (memberID: string) => string | undefined): string {
  switch (entry.trigger) {
    case "wake": return "Wake";
    case "direct": {
      const author = entry.turns.find((turn) => turn.author_member_id)?.author_member_id;
      return `Direct · ${(author && nameOf(author)) || "unknown member"}`;
    }
    case "self": return "Self-started";
    case "onboarding": return "Onboarding";
    default: return entry.trigger;
  }
}

const controlWords: Record<string, string> = {stop_task: "Stop requested", pause: "Pause requested", interrupt: "Interrupt requested", model_change: "Model changed", cancel: "Cancel requested", deadline_cancel: "Deadline reached, cancelled"};
export function controlEventLabel(event: ControlEvent, formatTime: (value: string) => string): string {
  return `${controlWords[event.kind] ?? event.kind.replace(/_/g, " ")} ${formatTime(event.at)}${event.result ? ` (${event.result.replace(/_/g, " ")})` : ""}`;
}

const dispositionWords: Record<string, Badge> = {
  completed: {label: "Completed", tone: "ok"}, cancelled: {label: "Cancelled", tone: "neutral"}, failed: {label: "Failed", tone: "warn"},
  timed_out: {label: "Timed out", tone: "warn"}, connection_lost: {label: "Connection lost", tone: "warn"}
};

/** The turn log's newest record of an entry: the one whose state the badge and actions follow. */
export const lastTurn = (entry: Entry): LogTurn | undefined => entry.turns.at(-1);

export function badgeOf(entry: Entry): Badge {
  const turn = lastTurn(entry);
  if (turn?.state === "pending") return {label: "Waiting for the current turn", tone: "neutral"};
  if (turn?.delivery === "uncertain") return {label: "Delivery uncertain", tone: "warn", detail: "Teamup cannot tell whether the worker received this message."};
  if (turn?.state === "rejected") return {label: "Not delivered", tone: "warn", detail: turn.reject_reason ? turn.reject_reason.replace(/_/g, " ") : undefined};
  if (turn?.state === "cancelled_before_submit") return {label: "Cancelled before sending", tone: "neutral", detail: turn.reject_reason ? turn.reject_reason.replace(/_/g, " ") : undefined};
  if (entry.native?.running || turn?.state === "submitted") return {label: "Running", tone: "live"};
  if (entry.disposition === "unmapped") {
    const raw = entry.turns.map((value) => value.native_terminal).find(Boolean) || entry.native?.native_terminal;
    return {label: raw || "Ended (unmapped)", tone: "neutral", detail: "The harness's own end value, which Teamup does not map."};
  }
  if (entry.disposition && dispositionWords[entry.disposition]) return dispositionWords[entry.disposition];
  if (entry.disposition) return {label: entry.disposition.replace(/_/g, " "), tone: "neutral"};
  return {label: "Ended", tone: "neutral", detail: "Only the harness's history records this turn."};
}

/** Whether any part of the conversation is still moving, so it is worth refreshing. */
export function isRunning(entries: Entry[]): boolean {
  return entries.some((entry) => entry.native?.running || entry.turns.some((turn) => turn.state === "pending" || turn.state === "submitted"));
}

export const canCancel = (turn: LogTurn) => turn.state === "pending";
export const canSettleUncertain = (turn: LogTurn) => turn.delivery === "uncertain";

const noteWords: Record<string, string> = {derived_boundary: "derived: the start of this turn was inferred", reply_answers_inputs_together: "one reply answers several messages together"};
export const noteLabel = (note: string) => noteWords[note] ?? note.replace(/_/g, " ");

export function itemLabel(item: ConversationItem): string {
  switch (item.kind) {
    case "prompt": return "Prompt";
    case "assistant": return "Reply";
    case "tool": return item.tool ? `Tool · ${item.tool.name}` : "Tool";
    case "error": return "Error";
    case "cancelled": return "Cancelled";
    case "empty_reply": return "Empty reply";
  }
}

/** "history unavailable: <reason>" (G4): the merged view says why the harness side is missing. */
export const historyNotice = (history: HistoryState) => history.available ? undefined : `History unavailable: ${history.unavailable?.summary ?? "the harness history could not be read"}`;

/** "2 min ago" for the row fact; a fixed `now` keeps it testable. */
export function ago(value: string, now: number): string {
  const seconds = Math.max(0, Math.round((now - Date.parse(value)) / 1000));
  if (Number.isNaN(seconds)) return "";
  if (seconds < 45) return "just now";
  const minutes = Math.round(seconds / 60);
  if (minutes < 60) return `${minutes} min ago`;
  const hours = Math.round(minutes / 60);
  if (hours < 36) return `${hours} h ago`;
  return `${Math.round(hours / 24)} d ago`;
}

// ---- Room actions (U2) -----------------------------------------------------------------------------------

export interface RoomActionSent { messageID: string; channelID: string }
export interface RoomActionAcknowledged { messageID: string }
export interface RoomActions { sent: RoomActionSent[]; acknowledged: RoomActionAcknowledged[] }
export function roomActionText(actions: RoomActions | undefined): string | undefined {
  if (!actions) return undefined;
  if (actions.sent.length === 0 && actions.acknowledged.length === 0) return "no room action";
  return [actions.sent.length ? `sent ${actions.sent.length}` : "", actions.acknowledged.length ? `acknowledged ${actions.acknowledged.length}` : ""].filter(Boolean).join(", ");
}

/** The worker's room actions inside one window of time, counted. A failed read returns undefined, never an empty result: the row then adds no clause. */
export async function fetchRoomActions(transport: RoomTransport, memberID: string, from: string, to: string): Promise<RoomActions | undefined> {
  const fromMicros = Date.parse(from) * 1000, toMicros = Date.parse(to) * 1000;
  if (!Number.isFinite(fromMicros) || !Number.isFinite(toMicros)) return undefined;
  try {
    const sent: RoomActionSent[] = [], acknowledged: RoomActionAcknowledged[] = [];
    let cursor: string | null = null;
    do {
      const suffix: string = cursor ? `&cursor=${encodeURIComponent(cursor)}` : "";
      const page: {sent?: unknown[]; acknowledged?: unknown[]; has_more?: boolean; next_cursor?: unknown} = await transport.fetchJSON(
        `/api/v1/members/${encodeURIComponent(memberID)}/room-actions?from_us=${fromMicros}&to_us=${toMicros}&limit=100${suffix}`);
      if (!Array.isArray(page.sent) || !Array.isArray(page.acknowledged)) return undefined;
      for (const item of page.sent) {
        if (!isObject(item) || typeof item.message_id !== "string" || typeof item.channel_id !== "string") return undefined;
        sent.push({messageID: item.message_id, channelID: item.channel_id});
      }
      for (const item of page.acknowledged) {
        if (!isObject(item) || typeof item.message_id !== "string") return undefined;
        acknowledged.push({messageID: item.message_id});
      }
      if (!page.has_more) cursor = null;
      else if (typeof page.next_cursor === "string" && page.next_cursor) cursor = page.next_cursor;
      else return undefined;
    } while (cursor);
    return {sent, acknowledged};
  } catch (error) { console.warn("Teamup room actions read failed", error); return undefined; }
}

/** The window a turn's room actions are asked for: its start to its end. */
export function entryWindow(entry: Entry): {from: string; to: string} | undefined {
  const from = entry.native?.started_at ?? entry.turns.map((turn) => turn.started_at ?? turn.submitted_at).find(Boolean);
  const to = entry.native?.ended_at ?? entry.turns.map((turn) => turn.ended_at).filter(Boolean).at(-1);
  return from && to ? {from, to} : undefined;
}

// ---- The conversation controller -------------------------------------------------------------------------

export interface Clock { now(): number; later(run: () => void, ms: number): unknown; cancel(handle: unknown): void }
export const pageSize = 20;
export const runningRefreshMs = 5000;

export type FullItem = {state: "loading"} | {state: "ready"; text: string} | {state: "too_large"; bytes: number; budget: number} | {state: "unavailable"; summary: string} | {state: "failed"; message: string};
export interface ComposerState { sending: boolean; error?: string; uncertain?: boolean }
export interface ConversationState {
  status: "loading" | "ready" | "error";
  error?: string;
  entries: Entry[];
  history: HistoryState;
  nextCursor: string | null;
  loadingOlder: boolean;
  olderError?: string;
  refreshError?: string;
  composer: ComposerState;
  /** Message actions in flight or failed, by turn ID. */
  actions: Record<string, {busy: boolean; error?: string}>;
  full: Record<string, FullItem>;
  /** The room actions of entries whose read completed. An entry with no value here has none read yet, or its last read failed. */
  roomActions: Record<string, RoomActions>;
  /** Entries whose room actions could not be read; the turn says so and offers Retry (AT-144 D2 #9). */
  roomActionFailures?: Record<string, true>;
}

const describe = (error: unknown) => failureText(error);

export class ConversationController {
  private state: ConversationState = {status: "loading", entries: [], history: {available: true}, nextCursor: null, loadingOlder: false, composer: {sending: false}, actions: {}, full: {}, roomActions: {}};
  private readonly listeners = new Set<(state: ConversationState) => void>();
  private timer: unknown;
  private stopped = false;
  private reading?: Promise<void>;
  private again = false;
  private generation = 0;
  private roomActionPass = 0;
  private readonly roomActionReads = new Set<string>();
  private readonly roomActionAttempts = new Map<string, number>();

  constructor(private readonly port: ManagerPort, readonly bindingID: string, private readonly clock: Clock,
    private readonly newKey: () => string, private readonly memberID?: string, private readonly transport?: RoomTransport) {}

  current(): ConversationState { return this.state; }
  subscribe(listener: (state: ConversationState) => void): () => void { this.listeners.add(listener); return () => { this.listeners.delete(listener); }; }
  private patch(patch: Partial<ConversationState>) { this.state = {...this.state, ...patch}; for (const listener of [...this.listeners]) listener(this.state); }

  /** Loads the newest page. */
  start(): void { this.stopped = false; void this.refresh(); }
  /** Stops the 5 s refresh and ignores replies that arrive later (the panel closed). */
  stop(): void {
    this.stopped = true; this.generation++;
    if (this.timer !== undefined) { this.clock.cancel(this.timer); this.timer = undefined; }
  }

  /** Reads the newest page again and keeps the older pages already shown; reads never overlap. */
  refresh(): Promise<void> {
    if (this.stopped) return Promise.resolve();
    if (this.reading) { this.again = true; return this.reading; }
    const generation = this.generation;
    this.reading = (async () => {
      try {
        const page = decodePage(resultOf(await this.port.call("worker.conversation", {binding_id: this.bindingID, limit: pageSize})));
        if (generation !== this.generation) return;
        this.patch({status: "ready", error: undefined, refreshError: undefined, ...this.merge(page)});
        void this.loadRoomActions();
      } catch (error) {
        if (generation !== this.generation) return;
        if (error instanceof TransportResponseLostError || error instanceof LostReply) this.port.discardUncertain();
        if (this.state.status === "ready") this.patch({refreshError: describe(error)}); else this.patch({status: "error", error: describe(error)});
      } finally {
        this.reading = undefined;
        if (generation === this.generation) {
          if (this.again) { this.again = false; void this.refresh(); } else this.schedule();
        }
      }
    })();
    return this.reading;
  }

  private merge(page: ConversationPage): Pick<ConversationState, "entries" | "history" | "nextCursor"> {
    const first = this.state.entries.length === 0 || this.state.status !== "ready";
    if (first) return {entries: page.entries, history: page.history, nextCursor: page.next_cursor};
    const oldest = page.entries.at(-1);
    const fresh = new Set(page.entries.map(entryKey));
    // Older pages stay as loaded; whatever sat in the refreshed range is replaced by the new read.
    const kept = oldest ? this.state.entries.filter((entry) => !fresh.has(entryKey(entry)) && Date.parse(entry.at) < Date.parse(oldest.at)) : this.state.entries;
    return {entries: [...page.entries, ...kept], history: page.history, nextCursor: kept.length > 0 ? this.state.nextCursor : page.next_cursor};
  }

  private schedule(): void {
    if (this.stopped || this.timer !== undefined || !isRunning(this.state.entries)) return;
    this.timer = this.clock.later(() => { this.timer = undefined; void this.refresh(); }, runningRefreshMs);
  }
  /** A room event says this worker changed; read again soon rather than wait for the timer. */
  nudge(): void { if (this.state.status === "ready" && !this.stopped) void this.refresh(); }

  async loadOlder(): Promise<void> {
    const cursor = this.state.nextCursor;
    if (!cursor || this.state.loadingOlder || this.stopped) return;
    const generation = this.generation;
    this.patch({loadingOlder: true, olderError: undefined});
    try {
      const page = decodePage(resultOf(await this.port.call("worker.conversation", {binding_id: this.bindingID, limit: pageSize, cursor})));
      if (generation !== this.generation) return;
      this.patch({entries: appendOlder(this.state.entries, page.entries), nextCursor: page.next_cursor, loadingOlder: false,
        history: this.state.history.available ? page.history : this.state.history});
      void this.loadRoomActions();
    } catch (error) {
      if (generation !== this.generation) return;
      if (error instanceof TransportResponseLostError || error instanceof LostReply) this.port.discardUncertain();
      this.patch({loadingOlder: false, olderError: describe(error)});
    }
  }

  /** The whole text of one item that was cut for the page ("Show full"). */
  async showFull(entry: Entry, item: ConversationItem, part: "text" | "arguments" | "result" = "text"): Promise<void> {
    const key = fullKey(entry, item, part);
    if (!entry.native || this.state.full[key]?.state === "loading") return;
    const generation = this.generation;
    this.patch({full: {...this.state.full, [key]: {state: "loading"}}});
    const set = (value: FullItem) => { if (generation === this.generation) this.patch({full: {...this.state.full, [key]: value}}); };
    try {
      const result = resultOf(await this.port.call("worker.conversation-item", {binding_id: this.bindingID, turn_key: entry.native.key, item_id: item.id}));
      const whole = result.item as ConversationItem | null | undefined;
      const tooLarge = result.too_large as {bytes: number; budget: number} | null | undefined;
      const unavailable = result.unavailable as {summary: string} | null | undefined;
      const excerpt = whole ? (part === "text" ? whole.text : whole.tool?.[part]) : undefined;
      if (tooLarge) set({state: "too_large", bytes: tooLarge.bytes, budget: tooLarge.budget});
      else if (unavailable) set({state: "unavailable", summary: unavailable.summary});
      else if (excerpt) set({state: "ready", text: excerpt.text});
      else set({state: "failed", message: "The item is not in the history any more."});
    } catch (error) {
      if (error instanceof TransportResponseLostError || error instanceof LostReply) this.port.discardUncertain();
      set({state: "failed", message: describe(error)});
    }
  }

  /** Sends a direct message. Resolves true once the manager has accepted it (it is then the newest turn). */
  async send(text: string): Promise<boolean> {
    if (this.state.composer.sending) return false;
    const generation = this.generation;
    this.patch({composer: {sending: true}});
    return this.settleSend(() => this.port.call("worker.message", {binding_id: this.bindingID, text, idempotency_key: this.newKey()}), generation);
  }
  /** After a lost reply: asks again with the very same request, so the message is never sent twice. */
  retrySend(): Promise<boolean> {
    const generation = this.generation;
    this.patch({composer: {sending: true}});
    return this.settleSend(() => this.port.retryUncertain(), generation);
  }
  /** After a lost reply, gives up on knowing; the message may or may not have been sent, and the conversation shows which. */
  forgetSend(): void { this.port.discardUncertain(); this.patch({composer: {sending: false}}); void this.refresh(); }
  private async settleSend(run: () => Promise<ServiceCommand>, generation: number): Promise<boolean> {
    try {
      resultOf(await run());
      if (generation !== this.generation) return true;
      this.patch({composer: {sending: false}});
      await this.refresh();
      return true;
    } catch (error) {
      if (generation !== this.generation) return false;
      if (error instanceof TransportResponseLostError || error instanceof LostReply) {
        this.patch({composer: {sending: false, uncertain: true, error: "No reply. The message may have been sent."}});
      } else this.patch({composer: {sending: false, error: describe(error)}});
      return false;
    }
  }

  cancel(turnID: string): Promise<boolean> { return this.settle(turnID, "worker.message-cancel", {turn_id: turnID}); }
  discard(turnID: string): Promise<boolean> { return this.settle(turnID, "worker.message-discard", {turn_id: turnID}); }
  /** Sends the kept message again as a new direct message; the old attempt is retired by the manager. */
  resend(turnID: string): Promise<boolean> { return this.settle(turnID, "worker.message-resend", {turn_id: turnID, idempotency_key: this.newKey()}); }
  /** Resolves true once the manager has done the action, so the caller can move focus off the item that left. */
  private async settle(turnID: string, operation: ManagerOperationID, fields: Record<string, string>): Promise<boolean> {
    if (this.state.actions[turnID]?.busy) return false;
    const generation = this.generation;
    this.patch({actions: {...this.state.actions, [turnID]: {busy: true}}});
    try {
      resultOf(await this.port.call(operation, fields));
      if (generation !== this.generation) return false;
      const {[turnID]: _done, ...rest} = this.state.actions;
      this.patch({actions: rest});
      await this.refresh();
      return true;
    } catch (error) {
      if (generation !== this.generation) return false;
      if (error instanceof TransportResponseLostError || error instanceof LostReply) this.port.discardUncertain();
      this.patch({actions: {...this.state.actions, [turnID]: {busy: false, error: error instanceof ManagerFailure ? error.message : `${describe(error)} Check the conversation before trying again.`}}});
      void this.refresh();
      return false;
    }
  }
  /**
   * Steers the head waiting message into the running turn (AT-71 §5). Every attempt has its own key. "missed" (the turn ended
   * first) leaves the message at the head to run next; "stale" says the capability or the head changed, so the caller refreshes
   * the worker summary. Both show their exact notice on the message.
   */
  async steer(turnID: string): Promise<SteerResult> {
    if (this.state.actions[turnID]?.busy) return "busy";
    const generation = this.generation;
    this.patch({actions: {...this.state.actions, [turnID]: {busy: true}}});
    try {
      resultOf(await this.port.call("worker.message-steer", {turn_id: turnID, idempotency_key: this.newKey()}));
      if (generation !== this.generation) return "accepted";
      const {[turnID]: _done, ...rest} = this.state.actions;
      this.patch({actions: rest});
      await this.refresh();
      return "accepted";
    } catch (error) {
      if (generation !== this.generation) return "failed";
      if (error instanceof TransportResponseLostError || error instanceof LostReply) this.port.discardUncertain();
      let result: SteerResult = "failed", message = error instanceof ManagerFailure ? error.message : `${describe(error)} Check the conversation before trying again.`;
      if (error instanceof ManagerFailure) {
        if (error.code === "steer_missed") { result = "missed"; message = steerMissedNotice; }
        else if (error.code === "not_steerable" || error.code === "steer_not_offered") { result = "stale"; message = steerUnavailableNotice; }
        else if (error.code === "delivering") message = "This message is already being delivered.";
      }
      this.patch({actions: {...this.state.actions, [turnID]: {busy: false, error: message}}});
      void this.refresh();
      return result;
    }
  }
  dismissActionError(turnID: string): void {
    const {[turnID]: _gone, ...rest} = this.state.actions;
    this.patch({actions: rest});
  }

  /** Room actions for the entries on show whose window is closed: one read each per pass, never two at once, and a success is kept. */
  private async loadRoomActions(): Promise<void> {
    if (!this.transport || !this.memberID) return;
    const generation = this.generation, pass = ++this.roomActionPass;
    for (const entry of this.state.entries) {
      const key = entryKey(entry), window = entryWindow(entry);
      if (!window || entry.native?.running || this.state.roomActions[key] !== undefined || this.roomActionReads.has(key) || (this.roomActionAttempts.get(key) ?? 0) >= pass) continue;
      this.roomActionReads.add(key);
      this.roomActionAttempts.set(key, pass);
      await this.readRoomActions(key, window, generation);
    }
  }

  private async readRoomActions(key: string, window: {from: string; to: string}, generation: number): Promise<void> {
    if (!this.transport || !this.memberID) return;
    let actions: RoomActions | undefined;
    try { actions = await fetchRoomActions(this.transport, this.memberID, window.from, window.to); } finally { this.roomActionReads.delete(key); }
    if (generation !== this.generation) return;
    const {[key]: _cleared, ...failures} = this.state.roomActionFailures ?? {};
    if (actions) this.patch({roomActions: {...this.state.roomActions, [key]: actions}, roomActionFailures: failures});
    else this.patch({roomActionFailures: {...failures, [key]: true}});
  }

  /** Retry on a turn whose room actions could not be read: one more read of that turn's window, on a click. */
  async retryRoomActions(key: string): Promise<void> {
    const entry = this.state.entries.find((value) => entryKey(value) === key), window = entry && entryWindow(entry);
    if (!window || this.roomActionReads.has(key)) return;
    this.roomActionReads.add(key);
    await this.readRoomActions(key, window, this.generation);
  }
}

/** Older entries go after the loaded ones; a key already present is replaced in place, never added twice (AT-83 §3.1). */
export function appendOlder(loaded: Entry[], older: Entry[]): Entry[] {
  const incoming = new Map(older.map((entry) => [entryKey(entry), entry]));
  const known = new Set<string>();
  const kept = loaded.map((entry) => { const key = entryKey(entry); known.add(key); return incoming.get(key) ?? entry; });
  return [...kept, ...older.filter((entry) => !known.has(entryKey(entry)))];
}

export type SteerResult = "accepted" | "missed" | "stale" | "failed" | "busy";
export const steerMissedNotice = "The turn ended first; it will run next";
export const steerUnavailableNotice = "Steer isn't available now";

export const fullKey = (entry: Entry, item: ConversationItem, part: string) => `${entryKey(entry)}|${item.id}|${part}`;

// ---- The last-turn fact on the member row (U2) -----------------------------------------------------------

export interface LastTurn { turn: LogTurn; actions?: RoomActions }
export const lastTurnMinIntervalMs = 10_000;
export const endedWords: Record<string, string> = {completed: "ended", cancelled: "cancelled", failed: "failed", timed_out: "timed out", connection_lost: "lost its connection", unmapped: "ended"};

/** "Last turn ended · no room action · 2 min ago"; failed, timed out and connection lost are warnings. */
export function lastTurnFact(last: LastTurn | undefined, now: number): {text: string; warn: boolean} | undefined {
  const turn = last?.turn;
  if (!turn || turn.state !== "ended" || !turn.ended_at) return undefined;
  const disposition = turn.disposition ?? "unmapped";
  const parts = [`Last turn ${endedWords[disposition] ?? "ended"}`, roomActionText(last.actions), ago(turn.ended_at, now)].filter(Boolean);
  return {text: parts.join(" · "), warn: ["failed", "timed_out", "connection_lost"].includes(disposition)};
}

/**
 * Each managed worker's newest turn, read when the worker's binding changes (not on a timer), one read at a time on
 * the manager lane. A read that fails shows nothing: the fact is an addition to the activity line, never a guess.
 */
export class LastTurnStore {
  private readonly turns = new Map<string, {key: string; last?: LastTurn; binding: WorkerBindingSummary; inFlight: boolean; pending: boolean; timer?: number; lastStarted: number; generation: number}>();
  private readonly listeners = new Set<() => void>();
  private version = 0;
  private stopped = false;
  private readonly generations=new Map<string,number>();
  constructor(private readonly port: ManagerPort, private readonly transport: RoomTransport) {}
  subscribe = (listener: () => void): (() => void) => { this.listeners.add(listener); return () => { this.listeners.delete(listener); }; };
  snapshot = (): number => this.version;
  get(bindingID: string): LastTurn | undefined { return this.turns.get(bindingID)?.last; }
  private changed() { this.version++; for (const listener of [...this.listeners]) listener(); }

  /** Reads the worker's newest turn if its binding changed since the last read. */
  observe(binding: WorkerBindingSummary): void {
    const key = `${binding.revision}:${binding.updated_at}:${binding.turn_state}`;
    if (this.turns.get(binding.binding_id)?.key === key) return;
    const prior=this.turns.get(binding.binding_id);
    this.turns.set(binding.binding_id, {key,last:prior?.last,binding,inFlight:prior?.inFlight??false,pending:true,timer:prior?.timer,lastStarted:prior?.lastStarted??-Infinity,generation:prior?.generation??this.generations.get(binding.binding_id)??0});
    this.schedule(binding.binding_id);
  }
  trigger(bindingID:string):void { const state=this.turns.get(bindingID); if(!state||this.stopped)return; state.pending=true; this.schedule(bindingID); }
  retire(bindingID:string):void { const state=this.turns.get(bindingID); if(state?.timer!==undefined)this.transport.cancelLater(state.timer);this.generations.set(bindingID,(state?.generation??this.generations.get(bindingID)??0)+1); this.turns.delete(bindingID); this.changed(); }
  stop():void { this.stopped=true; for(const state of this.turns.values()){if(state.timer!==undefined)this.transport.cancelLater(state.timer);state.generation++;} this.turns.clear(); }
  private schedule(bindingID:string):void {
    const state=this.turns.get(bindingID); if(!state||this.stopped||state.inFlight||!state.pending||state.timer!==undefined)return;
    const delay=Math.max(0,lastTurnMinIntervalMs-(Date.now()-state.lastStarted));
    if(delay>0&&typeof this.transport.later==="function"){state.timer=this.transport.later(()=>{const current=this.turns.get(bindingID);if(current)current.timer=undefined;this.schedule(bindingID);},delay);return;}
    state.pending=false;state.inFlight=true;state.lastStarted=Date.now();const generation=++state.generation;this.generations.set(bindingID,generation);void this.read(bindingID,generation);
  }
  private async read(bindingID:string,generation:number): Promise<void> {
    const initial=this.turns.get(bindingID);if(!initial)return;const binding=initial.binding;
    try {
      const turns = decodeTurns(resultOf(await this.port.call("worker.turns", {binding_id: binding.binding_id, limit: 1})));
      const turn = turns[0];
      if (this.stopped||this.turns.get(bindingID)?.generation!==generation) return;
      let actions: RoomActions | undefined;
      if (turn?.state === "ended" && turn.ended_at && binding.member_id && (turn.started_at ?? turn.submitted_at)) {
        actions = await fetchRoomActions(this.transport, binding.member_id, (turn.started_at ?? turn.submitted_at)!, turn.ended_at);
      }
      const state=this.turns.get(bindingID);if(state&&state.generation===generation)state.last=turn ? {turn, actions}:undefined;
    } catch (error) {
      if (error instanceof TransportResponseLostError || error instanceof LostReply) this.port.discardUncertain();
      // Try again at the next change of the binding.
      // A later binding change or command event will retry.
    }
    const state=this.turns.get(bindingID);if(!state||state.generation!==generation||this.stopped)return;state.inFlight=false;this.changed();this.schedule(bindingID);
  }
}

/** Whether the Conversation panel can be offered for a member: the manager offers the read, and the worker has a binding. */
export function conversationAccess(runtime: {plugins: import("./types").PluginStatus[]; services: import("./types").ServiceView[]; bindings: WorkerBindingSummary[]; provenanceKnown: boolean},
  memberID: string): {binding: WorkerBindingSummary; canSend: boolean; canTurns: boolean; canSteer: boolean} | undefined {
  const service = managerService(runtime.plugins, runtime.services);
  if (!service || !managerOperation(service, "worker.conversation")) return undefined;
  const binding = runtime.bindings.find((value) => value.member_id === memberID && value.binding_state === "managed");
  if (!binding) return undefined;
  return {binding, canSend: Boolean(managerOperation(service, "worker.message")), canTurns: Boolean(managerOperation(service, "worker.turns")),
    // Steer needs both: the binding's own capability from its latest summary and the published operation (AT-71 §5.1).
    canSteer: binding.conversation_capabilities?.steer === true && Boolean(managerOperation(service, "worker.message-steer"))};
}
