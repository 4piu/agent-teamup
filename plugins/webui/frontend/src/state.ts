import {BookmarkMutations, bookmarkPath} from "./bookmark-mutations";
import type {BookmarkPage} from "./bookmark-window";
import {OwedLedger} from "./owed-ledger";
import {newRequestKey} from "./request-key";
import type {SeenResponse, Channel, ConnectionState, Dismissal, DismissBody, InboxView, UnreadSummary, LiveMember, LiveSnapshot, Member, Message, MessageAdmissionResponse, MessageChange, MessageChangeReason, MessageCreateRequest, MessagePage, ReactionReceipt, ReactionSummaryListPage, ReactorPage, ReadState, RoomSnapshot, RoomView} from "./types";
import {unreadFor} from "./composition";
import {RuntimeController} from "./runtime";
import {WorkerCommands} from "./worker-commands";
import {SidebarOrderStore} from "./sidebar-order";
import {RoomInstructionsStore} from "./room-instructions";
import {ProjectStore} from "./project";
import {ConfigSettingsStore} from "./config-settings";
import {AgentsAfterRestartStore} from "./agents-after-restart";
import type {AttachmentLimits, AttachmentPage, HumanStatus, HumanStatusState, QuestionAnswer, QuestionBatch, QuestionBatchPage, QuestionBatchResult} from "./types";
import {newerBatch, type AnswersPayload} from "./question-batch";
import {browserURL, createBrowserTransport, HTTPError, TransportResponseLostError, type BrowserSession, type EventSourceLike, type RoomRequestInit, type RoomTransport} from "./transport";
import {failureShown, OwnWording} from "./failure";
import {words, type Text} from "./words";
import {t} from "./i18n";
export {createBrowserTransport, HTTPError, TransportResponseLostError};
export type {BrowserSession, EventSourceLike, RoomTransport};

export const messageWindowLimit = 300;
/** every page read: the latest page, older and newer pages, and the messages after an open's target. */
const historyPageSize = 100;
/** An open reads this many messages up to and including its target. */
const openOlderSize = 60;
const unreadIntervalMilliseconds = 1000;
export const owedCollectionMs = 100;
const shownEventLimit = 40;
const heldQuietMilliseconds = 250;
const seenBatchSize = 100;
const reconnectMaximumMilliseconds = 10_000;
function activeChannels(snapshot: RoomSnapshot): Channel[] {
  return snapshot.channels.filter((channel) => channel.status !== "archived" && !channel.archived_at);
}

export function initialChannel(snapshot: RoomSnapshot, prior?: string): string | undefined {
  const channels = activeChannels(snapshot);
  // Keep an already-open channel visible when it becomes archived so its
  // messages (including reactions) remain readable while mutations lock.
  if (prior && snapshot.channels.some((channel) => channel.id === prior)) return prior;
  return channels.find((channel) => channel.global)?.id ?? channels[0]?.id;
}

export function replaceLiveMember(live: LiveSnapshot, member: LiveMember): LiveSnapshot {
  return {
    ...live,
    members: [...live.members.filter((current) => current.id !== member.id), member]
  };
}

function validLiveSnapshot(value: LiveSnapshot): boolean {
  return typeof value === "object" && value !== null && Array.isArray(value.members) && value.members.every(validLiveMember) &&
    typeof value.runtime === "object" && value.runtime !== null && typeof value.runtime.state === "string";
}

function validLiveMember(value: LiveMember): boolean {
  return typeof value === "object" && value !== null && typeof value.id === "string" && value.id.length > 0 &&
    ["active", "dismissed"].includes(value.membership) && ["online", "offline"].includes(value.presence) &&
    validActivity(value.activity) && validRuntime(value.runtime) && (value.kind === "agent" ? typeof value.mail_paused === "boolean" && ["byoc", "managed"].includes(value.control_mode as string) : value.kind === "human" && value.control_mode === null && !("mail_paused" in value)) && validWorker(value.worker);
}

/** The app's message behind a failed turn: null, or text of 1 to 2,000 code points. */
export function validReasonDetail(field: unknown): boolean {
  return field === null || typeof field === "string" && Array.from(field).length >= 1 && Array.from(field).length <= 2000;
}

function validWorker(value:LiveMember["worker"]):boolean {
  const nullable=(field:unknown)=>field===null||typeof field==="string";
  const date=(field:unknown)=>typeof field==="string"&&Number.isFinite(Date.parse(field));
  return value===null || typeof value==="object" && value!==null && typeof value.state==="string" && value.state.length>0 &&
    ["idle","busy",null].includes(value.sub_state) && nullable(value.reason) && validReasonDetail(value.reason_detail) && nullable(value.model) && nullable(value.effort) &&
    (value.context === null || typeof value.context === "object" && value.context !== null && Number.isInteger(value.context.used_tokens) && value.context.used_tokens >= 0 && (value.context.window_tokens === null || Number.isInteger(value.context.window_tokens) && value.context.window_tokens >= 1)) &&
    typeof value.host_id==="string" && value.host_id.startsWith("svc_") && ["claude-stream-json","codex-app-server","copilot-acp","opencode-service","antigravity-acp"].includes(value.adapter) &&
    (value.resumes_at===null || value.state==="limited" && date(value.resumes_at)) &&
    (value.activity === null || typeof value.activity === "object" && value.activity !== null && typeof value.activity.text === "string" && Array.from(value.activity.text).length >= 1 && Array.from(value.activity.text).length <= 120 && date(value.activity.since)) &&
    date(value.reported_at) && Array.isArray(value.limits) && value.limits.every(entry=>typeof entry==="object"&&entry!==null&&typeof entry.slot==="string"&&["five_hour","weekly","other"].includes(entry.kind)&&typeof entry.used_percent==="number"&&(entry.resets_at===null||date(entry.resets_at))&&date(entry.observed_at));
}

function validRuntime(value: LiveMember["runtime"]): boolean {
  return value === null || (typeof value === "object" && Array.isArray(value.limits));
}

function validActivity(value: LiveMember["activity"]): boolean {
  return value === null || (typeof value === "object" && ["idle", "busy", "waiting", "unavailable", "unknown"].includes(value.status) &&
    typeof value.historical === "boolean" && validLimitHold(value.limit_hold));
}

function validLimitHold(value: NonNullable<LiveMember["activity"]>["limit_hold"]): boolean {
  const date = (field: unknown) => typeof field === "string" && Number.isFinite(Date.parse(field));
  return value == null || typeof value === "object" && date(value.since) && date(value.retry_at) && (value.resets_at === null || date(value.resets_at));
}

/**
 * The newest sequence a list may read up to: the snapshot's watermark, or the newest message the stream announced since, if
 * that is later. A list that read only up to an older watermark would miss the message that made it read again.
 */
export function readBound(snapshot: Pick<RoomSnapshot, "through_sequence">, head?: number): number {
  return Math.max(snapshot.through_sequence, head ?? 0);
}

export function mergeMessages(current: Message[], older: Message[]): Message[] {
  const byID = new Map<string, Message>();
  for (const message of older) byID.set(message.id, message);
  for (const message of current) {const previous=byID.get(message.id);byID.set(message.id,!message.mentions?.length&&previous?.mentions?.length?{...message,mentions:previous.mentions}:message);}
  return [...byID.values()].sort((left, right) => left.accepted_sequence - right.accepted_sequence);
}

export function newerReactions(current: Message["reactions"], incoming: Message["reactions"]): Message["reactions"] {
  if (!incoming) return current;
  if (!current || incoming.sequence > current.sequence) return incoming;
  return current;
}

function parseEvent<T>(event: MessageEvent<string>): T {
  return JSON.parse(event.data) as T;
}

/** Durable events that describe a service's lifecycle or its published resources, not the room: explicit no-ops. */
interface DurableDocument {sequence: number; event_type?: string; resource_type?: string; resource_id?: string; resource_revision?: number; correlation_id?: string}
const serviceStateEvents: ReadonlySet<string> = new Set(["service.resource.updated", "service.resources.reset", "service.runtime.updated"]);

/** A mark-as-read request: the summary's through_sequence, in one channel or (absent) in all. */
export interface MarkRequest { through: number; channelID?: string }

/** The running attachment limits in a configuration document; throws when the room does not give valid ones. */
export function attachmentLimitsOf(config: import("./types").ConfigDocument | undefined): AttachmentLimits {
  const running = (key: string): unknown => Array.isArray(config?.entries) ? config.entries.find(entry => entry?.key === key)?.running : undefined;
  const max_attachment_bytes = running("max_attachment_bytes");
  const max_message_attachments = running("max_message_attachments");
  const max_message_bytes = running("max_message_bytes");
  if (typeof max_attachment_bytes !== "number" || !Number.isSafeInteger(max_attachment_bytes) || max_attachment_bytes < 1 ||
    typeof max_message_attachments !== "number" || !Number.isSafeInteger(max_message_attachments) || max_message_attachments < 1 ||
    typeof max_message_bytes !== "number" || !Number.isSafeInteger(max_message_bytes) || max_message_bytes < 1) throw new Error("The room did not provide valid attachment limits.");
  return {max_attachment_bytes, max_message_attachments, max_message_bytes};
}

/** The running wake delays for normal and low mail in a configuration document; throws when the room doesn't give valid ones. */
export function priorityDelaysOf(config: import("./types").ConfigDocument | undefined): import("./composition").PriorityDelays {
  const running = (key: string): unknown => Array.isArray(config?.entries) ? config.entries.find(entry => entry?.key === key)?.running : undefined;
  const normal_delay_ms = running("normal_delay_ms"), low_delay_ms = running("low_delay_ms");
  if (typeof normal_delay_ms !== "number" || !Number.isSafeInteger(normal_delay_ms) || normal_delay_ms < 0 ||
    typeof low_delay_ms !== "number" || !Number.isSafeInteger(low_delay_ms) || low_delay_ms < -1) throw new Error("The room did not provide valid delays.");
  return {normal_delay_ms, low_delay_ms};
}

export class RoomController {
  private state: RoomView = {connection: "connecting", messages: [], hasMore: false, loadingOlder: false};
  private readonly listeners = new Set<(state: RoomView) => void>();
  private source?: EventSourceLike;
  private generation = 0;
  /** the only record of the message reads the page owes (announced arrivals, changes to shown messages, failed reads). */
  private readonly owed = new OwedLedger();
  /** the current refresh while its read is out; a refresh that started later abandons an earlier one, which no longer holds the gate. */
  private refreshOut = 0;
  private refreshTokens = 0;
  /** The ledger's generation when the last refresh started: the limit of 40 counts only entries raised after it. */
  private refreshGeneration = 0;
  /** the one wake-up for the start decision, and the time it is due; the clock never reads earlier than a timer that has fired. */
  private owedTimer?: number;
  private owedTimerAt = 0;
  private clockFloor = 0;
  private quiet = 0;
  private quietChanged = false;
  private durableCursor = 0;
  private stopped = false;
  private retry = 0;
  // Each re-read; only the newest one applies its result.
  private refreshRequest = 0;
  private retryTimer?: number;
  private refetchTimer?: number;
  // Messages the room announced (message.accepted) and this tab has yet to read, one by one, in a 50 ms collection window.
  // Entries this view already presented since the last
  // resynchronization. A failed Seen write is not retried until the next
  // resynchronization reads the authoritative state again.
  private readonly presentedSeen = new Set<string>();
  // The unread summary: one read at a time, at most one a second, and one more afterwards when something changed meanwhile.
  private inboxRead?: Promise<void>;
  private unreadStartedAt = 0;
  private unreadDirty = false;
  private unreadTimer?: number;
  private questionCountTimer?: number;
  private readonly questionEventPending = new Set<string>();
  // After a dropped stream the replayed message events are held: a small replay is applied one by one once it goes quiet, a
  // large one (over shownEventLimit announcements, however it is chunked) is replaced by one window read.
  private holding = false;
  /** the stream whose reconnect refresh is out; a newer stream abandons an older one's. */
  private recoveryRefresh: unknown;
  /** the stream whose reconnect refresh has answered, and the sequence it reached: a first-frame reset not beyond it needs no second refresh. */
  private recoveryGeneration = 0;
  /** the stream's reconnect work (re-queue the failed reads, ask for the originals, record the reset coverage) is owed to the first refresh that answers, whichever one that is; it belongs to that stream and ends with it. */
  private reconnectOwed: unknown;
  private reconnectCover?: {stream: unknown; through: number};
  /** A reconnect refresh could not inspect what arrived in the gap: the open lists read once after it. */
  private listsStale = false;
  /** A burst of announced arrivals was turned into one window read. */
  private arrivalBurst = false;
  private heldEvents: Array<{sequence: number; document: DurableDocument}> = [];
  private heldTimer?: number;
  private heldAt = 0;
  private replayFloor = 0;
  private snapshotTimer?: number;
  private following = true;
  private readonly channelHeads = new Map<string, number>();
  private newerRead?: {request: number; promise: Promise<void>};
  private newerPagingError?: Text;
  private newerErrorDismissed = false;
  private announcementFloor = 0;
  // The messages of the selected channel the controller knows of that the window lacks: sequence -> whether it counts as newer
  // (another member's, announced after the newest shown). hasNewer and newerCount are derived from it in `patch`, never carried.
  private readonly missing = new Map<number, boolean>();
  private countMissing(): number { let count = 0; for (const counted of this.missing.values()) if (counted) count++; return count; }
  // Set when a Jump's read failed: the window may have a gap below its end, so Retry is the latest-page read, not a forward page.
  private latestRetry?: {channel: string; request: number};
  private get latestRetryChannel(): string | undefined { return this.latestRetry?.request === this.channelRequest ? this.latestRetry.channel : undefined; }
  // Which request's read owns each loading flag. The flags are derived from them in `patch`: a read owns its flag only while its request is the
  // current one, so any takeover (a refresh, opening a message, a channel change, another Jump) releases what a superseded read held.
  private olderOwner?: number;
  private newerOwner?: number;
  private ownRead(read: {request: number; promise: Promise<void>} | undefined): Promise<void> | undefined { return read?.request === this.channelRequest ? read.promise : undefined; }
  get newerError(): Text | undefined { return this.newerPagingError; }
  get newerErrorHidden(): boolean { return this.newerErrorDismissed; }
  dismissNewerError(): void { this.newerErrorDismissed = true; this.patch({}); }
  setFollowingLatest(value: boolean): void { this.following = value; }

  private unreadEntryChannel?: string;
  private unreadEntryCaptured = false;
  private unreadChannelActive = true;
  private olderRead?: {request: number; promise: Promise<void>};
  private refreshRead?: Promise<void>;
  // Background reads that failed while older data stayed on screen, by what was read.
  private readonly staleReads = new Map<string, () => Promise<unknown>>();
  // Messages whose read mark did not save, so Try again sends the same ones.
  private readonly unsavedReadMarks = new Set<string>();
  private resendingReadMarks = false;
  private channelRequest = 0;
  private pagingError?: Text;
  private pagingErrorDismissed = false;
  get olderError(): Text | undefined { return this.pagingError; }
  get olderErrorHidden(): boolean { return this.pagingErrorDismissed; }
  dismissOlderError(): void {
    if (!this.pagingError) return;
    this.pagingErrorDismissed = true;
    this.patch({});
  }
  private readonly pendingMessages = new Map<string, {request: MessageCreateRequest; files: File[]; idempotencyKey: string; state: "sending" | "uncertain"; progress?: {loaded: number; total?: number}}>();
  private pendingChannelCreation?: {body: string; key: string; request: {name: string; description?: string}; instruction: string; opened?: (channelID: string) => void};
  // The current copy of each question batch seen from any source (history,
  // explicit reads, the queue, mutation results); see newerBatch.
  private readonly questionBatchCopies = new Map<string, QuestionBatch>();
  private readonly goneQuestions = new Set<string>();
  private readonly retainedWindows = new Map<symbol,Set<string>>();
  private readonly messageCopies = new Map<string,Message|null>();
  knownMessage(id:string):Message|null|undefined {return this.messageCopies.get(id);}
  retainMessageWindow(owner:symbol,messages:Message[]):void {
    this.retainedWindows.set(owner,new Set(messages.flatMap(m=>[m.id,...(m.reply_to_message_id?[m.reply_to_message_id]:[])])));
    const current=this.currentBatches(messages,true).messages;
    for(const message of current)if(!this.messageCopies.has(message.id))this.messageCopies.set(message.id,message);
    this.pruneMessageCaches();
    this.syncNotice();
  }
  releaseMessageWindow(owner:symbol):void {this.retainedWindows.delete(owner);this.pruneMessageCaches();this.syncNotice();}
  private retainedMessageIDs():Set<string> {
    return new Set([...this.state.messages.flatMap(m=>[m.id,...(m.reply_to_message_id?[m.reply_to_message_id]:[])]),...[...this.retainedWindows.values()].flatMap(ids=>[...ids])]);
  }
  private pruneMessageCaches():void {
    const retained=this.retainedMessageIDs();
    for(const id of this.messageCopies.keys())if(!retained.has(id))this.messageCopies.delete(id);
    for(const id of this.questionBatchCopies.keys())if(!retained.has(id))this.questionBatchCopies.delete(id);
    for(const id of this.goneQuestions)if(!retained.has(id))this.goneQuestions.delete(id);
    for(const id of this.presentedSeen)if(!retained.has(id))this.presentedSeen.delete(id);
    this.owed.dropChanges(id=>!retained.has(id));
  }
  private questionCountRead?: Promise<void>;
  private questionCountStale = false;

  readonly bookmarks: BookmarkMutations;
  private readonly bookmarkEvents = new Set<(deletedChannel?: string) => void>();
  subscribeBookmarkEvents(listener: (deletedChannel?: string) => void): () => void {
    this.bookmarkEvents.add(listener);
    return () => { this.bookmarkEvents.delete(listener); };
  }

  readonly runtime: RuntimeController;
  readonly sidebarOrder: SidebarOrderStore;
  readonly project: ProjectStore;
  readonly configSettings: ConfigSettingsStore;
  readonly roomInstructions: RoomInstructionsStore;
  readonly agentsAfterRestart: AgentsAfterRestartStore;
  readonly workers: WorkerCommands;
  private readonly workerMemberReads = new Map<string,{generation:number;dirty:boolean;retired:boolean;promise?:Promise<void>}>();
  private readonly transport: RoomTransport;
  private pendingReset?: {live: LiveSnapshot; cursor: number};

  constructor(base: RoomTransport) { const transport = this.transport = this.guarded(base); this.runtime = new RuntimeController(transport); this.workers = new WorkerCommands(transport, (key, error, retry) => this.readFailed(key, error, retry), key => this.readSucceeded(key)); this.sidebarOrder = new SidebarOrderStore(transport, (ok) => ok ? this.readSucceeded("sidebar-order") : this.readFailed("sidebar-order", undefined, () => this.sidebarOrder.load())); this.project = new ProjectStore(); this.configSettings = new ConfigSettingsStore(transport, document => this.project.accept(document)); this.roomInstructions = new RoomInstructionsStore(transport); this.agentsAfterRestart = new AgentsAfterRestartStore(transport, this.configSettings);
    this.bookmarks = new BookmarkMutations(transport, (id, bookmarked) => {
      const known = this.messageCopies.get(id);
      if (known) this.messageCopies.set(id, {...known, bookmarked});
      if (this.state.messages.some(message => message.id === id)) {
        this.patch({messages: this.state.messages.map(message => message.id === id ? {...message, bookmarked} : message)});
      }
    });
    base.onReplaced?.(() => this.block("replaced"));
    this.syncVisibility();
    if (typeof document !== "undefined") document.addEventListener("visibilitychange", this.visibilityChanged);
  }

  subscribe(listener: (state: RoomView) => void): () => void {
    this.listeners.add(listener);
    listener(this.state);
    return () => this.listeners.delete(listener);
  }

  current(): RoomView { return this.state; }

  /** The person was active in this browser; the room keeps its own time. */
  async reportHumanActivity(signal?: AbortSignal): Promise<void> {
    await this.transport.fetchJSON("/api/v1/session/human-activity", {method: "POST", signal});
  }
  async setHumanStatus(state: HumanStatusState, automatic: boolean, signal?: AbortSignal, idleMinutes?: number): Promise<HumanStatus> {
    // Decision: the status PUT is always passive; manual choices separately
    // record use, like explicit mailbox handling. Serves: active choices wake
    // the room, timers do not. Alternative: inspect the body in the proxy.
    // Cost: two requests for a manual choice; no extra proxy parser.
    if (!automatic) await this.transport.fetchJSON("/api/v1/session:use", {method: "POST", signal});
    if (signal?.aborted) throw new DOMException("Status choice retired", "AbortError");
    const result = await this.transport.fetchJSON<{human_status: HumanStatus}>("/api/v1/session/human-status", {
      method: "PUT", headers: {"Content-Type": "application/json"}, body: JSON.stringify(automatic && state === "away" ? {state, automatic, idle_minutes: idleMinutes} : {state, automatic}), signal
    });
    // Member/live events are authoritative: a late PUT response cannot roll back a newer manual choice in the view.
    return result.human_status;
  }

  async refreshAfterActivation(): Promise<void> {if (!this.stopped) await this.resynchronize("refresh");}

  /** The channel to open first, when the person left one open before; read once the member is known. */
  startChannel?: (memberID: string) => string | undefined;

  async start(): Promise<void> {
    // the page reads its configuration once when it starts; every part that shows a value takes it from that read.
    void this.configSettings.load();
    await this.resynchronize("connecting");
  }

  /**
   * the room's own refusals end this tab. `teamup_updated` means the room expects another protocol; `replaced`
   * means a newer connection took over; the launcher's `room_too_old` means the room is older than this app.
   * Each is terminal until the person reloads: every room request made through the guarded transport after it is refused
   * here, without leaving the page.
   */
  private guarded(base: RoomTransport): RoomTransport {
    const refusal = (error: unknown): NonNullable<RoomView["blocked"]> | undefined => {
      if (!(error instanceof HTTPError)) return undefined;
      const code = (error.document as {error?: {code?: unknown}} | null | undefined)?.error?.code;
      if (error.status === 409 && code === "teamup_updated") return "teamup_updated";
      if (error.status === 401 && code === "replaced") return "replaced";
      if (error.status === 409 && code === "room_too_old") return "room_too_old";
      return undefined;
    };
    return {
      // The answer is not wrapped in another promise: the side handler runs before the caller's own, and adds no turn to its timing.
      fetchJSON: <T,>(path: string, init?: RoomRequestInit): Promise<T> => {
        if (this.state.blocked) return Promise.reject(new Error("This page is waiting for a reload."));
        const answer = base.fetchJSON<T>(path, init);
        answer.catch((error) => { const blocked = refusal(error); if (blocked) this.block(blocked); });
        return answer;
      },
      events: (path) => base.events(path),
      onReplaced: (listener) => base.onReplaced?.(listener),
      later: (callback, milliseconds) => base.later(callback, milliseconds),
      cancelLater: (handle) => base.cancelLater(handle)
    };
  }

  private block(blocked: NonNullable<RoomView["blocked"]>): void {
    if (this.state.blocked || this.stopped) return;
    this.patch({blocked, connection: "terminal", error: undefined});
    this.pendingReset = undefined;
    this.stop();
  }

  stop(): void {
    this.stopped = true;
    if (typeof document !== "undefined") document.removeEventListener("visibilitychange", this.visibilityChanged);
    this.generation++;
    this.source?.close();
    if (this.retryTimer !== undefined) this.transport.cancelLater(this.retryTimer);
    if (this.refetchTimer !== undefined) this.transport.cancelLater(this.refetchTimer);
    if (this.owedTimer !== undefined) this.transport.cancelLater(this.owedTimer);
    for (const timer of [this.unreadTimer, this.questionCountTimer, this.snapshotTimer, this.heldTimer]) if (timer !== undefined) this.transport.cancelLater(timer);
    this.runtime.stop();
    this.workers.stop();
  }

  async selectChannel(channelID: string, retryInitialRead = false): Promise<void> {
    if (this.state.snapshot && activeChannels(this.state.snapshot).some(channel => channel.id === channelID)) this.enterUnreadChannel(channelID);
    if (!this.state.snapshot || (this.state.selectedChannelID === channelID && !retryInitialRead)) return;
    if (!activeChannels(this.state.snapshot).some((channel) => channel.id === channelID)) return;
    const request = ++this.channelRequest;
    const headBeforeRead = this.channelHeads.get(channelID) ?? 0;
    this.pagingError = undefined;
    this.pagingErrorDismissed = false;
    this.following = true;
    this.newerPagingError = undefined;
    this.olderOwner = request;
    this.patch({hasNewer: false, newerCount: 0, selectedChannelID: channelID, submission: this.messageSubmission(channelID), messages: [], hasMore: false, olderCursor: undefined, error: undefined, messageChange: this.messageChange("channel")});
    // The rows of the channel left are no longer shown: a change owed for one that no other view retains has nothing to be out of date about.
    const kept = this.retainedMessageIDs();
    this.owed.dropChanges((id) => !kept.has(id));
    this.syncNotice();
    try {
      const page = await this.fetchHistory(channelID, this.firstPageBound());
      if (request !== this.channelRequest || this.stopped) return;
      if (this.olderOwner === request) this.olderOwner = undefined;
      this.acceptLatestPage(channelID, page, headBeforeRead, "channel");
    } catch (error) {
      if (request !== this.channelRequest || this.stopped) return;
      if (this.olderOwner === request) this.olderOwner = undefined;
      this.patch({error: describeError(error)});
    }
  }

  // Capture the exact inbox projection before channel presentation can ack it.
  // Counts alone never manufacture a destination; later inbox updates do not
  // replace an entry episode. The passive scan's existing IDs own the boundary.
  enterUnreadChannel(channelID: string): void {
    this.unreadChannelActive = true;
    if (this.unreadEntryChannel === channelID) return;
    this.unreadEntryChannel = channelID;
    this.unreadEntryCaptured = false;
    this.patch({unreadEntry: undefined, entryCaptured: false});
    this.captureUnreadEntry(channelID);
  }

  private captureUnreadEntry(channelID: string): void {
    if (this.unreadEntryCaptured || this.unreadEntryChannel !== channelID) return;
    if (!this.state.inbox) return;
    this.unreadEntryCaptured = true;
    const target = this.state.inbox.firstUnread?.[channelID];
    const count = this.state.inbox.byChannel[channelID] ?? 0;
    this.patch(target && count > 0 ? {entryCaptured: true, unreadEntry: {channelID, ...target, count, reached: false}} : {entryCaptured: true});
  }

  reachUnreadEntry(id: string): void {
    const entry = this.state.unreadEntry;
    if (entry?.id === id && !entry.reached) this.patch({unreadEntry: {...entry, reached: true}});
  }

  clearUnreadEntry(leave = false): void {
    if (leave) { this.unreadEntryChannel = undefined; this.unreadEntryCaptured = false; this.unreadChannelActive = false; }
    else this.unreadEntryCaptured = true;
    this.patch({unreadEntry: undefined, entryCaptured: this.unreadEntryCaptured});
  }

  /**
   * One message by ID, for a reply's preview. Undefined when it no longer
   * exists (purged with its channel); other failures are thrown.
   */
  async message(messageID: string): Promise<Message | undefined> {
    try {
      const message = await this.transport.fetchJSON<Message>(`/api/v1/messages/${encodeURIComponent(messageID)}`);
      // A different message is not "gone": the room answered something else, so the caller must treat the read as failed.
      if (typeof message !== "object" || message === null || message.id !== messageID) throw new Error("The room returned the wrong message.");
      return this.noteRead([message])[0];
    } catch (error) {
      if (error instanceof HTTPError && error.status === 404) { this.scheduleUnreadRead(); return undefined; }
      throw error;
    }
  }

  async react(messageID: string, emoji: string, add: boolean, idempotencyKey: string): Promise<ReactionReceipt> {
    const receipt = await this.transport.fetchJSON<ReactionReceipt>(`/api/v1/messages/${encodeURIComponent(messageID)}/reactions`, {
      method: add ? "POST" : "DELETE",
      headers: {"Content-Type": "application/json", "Idempotency-Key": idempotencyKey},
      body: JSON.stringify({emoji})
    });
    await this.refreshMessageReactions(messageID);
    return receipt;
  }

  async reactions(messageID: string, emoji?: string, cursor?: string): Promise<ReactionSummaryListPage | ReactorPage> {
    const query = new URLSearchParams();
    if (emoji) query.set("emoji", emoji);
    if (cursor) query.set("cursor", cursor);
    return this.transport.fetchJSON(`/api/v1/messages/${encodeURIComponent(messageID)}/reactions${query.size ? `?${query}` : ""}`);
  }

  async refreshMessageReactions(messageID: string): Promise<void> {
    const incoming = await this.transport.fetchJSON<Message>(`/api/v1/messages/${encodeURIComponent(messageID)}`);
    if (incoming.id !== messageID) throw new Error("The room returned the wrong message.");
    this.patch({messages: this.state.messages.map((message) => message.id === messageID
      ? {...message, reactions: newerReactions(message.reactions, incoming.reactions)} : message)});
    this.readSucceeded(`message:${messageID}`);
  }

  /**
   * Opens the window around a message: one read for the message, then the
   * 20 messages up to it and the 20 after it, read together. Nothing changes
   * unless every read succeeds. Returns false when the message is gone or the
   * navigation moved on; a failed read throws.
   */
  async openAround(messageID: string, options: {channelID?: string; stillCurrent?: () => boolean} = {}): Promise<boolean> {
    const current = options.stillCurrent ?? (() => true);
    const sameChannel = options.channelID === undefined || options.channelID === this.state.selectedChannelID;
    if (sameChannel && this.state.messages.some(message => message.id === messageID)) {
      // Back from a personal view, the target is already in the window: the channel's unread entry is still captured.
      if (this.state.selectedChannelID) this.enterUnreadChannel(this.state.selectedChannelID);
      return true;
    }
    const request = this.channelRequest;
    const moved = () => this.stopped || request !== this.channelRequest || !current();
    const target = await this.message(messageID);
    if (!target || moved()) return false;
    const channel = target.channel_id;
    if (options.channelID !== undefined && options.channelID !== channel) return false;
    if (!this.state.snapshot || !activeChannels(this.state.snapshot).some(item => item.id === channel)) return false;
    const sequence = target.accepted_sequence, headBeforeRead = this.channelHeads.get(channel) ?? 0;
    const {older, later} = await this.readAround(channel, sequence);
    if (moved()) return false;
    this.acceptAroundHead(channel, sequence, later, headBeforeRead);
    this.enterUnreadChannel(channel);
    this.channelRequest++;
    this.following = false;
    this.pagingError = undefined; this.pagingErrorDismissed = false;
    this.newerPagingError = undefined; this.newerErrorDismissed = false; this.missing.clear();
    this.patch({...historyState(older), messages: mergeMessages(historyState(older).messages, later.messages), selectedChannelID: channel,
      submission: this.messageSubmission(channel), newerCount: 0, error: undefined, messageChange: this.messageChange("jump")});
    return true;
  }

  /** The messages up to a sequence and those after it, read together. */
  private async readAround(channel: string, sequence: number): Promise<{older: MessagePage; later: MessagePage}> {
    const newer = new URLSearchParams({channel_id: channel, after_sequence: String(sequence), limit: String(historyPageSize)});
    const [older, later] = await Promise.all([
      this.fetchHistory(channel, sequence, openOlderSize),
      this.transport.fetchJSON<MessagePage>(`/api/v1/messages?${newer}`)
    ]);
    if (!Array.isArray(later.messages) || later.messages.some(m => m.channel_id !== channel || m.accepted_sequence <= sequence)) throw new Error("The room returned an invalid newer page.");
    return {older, later};
  }

  private acceptAroundHead(channel: string, sequence: number, later: MessagePage, headBeforeRead: number): void {
    const pageHead = Math.max(sequence, ...later.messages.map(m => m.accepted_sequence));
    if (later.has_more) this.channelHeads.set(channel, Math.max(this.channelHeads.get(channel) ?? 0, pageHead + 1));
    else this.acceptPageHead(channel, pageHead, headBeforeRead);
  }

  /** Where the reader is, for a refresh that keeps the place. */
  setViewAnchor(source: () => string | undefined): void { this.viewAnchor = source; }
  private viewAnchor: () => string | undefined = () => undefined;
  /** How the page commits a state change: synchronously when the page supplies `flushSync`, so a label or a page is on the screen before the next task. */
  setViewCommit(commit: (apply: () => void) => void): void { this.viewCommit = commit; }
  private viewCommit: (apply: () => void) => void = apply => apply();
  /** Resolves when the page may add a history page: not while the person's own gesture keeps the list from setting the scroll. */
  setViewSettled(settled: () => Promise<void>): void { this.viewSettled = settled; }
  private viewSettled: () => Promise<void> = () => Promise.resolve();

  async loadThrough(messageID: string, stillCurrent?: () => boolean): Promise<boolean> {
    // Bound to the channel open now: a channel switch while a page loads
    // stops the search instead of paging the newly opened channel.
    const channelID = this.state.selectedChannelID;
    let request = this.channelRequest;
    const current = stillCurrent ?? (() => true);
    const moved = () => this.state.selectedChannelID !== channelID || (!stillCurrent && this.channelRequest !== request) || !current();
    // A retained older window may also need to page forward to an unread target.
    const target = this.state.hasNewer && !this.state.messages.some(m=>m.id===messageID) ? await this.message(messageID) : undefined;
    if (target && target.channel_id !== channelID) return false;
    for (;;) {
      if (moved()) return false;
      if (stillCurrent && this.refreshRead) { await this.refreshRead; if (moved()) return false; request = this.channelRequest; }
      if (this.state.messages.some((message) => message.id === messageID)) return true;
      if (target && target.accepted_sequence > (this.state.messages.at(-1)?.accepted_sequence ?? 0) && this.state.hasNewer) {
        const after = this.state.messages.at(-1)?.accepted_sequence;
        await this.loadNewer();
        if (moved()) return false;
        if (this.state.messages.at(-1)?.accepted_sequence === after) return false;
        continue;
      }
      const olderReading = this.state.loadingOlder ? this.ownRead(this.olderRead) : undefined;
      if (olderReading) { await olderReading; continue; }
      const cursor = this.state.olderCursor;
      if (!this.state.hasMore || cursor === undefined) return false;
      await this.loadOlder(false, current);
      if (moved()) return false;
      if (stillCurrent && this.channelRequest !== request) { request = this.channelRequest; continue; }
      // No progress (a failed page): stop here.
      if (this.state.olderCursor === cursor) return this.state.messages.some((message) => message.id === messageID);
    }
  }

  loadOlder(automatic = false, stillCurrent: () => boolean = () => true): Promise<void> {
    const {selectedChannelID, olderCursor, loadingOlder, loadingNewer, hasMore} = this.state;
    // One direction at a time: the window limit trims the end opposite to the page added, so a read of the other direction started meanwhile would no longer abut it.
    if (!selectedChannelID || olderCursor === undefined || loadingOlder || loadingNewer || !hasMore || (automatic && this.pagingError)) return Promise.resolve();
    const request = this.channelRequest;
    this.following = false;
    // `Loading…` is on the screen before the request goes out, whatever started it.
    this.olderOwner = request;
    this.viewCommit(() => this.patch({}));
    const reading = this.readOlder(selectedChannelID, olderCursor, request, stillCurrent);
    const own = this.olderRead = {request, promise: reading};
    void reading.finally(() => { if (this.olderRead === own) this.olderRead = undefined; });
    return reading;
  }

  private async readOlder(selectedChannelID: string, olderCursor: number, request: number, stillCurrent: () => boolean): Promise<void> {
    try {
      const page = await this.fetchHistory(selectedChannelID, olderCursor);
      await this.viewSettled();
      if (request !== this.channelRequest || this.state.selectedChannelID !== selectedChannelID || this.stopped) return;
      if (!stillCurrent()) { this.olderOwner = undefined; this.patch({}); return; }
      this.pagingError = undefined;
      this.pagingErrorDismissed = false;
      // The add is one synchronous commit, in the task that saw the list able to write.
      this.olderOwner = undefined;
      this.viewCommit(() => this.patch({...historyState(page), messages: mergeMessages(this.state.messages, page.messages), messageChange: this.messageChange("older")}));
    } catch (error) {
      if (request !== this.channelRequest || this.state.selectedChannelID !== selectedChannelID || this.stopped) return;
      if (!stillCurrent()) { this.olderOwner = undefined; this.patch({}); return; }
      this.pagingError = describeError(error);
      this.pagingErrorDismissed = false;
      this.olderOwner = undefined;
      this.patch({});
    }
  }

  /** The next forward page is returned oldest first by the unchanged messages route. */
  loadNewer(automatic = false): Promise<void> {
    const reading0 = this.ownRead(this.newerRead);
    if (reading0) return reading0;
    const {selectedChannelID: channel, messages, hasNewer, loadingOlder} = this.state;
    const after = messages.at(-1)?.accepted_sequence;
    if (!channel || after === undefined || !hasNewer || loadingOlder || automatic && this.newerPagingError) return Promise.resolve();
    if (this.latestRetryChannel === channel) {
      const retrying = this.jumpToLatest(true);
      const own = this.newerRead = {request: this.channelRequest, promise: retrying};
      void retrying.finally(() => { if (this.newerRead === own) this.newerRead = undefined; });
      return retrying;
    }
    const request = this.channelRequest;
    const headBeforeRead = this.channelHeads.get(channel) ?? 0;
    this.newerOwner = request;
    this.viewCommit(() => this.patch({}));
    const reading = (async () => {
      try {
        const query = new URLSearchParams({channel_id:channel, after_sequence:String(after), limit:String(historyPageSize)});
        const page = await this.transport.fetchJSON<MessagePage>(`/api/v1/messages?${query}`);
        await this.viewSettled();
        if (request !== this.channelRequest || this.stopped) return;
        if (!Array.isArray(page.messages) || page.messages.some(m => m.channel_id !== channel || m.accepted_sequence <= after)) throw new Error("The room returned an invalid newer page.");
        this.newerPagingError = undefined; this.newerErrorDismissed = false;
        const pageHead = Math.max(after,...page.messages.map(m=>m.accepted_sequence));
        // has_more proves a later message exists even if its stream event has not arrived yet.
        if (page.has_more) this.channelHeads.set(channel, Math.max(this.channelHeads.get(channel) ?? 0, pageHead+1));
        else this.acceptPageHead(channel, pageHead, headBeforeRead);
        const combined = mergeMessages(this.state.messages, page.messages);
        if (this.newerOwner === request) this.newerOwner = undefined;
        this.viewCommit(() => this.patch({messages:combined, messageChange:this.messageChange("newer")}));
      } catch (error) {
        if (request !== this.channelRequest || this.stopped) return;
        this.newerPagingError = describeError(error); this.newerErrorDismissed = false;
        if (this.newerOwner === request) this.newerOwner = undefined;
        this.patch({});
      }
    })();
    const own = this.newerRead = {request, promise: reading};
    void reading.finally(() => { if (this.newerRead === own) this.newerRead = undefined; });
    return reading;
  }

  private acceptPageHead(channel: string, pageHead: number, headBeforeRead: number): void {
    const current = this.channelHeads.get(channel) ?? 0;
    this.channelHeads.set(channel, Math.max(pageHead, current > headBeforeRead ? current : 0));
    // A head the room's own page settles below a message we only announced: that message is not there.
    const head = this.channelHeads.get(channel) ?? 0;
    if (channel === this.state.selectedChannelID) for (const sequence of [...this.missing.keys()]) if (sequence > head) this.missing.delete(sequence);
  }

  private acceptLatestPage(channel: string, page: MessagePage, headBeforeRead: number, reason: "channel"|"latest"): void {
    this.acceptPageHead(channel, Math.max(0,...page.messages.map(m=>m.accepted_sequence)), headBeforeRead);
    // Keep arrivals already shown while this latest-page read was in flight.
    const concurrent = this.state.messages.filter(m=>m.accepted_sequence > headBeforeRead);
    this.patch({...historyState(page), messages:mergeMessages(page.messages,concurrent),
      messageChange:this.messageChange(reason)});
  }

  // The Jump whose window follows the latest: its own request, the channel, and what the window held at its first publication.
  private jumpFollowing?: {request: number; channel: string};
  private windowEnd(): number { return this.state.messages.at(-1)?.accepted_sequence ?? 0; }

  /** `retry`: the person's Retry after a failed Jump read, shown on the newer pager; otherwise the Jump itself. */
  async jumpToLatest(retry = false): Promise<void> {
    const channel = this.state.selectedChannelID;
    if (!channel) return;
    let request = ++this.channelRequest;
    const headBeforeRead = this.channelHeads.get(channel) ?? 0;
    this.following = true;
    if (retry) this.newerOwner = request; else this.olderOwner = request;
    this.patch({});
    let following: {request: number; channel: string} | undefined;
    // A publication that replaces the window supersedes every read started against the window it replaced (an older or forward page the
    // person asked for meanwhile would no longer abut it): each publication of this Jump takes a new request, and the Jump keeps what it
    // owns itself.
    const takeRequest = () => {
      const previous = request;
      request = ++this.channelRequest;
      if (following) following.request = request;
      if (retry && this.newerOwner === previous) this.newerOwner = request;
      if (retry && this.newerRead?.request === previous) this.newerRead.request = request;
    };
    try {
      const page = await this.fetchHistory(channel, this.firstPageBound());
      if (request !== this.channelRequest || this.stopped) return;
      this.newerPagingError = undefined; this.pagingError = undefined; this.latestRetry = undefined;
      if (this.olderOwner === request) this.olderOwner = undefined;
      this.acceptLatestPage(channel, page, headBeforeRead, "latest");
      // Messages the room accepted while this read was in flight lie beyond the page: read the latest page again, as the room now knows it,
      // until the window reaches the channel's head, so the view ends at the newest message. A failed read stays visible as the
      // newer-page error with the count intact.
      // From the first publication on the window follows the latest: a message of this channel read meanwhile appends as a live arrival
      //  and the next page's merge keeps it, so a steady stream needs at most one further read.
      following = this.jumpFollowing = {request, channel};
      try {
        for (let end = this.windowEnd(); !this.stopped && request === this.channelRequest && this.state.hasNewer;) {
          const head = this.channelHeads.get(channel) ?? 0;
          const again = await this.fetchHistory(channel, this.firstPageBound());
          if (request !== this.channelRequest || this.stopped) return;
          takeRequest();
          this.acceptLatestPage(channel, again, head, "latest");
          const next = this.windowEnd();
          if (next === end) break;
          end = next;
        }
      } finally { if (this.jumpFollowing === following) this.jumpFollowing = undefined; }
      if (retry && request === this.channelRequest && !this.stopped) { if (this.newerOwner === request) this.newerOwner = undefined; this.patch({}); }
    } catch (error) {
      if (request !== this.channelRequest || this.stopped) return;
      // The window keeps every message it shows; what it lacks stays in `missing`, so the pager, the count and Retry follow from it.
      this.latestRetry = {channel, request};
      this.newerPagingError = describeError(error); this.newerErrorDismissed = false;
      if (this.olderOwner === request) this.olderOwner = undefined;
      if (this.newerOwner === request) this.newerOwner = undefined;
      this.patch({});
    }
  }

  async submitMessage(request: MessageCreateRequest, files: File[] = []): Promise<MessageAdmissionResponse> {
    if (this.pendingMessages.has(request.channel_id)) throw new OwnWording(words("state.resolveMessage"));
    // Files are immutable browser blobs. Retain this exact ordered snapshot,
    // not the editable draft, for every uncertain response's exact-key retry.
    const pending = {request: structuredClone(request), files: [...files], idempotencyKey: newRequestKey(), state: "sending" as const};
    this.pendingMessages.set(request.channel_id, pending);
    return await this.performMessageSubmission(pending);
  }

  async retryUncertainMessage(channelID = this.state.selectedChannelID): Promise<MessageAdmissionResponse> {
    const pending = this.pendingMessages.get(channelID ?? "");
    if (!pending || pending.state !== "uncertain") {
      throw new OwnWording(words("state.noMessageRetry"));
    }
    return await this.performMessageSubmission(pending);
  }

  discardUncertainMessage(): void {
    if (this.state.submission?.state !== "uncertain") return;
    this.pendingMessages.delete(this.state.selectedChannelID ?? "");
    this.patch({submission: undefined});
  }

  async setBYOCPause(memberID:string, paused:boolean):Promise<import("./types").WorkerCommand> {
    return this.workers.submit(memberID,paused?"pause":"resume",{},newRequestKey());
  }

  private refreshWorkerMember(memberID: string): Promise<void> {
    const generation = this.generation;
    const held = this.workerMemberReads.get(memberID);
    if (held?.promise && held.generation === generation) {
      held.dirty = true;
      return held.promise;
    }
    const reading: {generation: number; dirty: boolean; retired: boolean; promise?: Promise<void>} = {generation, dirty: false, retired: false};
    this.workerMemberReads.set(memberID, reading);
    reading.promise = (async () => {
      do {
        reading.dirty = false;
        reading.retired = false;
        try {
          const member = await this.transport.fetchJSON<Member>(`/api/v1/members/${encodeURIComponent(memberID)}`);
          if (this.stopped || generation !== this.generation) return;
          // A live update newer than this read has the member's state, so a member the roster lists needs nothing more; a new one
          // joins the roster below, with the live state it already has left as it is.
          const listed = this.state.snapshot?.members.some(item => item.id === memberID) ?? false;
          if (reading.retired && listed) continue;
          if (!validLiveMember(member) || member.id !== memberID) throw new Error("The room sent an invalid member update.");
          if (reading.retired) {
            const snapshot = this.state.snapshot;
            if (snapshot) this.patch({snapshot: {...snapshot, members: [...snapshot.members, member]}});
            continue;
          }
          this.applyMember(member);
          this.readSucceeded(`member:${memberID}`);
        } catch (error) {
          if (!this.stopped && generation === this.generation) this.readFailed(`member:${memberID}`, error, () => this.refreshWorkerMember(memberID));
        }
      } while (reading.dirty && !this.stopped && generation === this.generation);
    })().finally(() => {
      if (this.workerMemberReads.get(memberID) === reading) this.workerMemberReads.delete(memberID);
    });
    return reading.promise;
  }

  /**
   * Creates a channel and then, when given, sets its first instruction
   * in the same user action. The core creates
   * channels without instructions, so this is two requests; a failed second
   * one leaves the channel without an instruction and says so.
   */
  async createChannel(body: {name: string; description?: string}, instruction = "", opened?: (channelID: string) => void): Promise<void> {
    if (this.pendingChannelCreation) throw new OwnWording(words("state.resolveChannel"));
    const pending: {body: string; key: string; request: {name: string; description?: string}; instruction: string; opened?: (channelID: string) => void} = {body: JSON.stringify(body), key: newRequestKey(), request: structuredClone(body), instruction};
    this.pendingChannelCreation = pending;
    pending.opened = opened;
    await this.performChannelCreation(pending);
  }
  async retryChannelCreation(opened?: (channelID: string) => void): Promise<void> {
    const pending = this.pendingChannelCreation;
    if (!pending || this.state.channelCreation?.state !== "uncertain") throw new OwnWording(words("state.noChannelRetry"));
    pending.opened = opened ?? pending.opened;
    await this.performChannelCreation(pending);
  }
  private async performChannelCreation(pending: {body: string; key: string; request: {name: string; description?: string}; instruction: string; opened?: (channelID: string) => void}): Promise<void> {
    this.patch({channelCreation: {...pending.request, state: "sending", message: words("state.creatingChannel")}});
    let channel: Channel;
    try {
      channel = await this.transport.fetchJSON<Channel>("/api/v1/channels", {method: "POST",
        headers: {"Content-Type": "application/json", "Idempotency-Key": pending.key}, body: pending.body});
    } catch (error) {
      if (error instanceof TransportResponseLostError) {
        this.patch({channelCreation: {...pending.request, state: "uncertain", message: words("state.channelMayExist")}});
      } else {
        this.pendingChannelCreation = undefined;
        this.patch({channelCreation: undefined});
      }
      void this.readSnapshotOnly(this.generation);
      throw error;
    }
    this.pendingChannelCreation = undefined;
    this.patch({channelCreation: undefined});
    this.applyChannel(channel);
    // The new channel opens as if chosen in the sidebar, before its instruction is saved.
    pending.opened?.(channel.id);
    if (pending.instruction.trim()) {
      try { await this.updateInstruction(channel.id, {expected_revision: 0, text: pending.instruction}); }
      catch (error) {
        throw new OwnWording(words("state.channelNoInstruction", {name: channel.name, reason: failureShown(error)}));
      }
    }
  }
  async updateChannel(channelID: string, body: {expected_revision: number; name: string; description: string}): Promise<void> { this.applyChannel(await this.roomMutation<Channel>(`/api/v1/channels/${encodeURIComponent(channelID)}`, "PATCH", body)); }
  async archiveChannel(channelID: string, body: {expected_revision: number}): Promise<void> { this.applyChannel(await this.roomMutation<Channel>(`/api/v1/channels/${encodeURIComponent(channelID)}:archive`, "POST", body)); }
  async deleteChannel(channelID: string, body: {expected_revision: number}): Promise<void> {
    await this.roomMutation(`/api/v1/channels/${encodeURIComponent(channelID)}:delete`, "POST", body);
    this.channelHeads.delete(channelID);
    const snapshot = this.state.snapshot;
    if (!snapshot) return;
    const next = {...snapshot, channels: snapshot.channels.filter(item => item.id !== channelID), cohorts: snapshot.cohorts.filter(item => item.channel_id !== channelID),
      instructions: snapshot.instructions.filter(item => item.channel_id !== channelID)};
    this.patch({snapshot: next});
    await this.leaveRemovedChannel(next);
  }
  async updateCohort(channelID: string, body: {expected_revision: number; member_ids: string[]}): Promise<void> {
    const result = await this.roomMutation<{channel: Channel; member_ids: string[]}>(`/api/v1/channels/${encodeURIComponent(channelID)}/cohort`, "PUT", body);
    // The cohort belongs to the channel revision it came with: a response older than what the page holds changes neither.
    if (!this.applyChannel(result.channel)) return;
    const snapshot = this.state.snapshot;
    if (snapshot && Array.isArray(result.member_ids)) this.patch({snapshot: {...snapshot, cohorts: [...snapshot.cohorts.filter(item => item.channel_id !== channelID), {channel_id: channelID, member_ids: result.member_ids}]}});
  }
  async channelInstruction(channelID: string): Promise<import("./types").Instruction> {
    let value: import("./types").Instruction;
    try {value = await this.transport.fetchJSON<import("./types").Instruction>(`/api/v1/channels/${encodeURIComponent(channelID)}/instructions`);}
    catch (error) {
      if (!(error instanceof HTTPError) || error.status !== 404 || !this.state.snapshot?.channels.some(channel => channel.id === channelID)) throw error;
      // only a known channel's missing instruction means never set.
      value = {channel_id:channelID,text:"",revision:0,author_role:"",updated_at:""};
    }
    const prior = this.state.snapshot?.instructions.find(item => item.channel_id === channelID);
    if (prior && prior.revision > value.revision) return prior;
    if (this.state.snapshot) this.patch({snapshot:{...this.state.snapshot,instructions:[...this.state.snapshot.instructions.filter(item => item.channel_id !== channelID),value]}});
    return value;
  }
  async updateInstruction(channelID: string, body: {expected_revision: number; text: string}): Promise<void> {
    const value = await this.roomMutation<import("./types").Instruction>(`/api/v1/channels/${encodeURIComponent(channelID)}/instructions`, "PUT", body);
    const snapshot = this.state.snapshot;
    // A response older than the instruction the page already holds does not roll it back.
    const held = snapshot?.instructions.find(item => item.channel_id === channelID);
    if (held && value && typeof value === "object" && held.revision > value.revision) return;
    if (snapshot && value && typeof value === "object") this.patch({snapshot: {...snapshot, instructions: [...snapshot.instructions.filter(item => item.channel_id !== channelID), value]}});
  }
  async updateMember(memberID: string, body: {expected_revision: number; display_name?: string; description?: string; avatar_seed?: string; avatar_family?: string}): Promise<void> { this.applyMember(await this.roomMutation<Member>(`/api/v1/members/${encodeURIComponent(memberID)}`, "PATCH", body)); }
  async retryMemberLimit(memberID: string): Promise<void> {
    await this.transport.fetchJSON(`/api/v1/members/${encodeURIComponent(memberID)}/limit-retry`, {method: "POST", decodeJSON: () => undefined});
  }

  async dismissMember(memberID: string, body: DismissBody): Promise<void> { await this.roomMutation(`/api/v1/members/${encodeURIComponent(memberID)}:dismiss`, "POST", body); }
  workerConversation(memberID: string, query: {before?: string; after?: string}, signal?: AbortSignal): Promise<import("./types").ConversationPage> {
    const params = new URLSearchParams(query);
    return this.transport.fetchJSON(`/api/v1/workers/${encodeURIComponent(memberID)}/conversation${params.size ? `?${params}` : ""}`, {signal});
  }

  async workerAppCommands(memberID: string, signal: AbortSignal): Promise<import("./types").WorkerAppCommand[]> {
    const result = await this.transport.fetchJSON<{commands: import("./types").WorkerAppCommand[]}>(`/api/v1/workers/${encodeURIComponent(memberID)}/app-commands`, {signal});
    return result.commands;
  }

  sendWorkerConversation(memberID: string, text: string, key: string): Promise<import("./types").WorkerConversationSend> {
    return this.transport.fetchJSON(`/api/v1/workers/${encodeURIComponent(memberID)}/conversation:send`, {
      method: "POST",
      headers: {"Content-Type": "application/json", "Idempotency-Key": key},
      body: JSON.stringify({text}),
    });
  }

  async dismissal(memberID: string): Promise<Dismissal> { return this.transport.fetchJSON<Dismissal>(`/api/v1/members/${encodeURIComponent(memberID)}/dismissal`); }
  async updateMemberProfile(memberID: string, body: {expected_revision: number; profile: "worker" | "coordinator"}): Promise<Member> { const member = await this.roomMutation<Member>(`/api/v1/members/${encodeURIComponent(memberID)}/profile`, "PUT", body); this.applyMember(member); return member; }

  /**
   * A write returns the changed resource, which the caller applies; nothing else is read. A refused write reads the
   * snapshot once, so the person sees the revision that won.
   */
  private async roomMutation<T = unknown>(path: string, method: string, body?: unknown, idempotencyKey?: string): Promise<T> {
    try { return await this.transport.fetchJSON<T>(path, {method, headers: {...(body === undefined ? {} : {"Content-Type": "application/json"}), ...(idempotencyKey ? {"Idempotency-Key": idempotencyKey} : {})}, ...(body === undefined ? {} : {body: JSON.stringify(body)})}); }
    catch (error) { await this.readSnapshotOnly(this.generation); throw error; }
  }

  /** A channel as a write returned it joins the snapshot unless the snapshot already holds a newer revision. */
  private applyChannel(channel: Channel): boolean {
    const snapshot = this.state.snapshot;
    if (!snapshot || typeof channel !== "object" || channel === null) return false;
    const known = snapshot.channels.find(item => item.id === channel.id);
    if (known && known.revision > channel.revision) return false;
    this.patch({snapshot: {...snapshot, channels: known ? snapshot.channels.map(item => item.id === channel.id ? channel : item) : [...snapshot.channels, channel]}});
    return true;
  }

  /** A member as a read or write returned it replaces the held one in the snapshot and the live view. */
  private applyMember(member: Member): void {
    const snapshot = this.state.snapshot;
    // A write response or read older than what the page already holds does not roll the member back.
    const known = snapshot?.members.find(item => item.id === member.id);
    if (known && known.revision > member.revision) return;
    this.patch({
      ...(this.state.live ? {live: replaceLiveMember(this.state.live, member)} : {}),
      ...(snapshot ? {snapshot: {...snapshot, members: snapshot.members.some(item => item.id === member.id) ? snapshot.members.map(item => item.id === member.id ? member : item) : [...snapshot.members, member]}} : {})
    });
  }

  /** The open channel is gone from the snapshot: open the one the room offers instead. */
  private async leaveRemovedChannel(snapshot: RoomSnapshot): Promise<void> {
    const selected = this.state.selectedChannelID;
    if (!selected || activeChannels(snapshot).some(channel => channel.id === selected)) return;
    const next = initialChannel(snapshot, selected);
    if (next && next !== selected) await this.selectChannel(next);
  }

  /**
   * Re-reads the room and reopens the stream. "refresh" re-reads after a
   * change (an event, or this view's own action) and leaves the shown
   * connection as it is: a refresh is not a reconnect. A loss stays visible
   * until a stream opens.
   */
  private resynchronize(connection: ConnectionState | "refresh", reason: "live" | "resync" = "resync", reconnect = false): Promise<void> {
    const token = this.refreshOut = ++this.refreshTokens;
    const reading = this.readSynchronization(connection, reason, reconnect);
    this.refreshRead = reading;
    void reading.finally(() => {
      if (this.refreshRead === reading) this.refreshRead = undefined;
      if (this.refreshOut !== token) return; // abandoned by a refresh that started later
      this.refreshOut = 0;
      // the refresh's answer asks the same start decision as every other trigger, after the collection time (not while the room can't be reached: the next refresh does).
      if (this.state.connection !== "lost" && this.owed.size() > 0) this.decideOwed();
      // the current refresh owns the held events of a recovery, whichever refresh began it: its answer releases them.
      this.finishRecovery();
    });
    return reading;
  }

  private async readSynchronization(connection: ConnectionState | "refresh", reason: "live" | "resync", reconnect: boolean): Promise<void> {
    if (this.retryTimer !== undefined) {
      this.transport.cancelLater(this.retryTimer);
      this.retryTimer = undefined;
    }
    if (this.refetchTimer !== undefined) {
      this.transport.cancelLater(this.refetchTimer);
      this.refetchTimer = undefined;
    }
    // The fresh history carries current read state; the reopened stream
    // replays any later change.
    // the generation of every owed entry when this refresh starts; it settles only entries whose generation hasn't moved.
    const owedAtStart = this.owed.refreshStart();
    this.refreshGeneration = this.owed.generationNow();
    // A refresh while connected keeps the open stream: it re-reads the room
    // beside it, and events arriving meanwhile schedule another refresh.
    // Closing and reopening a healthy stream on every change exposed
    // forwarded connections (SSH, VS Code Remote) to avoidable reconnect
    // failures.
    const keepStream = connection === "refresh" && this.source !== undefined && this.state.connection === "connected";
    const generation = keepStream ? this.generation : ++this.generation;
    if (!keepStream) {
      this.source?.close();
      this.source = undefined;
    }
    const refresh = ++this.refreshRequest;
    const rosterBefore = new Set(this.state.snapshot?.members.map(member => member.id));
    const priorHead = Math.max(this.state.messageFeedHead ?? 0, this.state.messages.at(-1)?.accepted_sequence ?? 0);
    const stale = () => generation !== this.generation || refresh !== this.refreshRequest || this.stopped;
    const channelRequest = ++this.channelRequest;
    this.patch({});
    if (connection !== "refresh") this.patch({connection, error: undefined});
    try {
      const snapshot = await this.transport.fetchJSON<RoomSnapshot>("/api/v1/snapshot");
      if (!validLiveSnapshot(snapshot.live) || !Array.isArray(snapshot.members) || !snapshot.members.every(validLiveMember)) throw new Error("The room snapshot uses an unsupported member contract.");
      if (stale()) return;
      this.roomInstructions.accept(snapshot.room_instructions);
      snapshot.room_instructions = this.roomInstructions.current().value!;
      // The first open starts where the person left off when that channel is still active.
      const remembered = this.state.selectedChannelID === undefined && snapshot.caller.member_id ? this.startChannel?.(snapshot.caller.member_id) : undefined;
      const selectedChannelID = initialChannel(snapshot, this.state.selectedChannelID ?? (remembered !== undefined && activeChannels(snapshot).some(channel => channel.id === remembered) ? remembered : undefined));
      // A refresh keeps the reader's window, not the history: the latest page when the window reaches the latest message,
      // else the messages around the one at the top of the viewport.
      const windowed = selectedChannelID === this.state.selectedChannelID && this.state.messages.length > 0;
      const preserveWindow = windowed && this.state.hasNewer;
      let page: MessagePage = {messages: [], has_more: false};
      let aroundRead = false;
      // The messages this refresh actually read: only these carry current ticks, reactions and question cards (a retained older row isn't one).
      let fresh = new Set<string>();
      if (selectedChannelID) {
        const headBeforeRead = this.channelHeads.get(selectedChannelID) ?? 0;
        const anchorID = preserveWindow ? (this.viewAnchor() ?? this.state.messages[0].id) : undefined;
        const anchor = anchorID !== undefined && this.state.messages.some(m => m.id === anchorID) ? await this.message(anchorID) : undefined;
        if (stale()) return;
        if (channelRequest !== this.channelRequest) { void this.resynchronize("refresh"); return; }
        if (anchor && anchor.channel_id === selectedChannelID) {
          const {older, later} = await this.readAround(selectedChannelID, anchor.accepted_sequence);
          if (stale()) return;
        if (channelRequest !== this.channelRequest) { void this.resynchronize("refresh"); return; }
          this.acceptAroundHead(selectedChannelID, anchor.accepted_sequence, later, headBeforeRead);
          page = {messages: mergeMessages(older.messages, later.messages), has_more: older.has_more, next_at_or_before_sequence: older.next_at_or_before_sequence};
          fresh = new Set([...older.messages, ...later.messages].map((message) => message.id));
          aroundRead = true;
        } else {
          const latest = await this.fetchHistory(selectedChannelID, snapshot.through_sequence);
          if (stale()) return;
        if (channelRequest !== this.channelRequest) { void this.resynchronize("refresh"); return; }
          fresh = new Set(latest.messages.map((message) => message.id));
          const first = latest.messages[0]?.accepted_sequence;
          const last = this.state.messages.at(-1)?.accepted_sequence ?? 0;
          // The latest page joins a window that reaches it; with no overlap it replaces the window.
          if (windowed && !preserveWindow && first !== undefined && first <= last + 1) {
            page = {messages: mergeMessages(this.state.messages.filter(m => m.accepted_sequence < first), latest.messages), has_more: this.state.hasMore, next_at_or_before_sequence: this.state.olderCursor ?? null};
          } else page = latest;
        }
      }
      if (stale()) return;
      // One publication for everything this answer changes: the window, the settled entries and the notice.
      this.publishOnce(() => {
      if (channelRequest !== this.channelRequest) {
        // A user selection made while history was in flight owns the visible
        // channel. Restarting also invalidates that older selection request
        // and binds the latest choice to one fresh snapshot watermark.
        void this.resynchronize("refresh");
        return;
      }
      if (selectedChannelID && !aroundRead) this.channelHeads.set(selectedChannelID, Math.max((this.channelHeads.get(selectedChannelID)??0)>snapshot.through_sequence?this.channelHeads.get(selectedChannelID)!:0, ...page.messages.map(m => m.accepted_sequence)));
      this.presentedSeen.clear();
      if (this.unreadChannelActive) this.enterUnreadChannel(selectedChannelID ?? "");
      if (selectedChannelID !== this.state.selectedChannelID) { this.pagingError = undefined; this.pagingErrorDismissed = false; }
      const reset = keepStream ? this.pendingReset : undefined;
      // A replace never drops a message this tab holds for the open channel above the read's bound, the person's own sends included.
      const keepNewer = <T extends {messages: Message[]}>(history: T): T => {
        if (selectedChannelID !== this.state.selectedChannelID) return history;
        const newer = this.state.messages.filter(message => message.channel_id === selectedChannelID && message.accepted_sequence > snapshot.through_sequence);
        return newer.length > 0 ? {...history, messages: mergeMessages(newer, history.messages)} : history;
      };
      // A snapshot read beside the open stream may be older than a member that joined while it was in flight; one this read lacks is kept.
      // A member the roster already listed when the read began and the snapshot omits has left the active roster, and stays gone.
      if (keepStream && this.state.snapshot) {
        const missing = this.state.snapshot.members.filter(member => !rosterBefore.has(member.id) && !snapshot.members.some(item => item.id === member.id));
        if (missing.length > 0) snapshot.members = [...snapshot.members, ...missing];
      }
      if (reset) {
        // cursor_reset: the whole view is replaced in one patch, so nothing is blanked on the way.
        this.pendingReset = undefined;
        this.retry = 0; // the refresh a cursor_reset starts has answered
        this.durableCursor = Math.max(this.durableCursor, reset.cursor);
        this.patch({snapshot, live: reset.live, personalRefreshRevision:(this.state.personalRefreshRevision??0)+1, selectedChannelID, submission: this.messageSubmission(selectedChannelID), ...keepNewer(historyState(page)), messageChange: this.messageChange(reason)});
      } else if (keepStream) {
        // The open stream owns the durable cursor and the live member state;
        // a snapshot read beside it may be older than what it delivered.
        // Read state the stream already advanced (a Seen write that
        // arrived while this history was in flight) only moves forward: the
        // stream will not repeat it.
        const shown = new Map(this.state.messages.map((message) => [message.id, message]));
        const history = historyState(page);
        // Messages this tab applied from the stream that are newer than this snapshot are not in its history; they stay.
        const newer = selectedChannelID === this.state.selectedChannelID
          ? this.state.messages.filter((message) => message.channel_id === selectedChannelID && message.accepted_sequence > snapshot.through_sequence) : [];
        const fromHistory = history.messages.map((message) => {
          const current = shown.get(message.id);
          return current ? {...message, mentions: message.mentions?.length ? message.mentions : current.mentions,
            read_state: mergeReadState(current.read_state, message.read_state), reactions: newerReactions(current.reactions, message.reactions)} : message;
        });
        const messages = newer.length > 0 ? mergeMessages(newer, fromHistory) : fromHistory;
        this.patch({snapshot, selectedChannelID, submission: this.messageSubmission(selectedChannelID), ...history, messages, messageChange: this.messageChange(reason),
          // A reconnect's For you / Mentions read follows the window: it must see the sequence this snapshot reached.
          ...(this.listsStale ? {personalRefreshRevision: (this.state.personalRefreshRevision ?? 0) + 1} : {})});
      } else {
        this.durableCursor = snapshot.through_sequence;
        this.patch({snapshot, live: snapshot.live, personalRefreshRevision:(this.state.personalRefreshRevision??0)+1, selectedChannelID, submission: this.messageSubmission(selectedChannelID), ...keepNewer(historyState(page)), messageChange: this.messageChange(reason)});
        this.openEvents(generation, snapshot.through_sequence);
      }
      // The history just read carries the current ticks, reactions and question card of every message it holds.
      for (const kind of [...this.staleReads.keys()]) if (/^question:/.test(kind) && fresh.has(kind.slice(kind.indexOf(":") + 1))) this.readSucceeded(kind);
      // an entry whose message the refresh read is settled. Every other entry stays and is read next.
      this.owed.refreshEnd(owedAtStart, fresh);
      // the answer of the refresh a reconnect starts asks again for every read whose last attempt failed.
      // The work belongs to the stream that is still the current one.
      if (this.reconnectOwed !== undefined && this.reconnectOwed === this.source) { this.reconnectOwed = undefined; this.retry = 0; this.owed.requeueFailed(this.clock()); this.retryOriginals(); this.reconnectCover = {stream: this.source, through: snapshot.through_sequence}; }
      this.syncNotice();
      this.scheduleUnreadRead();
      // Every authoritative refresh (a reconnect, cursor_reset, an explicit resync) moves both open lists once. A burst of live arrivals read as one
      // latest-page read has not seen every arrival, so it moves the Attachments list once; arrivals never move the Questions lists.
      const everything = this.listsStale || reason === "resync", burst = this.arrivalBurst; this.listsStale = false; this.arrivalBurst = false;
      if (everything || burst) this.patch({attachmentRevision: (this.state.attachmentRevision ?? 0) + 1, ...(everything ? {questionListRevision: (this.state.questionListRevision ?? 0) + 1} : {})});
      // The badge still follows a question put to the person that this read can see.
      if (!everything && this.state.messages.some(message => message.accepted_sequence > priorHead && message.question_batch?.answerer_member_id === snapshot.caller.member_id)) void this.refreshQuestionCount();
      });
    } catch (error) {
      if (stale()) return;
      console.warn("Teamup room synchronization failed:", error);
      if (keepStream) { this.recoverStream(generation); return; }
      this.reportLost();
      this.scheduleReconnect(generation, this.state.snapshot !== undefined);
    }
  }

  /**
   * Reads the newest page and, when keepFrom is given, further pages until the
   * history reaches back to that sequence (or ends). The result is one page
   * whose cursor continues below the oldest message read.
   */
  private async fetchHistoryThrough(channelID: string, atOrBefore: number, keepFrom: number | undefined): Promise<MessagePage> {
    let page = await this.fetchHistory(channelID, atOrBefore);
    const messages = [...page.messages];
    const oldest = () => Math.min(...messages.map((message) => message.accepted_sequence));
    while (keepFrom !== undefined && page.has_more && page.next_at_or_before_sequence != null &&
      messages.length > 0 && messages.length < messageWindowLimit && oldest() > keepFrom) {
      page = await this.fetchHistory(channelID, page.next_at_or_before_sequence);
      messages.push(...page.messages);
    }
    if (keepFrom === undefined) return {messages, has_more: page.has_more, next_at_or_before_sequence: page.next_at_or_before_sequence};
    // Keep exactly the range the reader had loaded; anything older stays
    // behind "Load older".
    const kept = messages.filter((message) => message.accepted_sequence >= keepFrom);
    if (kept.length === messages.length) return {messages, has_more: page.has_more, next_at_or_before_sequence: page.next_at_or_before_sequence};
    return {messages: kept, has_more: true, next_at_or_before_sequence: keepFrom - 1};
  }

  /**
   * One page of message search (the history q filter), newest page first by
   * at_or_before_sequence; a first page starts at the room's watermark, as
   * history does. Every page repeats the query and scope.
   */
  async searchMessages(input: {q: string; channelID?: string; before?: number; limit?: number}): Promise<MessagePage> {
    const before = input.before ?? this.firstPageBound();
    const query = new URLSearchParams({q: input.q, at_or_before_sequence: String(before), limit: String(input.limit ?? 20)});
    if (input.channelID) query.set("channel_id", input.channelID);
    const page = await this.transport.fetchJSON<MessagePage>(`/api/v1/messages?${query}`);
    return Array.isArray(page?.messages) ? {...page, messages: this.noteRead(page.messages)} : page;
  }

  /** A first page reads up to the newest message the page has applied, so a message it already shows can be found. */
  private firstPageBound(): number {
    const snapshot = this.state.snapshot;
    return snapshot ? readBound(snapshot, this.state.messageFeedHead) : 0;
  }

  /** One globally paged union: sent by, addressed to, or directly replying to this member. */
  async involvingMessages(memberID: string, before = this.firstPageBound()): Promise<MessagePage> {
    const query = new URLSearchParams({involving_member_id: memberID, at_or_before_sequence: String(before), limit: "20"});
    const page = await this.transport.fetchJSON<MessagePage>(`/api/v1/messages?${query}`);
    return Array.isArray(page?.messages) ? {...page, messages: this.noteRead(page.messages)} : page;
  }

  async mentionedMessages(memberID: string, before = this.firstPageBound()): Promise<MessagePage> {
    const query = new URLSearchParams({mentions_member_id: memberID, at_or_before_sequence: String(before), limit: "20"});
    const page = await this.transport.fetchJSON<MessagePage>(`/api/v1/messages?${query}`);
    return Array.isArray(page?.messages) ? {...page, messages: this.noteRead(page.messages)} : page;
  }

  acceptBookmarkMessages(messages: Message[]): void { this.noteRead(messages); }

  async readBookmarks(memberID: string, before?: string): Promise<BookmarkPage> {
    const query = new URLSearchParams({limit: "20"});
    if (before !== undefined) query.set("before", before);
    const page = await this.transport.fetchJSON<BookmarkPage>(`${bookmarkPath(memberID)}?${query}`);
    if (!Array.isArray(page?.bookmarks) || (page.next_before !== null && !page.next_before)) throw new SyntaxError();
    return page;
  }

  async member(memberID:string):Promise<Member>{return this.transport.fetchJSON<Member>(`/api/v1/members/${encodeURIComponent(memberID)}`);}

  async listAttachments(order: "size" | "newest", channelID?: string, cursor?: string, limit = 50, q = "", offset?: number): Promise<AttachmentPage> {
    const query = new URLSearchParams({order, limit: String(limit)});
    if (channelID) query.set("channel_id", channelID);
    if (q) query.set("q", q);
    if (cursor) query.set("cursor", cursor);
    if (offset !== undefined) query.set("offset", String(offset));
    return await this.transport.fetchJSON<AttachmentPage>(`/api/v1/attachments?${query}`);
  }

  async removeAttachment(id: string): Promise<void> {
    await this.transport.fetchJSON(`/api/v1/attachments/${encodeURIComponent(id)}`, {method: "DELETE"});
    this.patch({messages: this.state.messages.map((message) => ({...message, attachments: message.attachments?.map((item) => item.id === id ? {...item, removed: true} : item)})),
      attachmentRevision: (this.state.attachmentRevision ?? 0) + 1});
  }

  private async fetchHistory(channelID: string, atOrBefore: number, limit = historyPageSize): Promise<MessagePage> {
    const query = new URLSearchParams({
      channel_id: channelID,
      at_or_before_sequence: String(atOrBefore),
      limit: String(limit)
    });
    return await this.transport.fetchJSON<MessagePage>(`/api/v1/messages?${query}`);
  }

  private async performMessageSubmission(pending: {request: MessageCreateRequest; files: File[]; idempotencyKey: string}): Promise<MessageAdmissionResponse> {
    const channelID = pending.request.channel_id;
    this.pendingMessages.set(channelID,{...pending,state:"sending"});
    this.patch(this.state.selectedChannelID === channelID ? {submission:this.messageSubmission(channelID),error:undefined} : {});
    let response: MessageAdmissionResponse;
    try {
      let body: string | FormData = JSON.stringify(pending.request);
      if (pending.files.length > 0) {
        const multipart = new FormData();
        multipart.append("message", new Blob([body], {type: "application/json"}));
        for (const file of pending.files) multipart.append("file", file, file.name);
        body = multipart;
      }
      response = await this.transport.fetchJSON<MessageAdmissionResponse>("/api/v1/messages", {
        method: "POST",
        headers: {...(pending.files.length ? {} : {"Content-Type": "application/json"}), "Idempotency-Key": pending.idempotencyKey},
        body,
        uploadProgress: (loaded, total) => {
          const current = this.pendingMessages.get(channelID);
          if (!current || current.idempotencyKey !== pending.idempotencyKey || current.state !== "sending") return;
          this.pendingMessages.set(channelID, {...current, progress: {loaded, total}});
          this.patch({submission: this.messageSubmission(this.state.selectedChannelID)});
        }
      });
      if (!response?.message || typeof response.message.id !== "string" || response.message.channel_id !== channelID) {
        throw new TransportResponseLostError(new Error("The room returned an invalid admission receipt."));
      }
    } catch (error) {
      if (error instanceof TransportResponseLostError) {
        this.pendingMessages.set(channelID,{...pending,state:"uncertain"});
        this.patch(this.state.selectedChannelID === channelID ? {submission:this.messageSubmission(channelID)} : {});
      } else {
        this.pendingMessages.delete(channelID);
        this.patch(this.state.selectedChannelID === channelID ? {submission:undefined} : {});
      }
      throw error;
    }
    // Admission is confirmed at this point. Follow-up presentation reads must
    // never turn that successful mutation into an apparently failed send.
    this.pendingMessages.delete(channelID);
    const outside = this.state.selectedChannelID === channelID && this.state.hasNewer && !this.state.messages.some(m => m.id === response.message.id);
    this.channelHeads.set(channelID, Math.max(this.channelHeads.get(channelID) ?? 0, response.message.accepted_sequence));
    if (this.state.selectedChannelID === channelID && !outside) this.following = true;
    const messages = this.state.selectedChannelID === channelID && !outside ? mergeMessages(this.state.messages,[response.message]) : this.state.messages;
    // The page now knows this message in any channel, and search covers every channel.
    this.patch({messages, submission:this.messageSubmission(this.state.selectedChannelID),
      messageFeedHead: Math.max(this.state.messageFeedHead ?? 0, response.message.accepted_sequence)});
    if (outside) await this.jumpToLatest();
    return response;
  }

  private messageSubmission(channelID?: string): RoomView["submission"] {
    const pending = this.pendingMessages.get(channelID ?? "");
    return pending ? {state:pending.state,progress:pending.progress,message:pending.state === "sending" ? words("state.sending") :
      words("state.mayHaveSent")} : undefined;
  }

  private openEvents(generation: number, cursor: number, resumed = false): void {
    const source = this.transport.events(`/api/v1/events?after_sequence=${encodeURIComponent(cursor)}`);
    this.source = source;
    let openReadStarted = !resumed;
    if (openReadStarted) void this.workers.refreshOpen();
    let opened = false;
    const current = () => generation === this.generation && !this.stopped && this.source === source;
    // A stream that is open is connected: a valid cursor in a quiet room gets headers and then nothing until a live
    // event, and no frame is owed first. Any event may be the first frame of a resumed stream.
    const requireSnapshotFirst = (_kind: string): boolean => true;

    source.onopen = () => {
      if (!current()) return;
      const refreshPersonal = resumed && !opened;
      const reconnected = resumed && !opened && this.state.connection === "lost";
      // A refused resumed stream must still use only the existing guarded probe.
      if (!opened) {
        // retry precisely the reads that failed, once for this stream opening.
        // Keep failed keys until their own success; a failed retry remains visible.
        const recoveringLoss = this.state.connection === "lost";
        // The reconnect refresh below reads the unread summary once.
        if (resumed && recoveringLoss) { this.holding = true; this.heldEvents = []; }
        // One retry per failed batch: the IDs of a batch share one closure. The reads of announced and changed messages aren't retried here:
        // the refresh this reopening starts reads the window, and decides which retained rows still owe a read.
        const failed = recoveringLoss ? [...new Set([...this.staleReads].map(([, retry]) => retry))] : [];
        const retryOpen = recoveringLoss && this.staleReads.has("worker:open");
        for (const retry of failed) void retry().catch(() => undefined);
        if (!openReadStarted) { openReadStarted = true; if (!retryOpen) void this.workers.refreshOpen(); }
      }
      opened = true;
      // a reconnect's opening starts a refresh; the delays reset when that refresh succeeds, not when the stream opens.
      if (!reconnected) this.retry = 0;
      this.patch({connection: "connected", error: undefined,...(refreshPersonal&&!reconnected?{personalRefreshRevision:(this.state.personalRefreshRevision??0)+1}:{})});
      void this.resendReadMarks();
      // Every reconnect is one window refresh, whatever the replay holds; what the stream replays meanwhile is absorbed by it.
      if (reconnected) { this.startRecoveryRefresh(generation, true, source); void this.configSettings.load(); }
    };
    source.addEventListener("connection.closed", (event) => {
      if (!current()) return;
      try {
        if (parseEvent<{reason?: unknown}>(event).reason === "replaced") this.block("replaced");
        else this.recoverStream(generation, "The room sent an unsupported close event.");
      } catch { this.recoverStream(generation, "The room sent an invalid close event."); }
    });
    source.addEventListener("live.snapshot", (event) => {
      if (!current() || !requireSnapshotFirst("live.snapshot")) return;
      try {
        const live = parseEvent<LiveSnapshot & {cursor_reset?: boolean; cursor?: number}>(event);
        if (!validLiveSnapshot(live)) throw new Error();
        opened = true;
        this.workers.refreshWatched();
        void this.workers.refreshHosts();
        if (live.cursor_reset === true) {
          // The room could not replay from this tab's cursor: the view is replaced as one step when the room has been re-read.
          if (!Number.isSafeInteger(live.cursor)) throw new Error();
          this.pendingReset = {live, cursor: live.cursor!};
          this.patch({connection: "connected", error: undefined});
          void this.resendReadMarks();
          // the reconnect and its reset are one refresh: a reconnect's refresh out on this stream takes the reset when it answers, and
          // one that has answered already covered a reset not beyond what it read.
          if (this.reconnectCover?.stream === source && live.cursor! <= this.reconnectCover.through) {
            this.pendingReset = undefined;
            this.durableCursor = Math.max(this.durableCursor, live.cursor!);
            this.patch({live});
          } else if (this.recoveryRefresh !== source) void this.resynchronize("refresh");
          return;
        }
        // a snapshot that starts no refresh makes the connection whole; a reconnect's refresh resets the delays when it answers.
        if (this.reconnectOwed !== source) this.retry = 0;
        this.patch({live, connection: "connected", error: undefined});
        void this.resendReadMarks();
      } catch {
        this.recoverStream(generation, "The room sent an invalid live snapshot.");
      }
    });
    source.addEventListener("live.member", (event) => {
      if (!current() || !requireSnapshotFirst("live.member") || !this.state.live) return;
      try {
        const member = parseEvent<LiveMember>(event);
        if (!validLiveMember(member)) throw new Error();
        const pending = this.workerMemberReads.get(member.id); if (pending) pending.retired = true;
        // A cursor_reset waiting for its snapshot read carries the live view it will install; what the stream delivers meanwhile goes into it too.
        if (this.pendingReset) this.pendingReset = {...this.pendingReset, live: replaceLiveMember(this.pendingReset.live, member)};
        this.patch({live: replaceLiveMember(this.state.live, member)});
      }
      catch { this.recoverStream(generation, "The room sent an invalid member update."); }
    });
    source.addEventListener("live.runtime", (event) => {
      if (!current() || !requireSnapshotFirst("live.runtime") || !this.state.live) return;
      try {
        const runtime = parseEvent<LiveSnapshot["runtime"]>(event);
        if (typeof runtime !== "object" || runtime === null || typeof runtime.state !== "string") throw new Error();
        this.patch({live: {...this.state.live, runtime}});
      }
      catch { this.recoverStream(generation, "The room sent an invalid runtime update."); }
    });
    source.addEventListener("durable.event", (event) => {
      if (!current() || !requireSnapshotFirst("durable.event")) return;
      const cursor = this.durableCursor;
      try {
        const document = parseEvent<DurableDocument>(event);
        if (!Number.isSafeInteger(document.sequence) || document.sequence < this.durableCursor) throw new Error();
        // The durable stream is at-least-once. An equal sequence is the last
        // event observed again and has no new invalidation to apply.
        if (document.sequence === this.durableCursor) return;
        this.durableCursor = document.sequence;
        if(document.event_type==="worker.state"||document.event_type==="worker.command") {
          if(document.resource_type!=="member"||typeof document.resource_id!=="string"||!document.resource_id || document.event_type==="worker.command"&&(typeof document.correlation_id!=="string"||!document.correlation_id))throw new Error();
          if(document.event_type==="worker.state")void this.refreshWorkerMember(document.resource_id);
          else this.workers.commandEvent(document.resource_id,document.correlation_id!);
          return;
        }
        if(document.event_type==="host.updated") {
          if(document.resource_type!=="host"||!document.resource_id?.startsWith("svc_"))throw new Error();
          void this.workers.refreshHosts();return;
        }
        const type = document.event_type ?? "", id = document.resource_id;
        if (type === "message.attachment_removed" || type === "channel.deleted") this.patch({attachmentRevision: (this.state.attachmentRevision ?? 0) + 1});
        if (type === "channel.deleted" && id) {
          this.channelHeads.delete(id);
          for (const listener of this.bookmarkEvents) listener(id);
        }
        // Service lifecycle and resource-register events are for plugin consumers: the room view has nothing to re-read.
        if (document.event_type !== undefined && serviceStateEvents.has(document.event_type)) return;
        if (document.event_type === "config.changed") { void this.configSettings.load(); return; }
        if (document.event_type === "room.instructions.updated") { void this.roomInstructions.load(); return; }
        if (type.startsWith("message.")) {
          if (document.sequence <= this.replayFloor) return;
          if (this.holding) { this.holdEvent(generation, document); return; }
          this.dispatchMessageEvent(generation, document);
        } else if (type.startsWith("member.") && document.resource_type === "member" && typeof id === "string" && id.length > 0) void this.refreshWorkerMember(id);
        else if (type.startsWith("channel.")) { this.scheduleSnapshotRefetch(generation); this.scheduleUnreadRead(); }
      } catch { this.durableCursor = cursor; this.recoverStream(generation, "The room sent an invalid durable event."); }
    });
    source.addEventListener("durable.cursor", (event) => {
      if (!current() || !requireSnapshotFirst("durable.cursor")) return;
      try {
        const document = parseEvent<{through_sequence: number}>(event);
        if (!Number.isSafeInteger(document.through_sequence) || document.through_sequence < this.durableCursor) throw new Error();
        this.durableCursor = document.through_sequence;
      } catch { this.recoverStream(generation, "The room sent an invalid durable cursor."); }
    });
    source.onmessage = () => {
      if (current()) this.recoverStream(generation, "The room sent an unsupported stream event.");
    };
    source.onerror = () => {
      if (current()) {
        // A resumed stream that never opened may be the room refusing this page, which an EventSource can't read.
        this.recoverStream(generation, undefined, resumed && !opened);
      }
    };
  }

  /** A message event, by what it names: an arrival is read and applied, a change is read when the message is shown. */
  private dispatchMessageEvent(generation: number, document: DurableDocument): void {
    const type = document.event_type ?? "", id = document.resource_id;
    // A new message names only itself: that message alone is read, and the rest of the room is not read again.
    if (type === "message.accepted") {
      if (document.resource_type === "message" && typeof id === "string" && id.length > 0) this.raiseOwed(id, "arrival");
      // An announcement that names no message cannot be applied alone: the window is read again rather than missing it.
      else this.scheduleAuthoritativeRefetch(generation);
      return;
    }
    // The per-message changes touch only what is shown.
    if (document.resource_type === "message" && typeof id === "string" && id.length > 0 &&
      ["message.reactions.updated", "message.read_state.updated", "message.mentions.updated", "message.question_batch.updated", "message.attachment_removed", "message.bookmark.updated"].includes(type)) {
      if (this.retainedMessageIDs().has(id)) this.raiseOwed(id, "change");
      if (type === "message.bookmark.updated") for (const listener of this.bookmarkEvents) listener();
      if (type === "message.question_batch.updated") this.scheduleQuestionCount(id);
      if (type === "message.read_state.updated") this.scheduleUnreadRead();
    }
  }

  private holdEvent(generation: number, document: DurableDocument): void {
    this.heldEvents.push({sequence: document.sequence, document});
    this.heldAt = Date.now();
    const announced = new Set(this.heldEvents.filter(event => event.document.event_type === "message.accepted").map(event => event.document.resource_id));
    if (announced.size > shownEventLimit && !this.recoveryRefresh) { this.startRecoveryRefresh(generation); return; }
    if (this.heldTimer === undefined && !this.recoveryRefresh) this.armHeldTimer(generation);
  }

  private armHeldTimer(generation: number): void {
    this.heldTimer = this.transport.later(() => {
      this.heldTimer = undefined;
      if (generation !== this.generation || this.stopped || this.recoveryRefresh) return;
      // Events were still arriving: wait for the replay to go quiet. Then a small replay is applied as it is.
      if (Date.now() - this.heldAt < heldQuietMilliseconds) { this.armHeldTimer(generation); return; }
      const held = this.heldEvents;
      this.heldEvents = []; this.holding = false;
      for (const event of held) this.dispatchMessageEvent(generation, event.document);
    }, heldQuietMilliseconds);
  }

  /** The replay is large: read the window once, then apply only the replayed events newer than that read. */
  private startRecoveryRefresh(generation: number, reconnect = false, stream: unknown = this.source): void {
    if (this.recoveryRefresh === stream) return;
    this.recoveryRefresh = stream;
    if (reconnect) this.listsStale = true;
    if (this.heldTimer !== undefined) { this.transport.cancelLater(this.heldTimer); this.heldTimer = undefined; }
    this.recoveryGeneration = generation;
    this.reconnectOwed = reconnect || this.reconnectOwed === stream ? stream : undefined;
    void this.resynchronize("refresh", "live", reconnect);
  }

  /** The current refresh answered: the events held while a recovery was out apply when newer than what it read. */
  private finishRecovery(): void {
    if (this.recoveryRefresh === undefined) return;
    const generation = this.recoveryGeneration;
    const through = this.state.snapshot?.through_sequence ?? 0, held = this.heldEvents;
    this.heldEvents = []; this.holding = false; this.recoveryRefresh = undefined; this.replayFloor = Math.max(this.replayFloor, through);
    if (generation !== this.generation || this.stopped) return;
    for (const event of held) if (event.sequence > through) this.dispatchMessageEvent(generation, event.document);
  }

  private recoverStream(generation: number, error?: string, probeFirst = false): void {
    if (generation !== this.generation || this.stopped) return;
    this.source?.close();

    this.source = undefined;
    this.pendingReset = undefined;
    this.reconnectOwed = undefined;
    if (error) console.warn("Teamup room stream:", error);
    this.reportLost();
    // Invalid frames are losses too: retain the last valid cursor and view.
    this.scheduleReconnect(generation, this.state.snapshot !== undefined, probeFirst);
  }

  private reportLost(): void {
    this.patch({connection: "lost", error: undefined});
  }

  private scheduleReconnect(generation: number, resume = false, probeFirst = false): void {
    if (this.retryTimer !== undefined || this.stopped) return;
    const delay = Math.min(250 * (2 ** this.retry++), reconnectMaximumMilliseconds);
    this.retryTimer = this.transport.later(() => {
      this.retryTimer = undefined;
      if (generation !== this.generation || this.stopped) return;
      if (resume && probeFirst) void this.resumeAfterGuardedRead(generation);
      else if (resume) this.openEvents(generation, this.durableCursor, true);
      else void this.resynchronize("lost");
    }, delay);
  }

  /**
   * one guarded read before the stream reopens from the same cursor. Only a refusal (409 teamup_updated,
   * 401 replaced) ends the tab, through the guarded transport; any other answer, or none, still reopens, so a problem with
   * this read can never stall reconnection.
   */
  private async resumeAfterGuardedRead(generation: number): Promise<void> {
    try { await this.transport.fetchJSON("/api/v1/room/instructions"); } catch { /* a refusal has already blocked the tab */ }
    if (generation === this.generation && !this.stopped) this.openEvents(generation, this.durableCursor, true);
  }

  private scheduleAuthoritativeRefetch(generation: number): void {
    if (this.refetchTimer !== undefined || this.stopped) return;
    this.refetchTimer = this.transport.later(() => {
      this.refetchTimer = undefined;
      // A durable event on the open stream: what it brings is a live change.
      if (generation === this.generation && !this.stopped) void this.resynchronize("refresh", "live");
    }, 50);
  }

  /** A question event: the badge is read again, and the Questions lists once if it can concern the person. */
  private scheduleQuestionCount(messageID: string): void {
    this.questionEventPending.add(messageID);
    if (this.questionCountTimer !== undefined || this.stopped) return;
    this.questionCountTimer = this.transport.later(() => {
      this.questionCountTimer = undefined;
      const me = this.state.snapshot?.caller.member_id;
      // A copy known to be put to someone else leaves the lists alone; an unknown message may be the person's.
      const concerns = [...this.questionEventPending].some(id => { const known = this.messageCopies.get(id); return !known || !known.question_batch || known.question_batch.answerer_member_id === me; });
      this.questionEventPending.clear();
      if (concerns) this.patch({questionListRevision: (this.state.questionListRevision ?? 0) + 1});
      void this.refreshQuestionCount();
    }, 100);
  }

  /** Channel changes re-read the snapshot (channels and members) only; the messages are not read again. */
  private scheduleSnapshotRefetch(generation: number): void {
    if (this.snapshotTimer !== undefined || this.stopped) return;
    this.snapshotTimer = this.transport.later(() => {
      this.snapshotTimer = undefined;
      if (generation === this.generation && !this.stopped) void this.readSnapshotOnly(generation);
    }, 50);
  }

  private async readSnapshotOnly(generation: number): Promise<void> {
    try {
      const snapshot = await this.transport.fetchJSON<RoomSnapshot>("/api/v1/snapshot");
      if (!validLiveSnapshot(snapshot.live) || !Array.isArray(snapshot.members) || !snapshot.members.every(validLiveMember)) throw new Error("The room snapshot uses an unsupported member contract.");
      if (generation !== this.generation || this.stopped) return;
      this.roomInstructions.accept(snapshot.room_instructions);
      snapshot.room_instructions = this.roomInstructions.current().value!;
      this.patch({snapshot});
      await this.leaveRemovedChannel(snapshot);
      this.readSucceeded("snapshot");
    } catch (error) {
      if (generation === this.generation && !this.stopped) this.readFailed("snapshot", error, () => this.readSnapshotOnly(generation));
    }
  }

  /** The time the page reasons with: the clock, never earlier than a collection timer that has fired. */
  private clock(): number { return Math.max(Date.now(), this.clockFloor); }

  /** an announcement or a change raises the ID's entry, then asks the start decision. */
  private raiseOwed(id: string, kind: "arrival" | "change"): void {
    const now = this.clock();
    this.syncVisibility();
    this.owed.raise(id, kind, now);
    this.syncNotice();
    this.decideOwed(now, true);
  }

  private syncVisibility(): void { this.owed.setHidden(this.hiddenTab()); }

  /**
   * the one start decision, a function of the ledger's current entries, the clock and whether a read or refresh is out. Every
   * trigger (an event, a collection timer, a read's answer, a refresh's answer, becoming visible) only calls it.
   *   1. a read or refresh is out: nothing (its answer asks again);
   *   2. more than 40 queued arrivals, or more than 40 queued changes, raised since the last refresh started: a refresh;
   *   3. the oldest queued arrival is or change past its collection time (100 ms): one read of every queued entry;
   *   4. otherwise, if anything is queued: one timer for the earliest time step 3 would hold.
   */
  private decideOwed(now = this.clock(), event = false): void {
    if (this.stopped || this.refreshOut > 0 || this.owed.readOut()) return;
    this.syncVisibility();
    // An event only arms the wake-up: the limit of 40 and the collection time are applied when it fires.
    if (event) { const wake = this.owed.wakeAt(owedCollectionMs, owedCollectionMs); if (wake !== undefined) this.armOwedTimer(wake, now); return; }
    // an entry the Retry made due at once is read before any refresh the collected events would start.
    const immediate = this.owed.hasImmediate();
    if (!immediate && this.owed.queued("arrival", this.refreshGeneration) > shownEventLimit) { this.arrivalBurst = true; void this.resynchronize("refresh", "live"); return; }
    if (!immediate && this.owed.queued("change", this.refreshGeneration) > shownEventLimit) { void this.resynchronize("refresh", "live"); return; }
    const arrival = this.owed.oldestQueued("arrival"), change = this.owed.oldestQueued("change");
    const readyAt = Math.min(arrival === undefined ? Infinity : arrival + owedCollectionMs, change === undefined ? Infinity : change + owedCollectionMs);
    if (readyAt === Infinity) return;
    if (readyAt > now && !immediate) { this.armOwedTimer(readyAt, now); return; }
    const ids = this.owed.startRead();
    if (!ids) return;
    // the notice follows the failed entries, so it clears when their read starts.
    this.syncNotice();
    this.retryOriginals();
    void this.readOwed(this.generation, ids);
  }

  private readonly originalsRetryListeners = new Set<() => void>();
  /** told when a ledger read starts or a reconnect's refresh answers, so quotes whose original failed to load ask for it again. */
  onOriginalsRetry(listener: () => void): () => void { this.originalsRetryListeners.add(listener); return () => { this.originalsRetryListeners.delete(listener); }; }
  private retryOriginals(): void { for (const listener of [...this.originalsRetryListeners]) listener(); }

  private armOwedTimer(at: number, now: number): void {
    if (this.owedTimer !== undefined) {
      if (this.owedTimerAt <= at) return;
      this.transport.cancelLater(this.owedTimer);
    }
    this.owedTimerAt = at;
    this.owedTimer = this.transport.later(() => {
      this.owedTimer = undefined;
      this.clockFloor = Math.max(this.clockFloor, at);
      this.decideOwed();
    }, Math.max(0, at - now));
  }

  /** the read that is out answered: every message in it is applied, then each entry settles by its generation. */
  private async readOwed(generation: number, ids: string[]): Promise<void> {
    const outcomes = await this.batchRead(ids);
    if (this.stopped) return;
    if (generation !== this.generation) { this.owed.finishRead(() => "released"); this.syncNotice(); this.decideOwed(); return; }
    this.publishOnce(() => {
      const live = outcomes.filter((outcome) => this.owed.get(outcome.id)?.state === "reading");
      this.applyArrivals(generation, live.filter((outcome) => this.owed.get(outcome.id)!.kind === "arrival"));
      this.applyChanges(live.filter((outcome) => this.owed.get(outcome.id)!.kind === "change"));
      const byID = new Map(outcomes.map((outcome) => [outcome.id, outcome]));
      this.owed.finishRead((id) => {
        const failed = byID.get(id)?.failed;
        return failed !== undefined && !(failed instanceof HTTPError && failed.status === 404) ? "failed" : "settled";
      });
      // What the answer left to read starts in the same update, so the notice doesn't flash on for a read that is retried at once.
      this.decideOwed();
      this.syncNotice();
    });
  }

  /** the notice shows while a read failed or a failed one is queued again, and never while the stream is lost. */
  private noticeWanted(): boolean { return this.state.connection !== "lost" && (this.staleReads.size > 0 || this.owed.noticeOn()); }

  private syncNotice(): void {
    const stale = this.noticeWanted();
    if (this.state.outOfDate !== stale && !(stale === false && this.state.outOfDate === undefined)) this.patch({outOfDate: stale});
  }

  /**
   * messages named by ID are read together. At most 100 go in one request; more go in requests sent at the same time. Each
   * outcome is a message, `gone` (the room has none readable) or `failed` (its request failed or answered something else).
   */
  private async batchRead(ids: string[]): Promise<Array<{id: string; message?: Message; gone?: true; failed?: unknown}>> {
    const unique = [...new Set(ids)];
    const chunks: string[][] = [];
    for (let at = 0; at < unique.length; at += 100) chunks.push(unique.slice(at, at + 100));
    const parts = await Promise.all(chunks.map(async (chunk) => {
      try {
        const answer = await this.transport.fetchJSON<{messages?: Message[]; missing_message_ids?: string[]}>(
          `/api/v1/messages:batch-get?message_ids=${chunk.map(encodeURIComponent).join(",")}`);
        if (typeof answer !== "object" || answer === null || !Array.isArray(answer.messages) || !Array.isArray(answer.missing_message_ids)) throw new Error("The room returned the wrong message.");
        const found = new Map<string, Message>();
        for (const message of answer.messages) {
          if (typeof message === "object" && message !== null && chunk.includes(message.id) && typeof message.channel_id === "string" &&
            Number.isSafeInteger(message.accepted_sequence) && Array.isArray(message.recipient_member_ids)) found.set(message.id, message);
        }
        const missing = new Set(answer.missing_message_ids);
        return chunk.map((id): {id: string; message?: Message; gone?: true; failed?: unknown} => found.has(id) ? {id, message: found.get(id)}
          : missing.has(id) ? {id, gone: true} : {id, failed: new Error("The room returned the wrong message.")});
      } catch (error) {
        return chunk.map((id) => ({id, failed: error}));
      }
    }));
    return parts.flat();
  }

  /**
   * The originals a window's reply quotes need, read together. `found` holds the messages, `gone` the IDs the room has none
   * readable for, `failed` the IDs whose request failed (asked again with the next window change).
   */
  async readOriginals(ids: string[]): Promise<{found: Map<string, Message>; gone: string[]; failed: string[]}> {
    const outcomes = await this.batchRead(ids);
    const found = new Map<string, Message>(), gone: string[] = [], failed: string[] = [];
    const messages = outcomes.filter((outcome) => outcome.message);
    const noted = messages.length ? this.noteRead(messages.map((outcome) => outcome.message!)) : [];
    messages.forEach((outcome, index) => found.set(outcome.id, noted[index]));
    for (const outcome of outcomes) {
      if (outcome.gone) gone.push(outcome.id);
      else if (outcome.failed !== undefined) failed.push(outcome.id);
    }
    if (gone.length) this.scheduleUnreadRead();
    return {found, gone, failed};
  }

  /** Read announced messages individually, including bursts, and apply mailbox deltas without a full inbox scan. */
  private hiddenTab(): boolean { return typeof document !== "undefined" && document.visibilityState === "hidden"; }

  /** when the tab is shown again, the collected changes are read together within one collection time and the unread summary once. */
  private readonly visibilityChanged = (): void => {
    if (this.stopped) return;
    this.syncVisibility();
    if (this.hiddenTab()) return;
    // on show the reads that failed are asked for again with the held changes.
    this.owed.requeueFailed(this.clock());
    this.decideOwed();
    this.scheduleUnreadRead();
  };

  private applyArrivals(generation: number, outcomes: Array<{id: string; message?: Message; gone?: true; failed?: unknown}>): void {
    if (!outcomes.length) return;
    {
      const memberID = this.state.snapshot?.caller.member_id;
      let messages = this.state.messages, added = false, removed = false, read = false, unreadChanged = false, filesAnnounced = false;
      const wasBehind=this.state.hasNewer;
      const oldEnd=messages.at(-1)?.accepted_sequence??0;
      for (const outcome of outcomes) {
        if (outcome.failed !== undefined) continue;
        read = true;
        if (outcome.gone) {
          this.scheduleUnreadRead();
          const kept = messages.filter((item) => item.id !== outcome.id);
          if (kept.length !== messages.length) { messages = kept; removed = true; }
          continue;
        }
        const [found] = this.noteRead([outcome.message!]);
        if (unreadFor(found, memberID) && found.recipient_member_ids.includes(memberID!)) unreadChanged = true;
        if (found.attachments?.length) filesAnnounced = true;
        const previousHead = this.channelHeads.get(found.channel_id) ?? 0;
        this.channelHeads.set(found.channel_id, Math.max(previousHead, found.accepted_sequence));
        if (found.channel_id !== this.state.selectedChannelID) continue;
        if (this.state.hasNewer && found.accepted_sequence > (messages.at(-1)?.accepted_sequence ?? 0) && !(this.jumpFollowing?.request === this.channelRequest && this.jumpFollowing.channel === found.channel_id)) {
          this.missing.set(found.accepted_sequence, found.accepted_sequence > this.announcementFloor && found.sender_member_id !== memberID);
          this.patch({newerCount: this.countMissing()});
          continue;
        }
        added = true;
        const shown = messages.find((item) => item.id === found.id);
        messages = shown
          ? messages.map((item) => item === shown ? {...found, mentions: found.mentions?.length ? found.mentions : shown.mentions,
            read_state: mergeReadState(shown.read_state, found.read_state), reactions: newerReactions(shown.reactions, found.reactions)} : item)
          : mergeMessages([found], messages);
      }
      if (outcomes.some((outcome) => outcome.failed !== undefined)) this.scheduleAuthoritativeRefetch(generation);
      const head = Math.max(this.state.messageFeedHead ?? 0, ...outcomes.map((outcome) => outcome.message?.accepted_sequence ?? 0));
      if (read) this.patch({...(added || removed ? {messages, messageChange: this.messageChange(added ? "live" : "resync")} : {}),
        messageFeedRevision: (this.state.messageFeedRevision ?? 0) + 1, messageFeedHead: head});
      if (unreadChanged) this.scheduleUnreadRead();
      // Only an announcement with files moves the attachment lists.
      if (filesAnnounced) this.patch({attachmentRevision: (this.state.attachmentRevision ?? 0) + 1});
      // A question put to the caller moves the badge on the Questions tab; the Questions lists follow question events, not arrivals.
      if (outcomes.some((outcome) => outcome.message?.question_batch?.answerer_member_id === memberID)) void this.refreshQuestionCount();
    }
  }

  /** The answer to the changes the page owed: shown messages' ticks, reactions and question cards move forward only. */
  private applyChanges(outcomes: Array<{id: string; message?: Message; gone?: true; failed?: unknown}>): void {
    if (!outcomes.length) return;
    // A missing message was purged with its channel: it is gone and is never read again. A failure leaves the old ticks on screen with the out-of-date notice (the ledger keeps it owed).
    const results = outcomes.map((outcome) => ({id: outcome.id, message: outcome.message, failed: outcome.failed !== undefined}));
    const answered = results.filter((result) => !result.failed);
    if (!answered.length) return;
    const found = new Map<string, Message>();
    const gone = new Set<string>();
    // One note for the whole batch, so a question batch among them notifies once.
    const fetched = answered.filter((result) => result.message);
    const noted = this.noteCopies(fetched.map((result) => result.message!));
    noted.messages.forEach((message, index) => found.set(fetched[index].id, message));
    for (const result of answered) {
      if (found.has(result.id)) continue;
      gone.add(result.id);
      if (this.retainedMessageIDs().has(result.id)) this.messageCopies.set(result.id, null);
    }
    // Responses can arrive out of order and after a local Seen write, so
    // read state only moves forward: a final entry is never replaced by unread.
    this.patch({messageChange: this.messageChange("read-state"), ...(noted.changed ? {questionRevision: (this.state.questionRevision ?? 0) + 1} : {}), messages: this.state.messages.flatMap((item) => {
      const fresh = found.get(item.id);
      if (fresh) return [{...fresh, read_state: mergeReadState(item.read_state, fresh.read_state), reactions: newerReactions(item.reactions, fresh.reactions)}];
      return gone.has(item.id) ? [] : [item];
    })});
    if (gone.size) this.scheduleUnreadRead();
  }

  /**
   * One page of the human's own questions as answerer, oldest first, by the
   * source message's acceptance sequence. Server-filtered: no client scan of
   * history builds this list.
   */
  async questionBatches(input: {state: "open" | "answered"; after?: number; before?: number; limit?: number}): Promise<QuestionBatchPage> {
    const memberID = this.state.snapshot?.caller.member_id;
    if (!memberID) throw new OwnWording(words("state.membersOnlyQuestions"));
    // A `before` page is newest first and continues with next_before_sequence; otherwise the queue is oldest first.
    const query = new URLSearchParams({state: input.state, ...(input.before !== undefined ? {before_sequence: String(input.before)} : {after_sequence: String(input.after ?? 0)}), limit: String(input.limit ?? 50)});
    const page = await this.transport.fetchJSON<QuestionBatchPage>(`/api/v1/members/${encodeURIComponent(memberID)}/question-batches?${query}`);
    if (typeof page !== "object" || page === null || !Array.isArray(page.items) || (input.before === undefined && !Number.isSafeInteger(page.next_after_sequence)) ||
      typeof page.has_more !== "boolean" || !(Number.isSafeInteger(page.total) || (input.state !== "open" && page.total === null)) ||
      (input.before !== undefined && !Number.isSafeInteger(page.next_before_sequence))) throw new Error("The room returned an invalid question list.");
    return {...page, items: this.noteRead(page.items)};
  }

  /** Open batches waiting for the human's answer (passive). Overlapping calls coalesce into one more read. */
  refreshQuestionCount(): Promise<void> {
    if (!this.state.snapshot?.caller.member_id || this.stopped) return Promise.resolve();
    if (this.questionCountRead) { this.questionCountStale = true; return this.questionCountRead; }
    const reading = (async () => {
      try {
        do {
          this.questionCountStale = false;
          const page = await this.questionBatches({state: "open", limit: 1});
          if (this.stopped) return;
          this.patch({questionCount: page.total ?? 0});
          this.readSucceeded("question-count");
        } while (this.questionCountStale);
      } catch (error) {
        // The badge keeps its last answer; the screen says it may be old until a later read succeeds.
        this.readFailed("question-count", error, () => this.refreshQuestionCount());
      }
    })();
    this.questionCountRead = reading;
    void reading.finally(() => { if (this.questionCountRead === reading) this.questionCountRead = undefined; });
    return reading;
  }

  /** Submits one frozen answer body under its own key. A lost or unreadable response is uncertain. */
  async submitQuestionBatch(messageID: string, key: string, payload: AnswersPayload): Promise<QuestionBatchResult> {
    const result = await this.transport.fetchJSON<QuestionBatchResult>(`/api/v1/messages/${encodeURIComponent(messageID)}/question-batch:submit`, {
      method: "POST", headers: {"Content-Type": "application/json", "Idempotency-Key": key}, body: JSON.stringify(payload)});
    return questionResult(result, messageID, "answered");
  }

  /** Withdraws the asker's open batch under its own key. A lost or unreadable response is uncertain. */
  async withdrawQuestionBatch(messageID: string, key: string): Promise<QuestionBatchResult> {
    return this.closeQuestionBatch(messageID, key, "withdraw");
  }

  async dismissQuestionBatch(messageID: string, key: string): Promise<QuestionBatchResult> {
    return this.closeQuestionBatch(messageID, key, "dismiss");
  }

  private async closeQuestionBatch(messageID: string, key: string, action: "withdraw" | "dismiss"): Promise<QuestionBatchResult> {
    const result = await this.transport.fetchJSON<QuestionBatchResult>(`/api/v1/messages/${encodeURIComponent(messageID)}/question-batch:${action}`, {
      method: "POST", headers: {"Content-Type": "application/json", "Idempotency-Key": key}, body: "{}"});
    return questionResult(result, messageID, action === "withdraw" ? "withdrawn" : "dismissed");
  }

  /**
   * A question action result: the batch is terminal at that sequence. The
   * result carries no questions, so the known copy takes its terminal fields
   * (and the submitted answers) until the message is read again.
   */
  recordQuestionResult(messageID: string, result: QuestionBatchResult, answers?: QuestionAnswer[]): void {
    const known = this.questionBatchCopies.get(messageID) ?? this.state.messages.find((message) => message.id === messageID)?.question_batch ?? undefined;
    if (known && result.sequence > known.sequence) {
      this.questionBatchCopies.set(messageID, {...known, state: result.state, sequence: result.sequence,
        answers: result.state === "answered" ? answers ?? null : null, closed_by_member_id: this.state.snapshot?.caller.member_id ?? null,
        closed_at: new Date().toISOString(), reply_status: result.reply_status ?? null, reply_message_id: result.reply_message_id ?? null});
      this.patch({messages: this.state.messages, questionRevision: (this.state.questionRevision ?? 0) + 1});
    }
    void this.refreshQuestionCount();
    void this.refreshQuestionMessage(messageID).catch(() => undefined);
  }

  /** Reads one source message again for its current batch; undefined when it is gone. */
  async refreshQuestionMessage(messageID: string): Promise<Message | undefined> {
    let message: Message | undefined;
    try { message = await this.message(messageID); }
    catch (error) { this.readFailed(`question:${messageID}`, error, () => this.refreshQuestionMessage(messageID)); throw error; }
    this.readSucceeded(`question:${messageID}`);
    if (!message && !this.goneQuestions.has(messageID)) {
      this.goneQuestions.add(messageID);
      this.questionBatchCopies.delete(messageID);
      this.patch({messages: this.state.messages.filter((item) => item.id !== messageID), questionRevision: (this.state.questionRevision ?? 0) + 1});
    }
    return message;
  }

  /** Whether a source message was found gone (purged with its channel). */
  questionGone(messageID: string): boolean { return this.goneQuestions.has(messageID); }

  /** The message with the current copy of its batch, as far as this view has seen. */
  currentQuestion(message: Message): Message {
    const batch = newerBatch(this.questionBatchCopies.get(message.id), message.question_batch);
    return batch === message.question_batch || batch === undefined ? message : {...message, question_batch: batch};
  }

  /** Reads the human's unread mailbox (passive). Overlapping calls coalesce into one more read. */
  /** Reads the unread summary now, or notes that one is owed when the last read was under a second ago. */
  refreshInbox(force = true): Promise<void> {
    const memberID = this.state.snapshot?.caller.member_id;
    if (!memberID || this.stopped) return Promise.resolve();
    if (this.inboxRead) { this.unreadDirty = true; return this.inboxRead; }
    const wait = this.unreadStartedAt + unreadIntervalMilliseconds - Date.now();
    if (!force && wait > 0) { this.unreadDirty = true; this.armUnreadTimer(wait); return Promise.resolve(); }
    this.unreadStartedAt = Date.now();
    const reading = this.readUnread(memberID);
    this.inboxRead = reading;
    void reading.finally(() => {
      if (this.inboxRead === reading) this.inboxRead = undefined;
      if (this.unreadDirty && !this.stopped) this.armUnreadTimer(this.unreadStartedAt + unreadIntervalMilliseconds - Date.now());
    });
    return reading;
  }

  private armUnreadTimer(wait: number): void {
    if (this.unreadTimer !== undefined || this.stopped) return;
    this.unreadTimer = this.transport.later(() => {
      this.unreadTimer = undefined;
      if (this.unreadDirty) { this.unreadDirty = false; void this.refreshInbox(false); }
    }, Math.max(0, wait));
  }

  private scheduleUnreadRead(): void { void this.refreshInbox(false); }

  private async readUnread(memberID: string): Promise<void> {
    this.unreadDirty = false;
    try {
      const summary = await this.transport.fetchJSON<UnreadSummary>(`/api/v1/members/${encodeURIComponent(memberID)}/unread`);
      if (this.stopped) return;
      if (typeof summary !== "object" || summary === null || !Array.isArray(summary.channels) || !Number.isSafeInteger(summary.total) || !Number.isSafeInteger(summary.urgent)) throw new Error("The room returned an invalid unread summary.");
      const inbox: InboxView = {throughSequence: summary.through_sequence, unreadTotal: summary.total, unreadPriority: summary.urgent, byChannel: {}, firstUnread: {}};
      for (const item of summary.channels) {
        inbox.byChannel[item.channel_id] = item.unread;
        inbox.firstUnread![item.channel_id] = {id: item.first_unread_message_id, sequence: item.first_unread_sequence};
      }
      this.patch({inbox});
      // a channel entered before the summary loaded gets its unread entry now; Seen-on-load no longer does it for us.
      if (this.state.selectedChannelID) this.captureUnreadEntry(this.state.selectedChannelID);
      this.readSucceeded("inbox");
    } catch (error) {
      // The badges keep their last numbers; the screen says they may be old until a later read succeeds.
      this.readFailed("inbox", error, () => this.refreshInbox());
    }
  }

  /**
   * Humans mark Seen on presentation: the view passes the messages it
   * rendered while the document was visible. Only the human's unseen receipts
   * among the loaded messages of the open channel are marked Seen, so a
   * message never paged in is never marked Seen. The request is passive.
   */
  async markPresentedSeen(messageIDs: string[]): Promise<void> {
    const channelID = this.state.selectedChannelID;
    const request = this.channelRequest;
    if (channelID && this.unreadEntryChannel === channelID && !this.unreadEntryCaptured) {
      if (!this.state.inbox) await (this.inboxRead ?? this.refreshInbox());
      if (request !== this.channelRequest || this.unreadEntryChannel !== channelID) return;
      this.captureUnreadEntry(channelID);
      if (!this.state.inbox) { this.unreadEntryCaptured = true; this.patch({entryCaptured: true}); }
    }
    const memberID = this.state.snapshot?.caller.member_id;
    if (!memberID) return;
    const loaded = new Map(this.state.messages.map((message) => [message.id, message]));
    const ids = [...new Set(messageIDs)].filter((id) => {
      const message = loaded.get(id);
      return message !== undefined && message.channel_id === this.state.selectedChannelID && unreadFor(message, memberID) && !this.presentedSeen.has(id);
    });
    for (const id of ids) this.presentedSeen.add(id);
    for (let index = 0; index < ids.length; index += seenBatchSize) {
      const batch = ids.slice(index, index + seenBatchSize);
      try { await this.markSeen(memberID, batch); for (const id of batch) this.unsavedReadMarks.delete(id); this.showReadMarks(); }
      catch (error) {
        // The entries stay unread. The screen says so, and Try again sends these same ones.
        for (const id of batch) this.unsavedReadMarks.add(id);
        // an unreachable room says nothing here; the marks go out again once it is connected. A refusal is said at once.
        if (readMarkRefused(error)) this.showReadMarks(failureShown(error));
      }
    }
  }

  /**
   * a mark-as-read action captures its request once, from the current unread summary when the person starts it.
   * The controller keeps nothing: the action holds the request and resends it on Try again; a new action captures afresh.
   */
  captureMarkRequest(channelID?: string): MarkRequest {
    const through = this.state.inbox?.throughSequence;
    if (through === undefined) throw new Error("The unread messages haven't loaded yet.");
    return channelID === undefined ? {through} : {through, channelID};
  }

  /** Sends a captured request (idempotent). Throws on failure so its action can show it. */
  async sendMarkRequest(request: MarkRequest): Promise<void> {
    const memberID = this.state.snapshot?.caller.member_id;
    if (!memberID) throw new Error("The unread messages haven't loaded yet.");
    const body: {through_sequence: number; channel_id?: string} = {through_sequence: request.through};
    if (request.channelID !== undefined) body.channel_id = request.channelID;
    await this.transport.fetchJSON<{seen: number}>(`/api/v1/members/${encodeURIComponent(memberID)}/inbox:seen-through`, {
      method: "POST", headers: {"Content-Type": "application/json"}, body: JSON.stringify(body)
    });
    this.markLoadedRead(memberID, request.through, request.channelID);
    this.scheduleUnreadRead();
  }

  /** The loaded messages the room just marked Seen show as read at once; the room's events and the summary confirm. */
  private markLoadedRead(memberID: string, through: number, channelID: string | undefined): void {
    const now = new Date().toISOString();
    this.patch({messages: this.state.messages.map(message => message.accepted_sequence > through || channelID !== undefined && message.channel_id !== channelID
      || !Array.isArray(message.read_state) ? message
      : {...message, read_state: message.read_state.map(entry => entry.member_id === memberID ? {...entry, seen_at: entry.seen_at ?? now} : entry)})});
  }

  /** after a reconnect, sends the unsaved read marks again without showing "Trying again…". */
  private async resendReadMarks(): Promise<void> {
    const memberID = this.state.snapshot?.caller.member_id;
    if (!memberID || this.unsavedReadMarks.size === 0 || this.resendingReadMarks || this.state.readMarks?.retrying) return;
    this.resendingReadMarks = true;
    let refused: Text | undefined;
    try {
      const ids = [...this.unsavedReadMarks];
      for (let index = 0; index < ids.length; index += seenBatchSize) {
        const batch = ids.slice(index, index + seenBatchSize);
        try { await this.markSeen(memberID, batch); for (const id of batch) this.unsavedReadMarks.delete(id); }
        catch (error) { if (readMarkRefused(error)) refused = failureShown(error); }
      }
      if (this.unsavedReadMarks.size === 0) this.showReadMarks();
      else if (refused !== undefined) this.showReadMarks(refused);
    } finally { this.resendingReadMarks = false; }
  }

  /** Sends the read marks that did not save, once more, in the same batches. */
  async retryReadMarks(): Promise<void> {
    const memberID = this.state.snapshot?.caller.member_id;
    if (!memberID || this.state.readMarks?.retrying || this.unsavedReadMarks.size === 0) return;
    const reason = this.state.readMarks?.reason ?? "";
    this.patch({readMarks: {reason, retrying: true}});
    const ids = [...this.unsavedReadMarks];
    let failed: Text | undefined;
    for (let index = 0; index < ids.length; index += seenBatchSize) {
      const batch = ids.slice(index, index + seenBatchSize);
      try { await this.markSeen(memberID, batch); for (const id of batch) this.unsavedReadMarks.delete(id); }
      catch (error) { failed = failureShown(error); }
    }
    this.showReadMarks(failed);
  }

  private showReadMarks(reason?: Text): void {
    if (this.unsavedReadMarks.size === 0) { if (this.state.readMarks) this.patch({readMarks: undefined}); return; }
    this.patch({readMarks: {reason: reason ?? this.state.readMarks?.reason ?? "", retrying: false}});
  }

  private readFailed(kind: string, error: unknown, retry: () => Promise<unknown>): void {
    if (this.stopped) return;
    // A message that is gone has nothing to be out of date about.
    if (error instanceof HTTPError && error.status === 404) return;
    if (error !== undefined) console.warn("Teamup background read failed", error);
    if (this.staleReads.has(kind)) return;
    this.staleReads.set(kind, retry);
    this.patch({outOfDate: true});
  }

  private readSucceeded(kind: string): void {
    if (!this.staleReads.delete(kind)) return;
    this.syncNotice();
  }

  /** Refresh on the out-of-date notice: forgets what failed and reads the room again once; whatever fails again is reported again. */
  async refreshOutOfDate(): Promise<void> {
    const retryHosts = this.staleReads.has("worker:hosts");
    const retryOpen = this.staleReads.has("worker:open");
    // A failed snapshot, member or card read is served by one refresh as before; the owed message reads never are.
    const refreshKinds = [...this.staleReads.keys()].some((kind) => !/^(worker:|inbox$|question-count$)/.test(kind));
    this.staleReads.clear();
    const now = this.clock();
    this.owed.requeueFailed(now, true);
    this.patch({outOfDate: false});
    const refresh = refreshKinds && this.refreshOut === 0 ? this.resynchronize("refresh") : Promise.resolve();
    // Retry is a read, not a refresh: the failed entries are due at once.
    this.decideOwed(now);
    await Promise.all([this.refreshInbox(), refresh, this.refreshQuestionCount(), this.sidebarOrder.load(),
      ...(retryHosts ? [this.workers.refreshHosts()] : []), ...(retryOpen ? [this.workers.refreshOpen()] : [])]);
  }

  private async markSeen(memberID: string, ids: string[]): Promise<SeenResponse> {
    const response = await this.transport.fetchJSON<SeenResponse>(`/api/v1/members/${encodeURIComponent(memberID)}/inbox:seen`, {
      method: "POST", headers: {"Content-Type": "application/json"}, body: JSON.stringify({ids})
    });
    const items = new Map(response.items.map((item) => [item.id, item]));
    const messages = this.state.messages.map((message) => {
      const item = items.get(message.id);
      if (!item || item.state === "not_found" || !Array.isArray(message.read_state)) return message;
      return {...message, read_state: message.read_state.map((entry) => entry.member_id === memberID
        ? {...entry, seen_at: entry.seen_at ?? item.seen_at} : entry)};
    });
    this.patch({messages});
    this.scheduleUnreadRead();
    return response;
  }

  private messageChangeSerial = 0;
  private messageChange(reason: MessageChangeReason): MessageChange {
    return {reason, serial: ++this.messageChangeSerial};
  }

  /**
   * Server copies merged forward-only into the known batches. Changed is true
   * when a batch's state or sequence moved, not when a copy repeats it.
   */
  private currentBatches(messages: Message[], retain = false): {messages: Message[]; changed: boolean} {
    let changed = false;
    const current = messages.map((message) => {
      const known = this.questionBatchCopies.get(message.id);
      const batch = newerBatch(known, message.question_batch);
      if (!batch) return message;
      if (!known || batch.sequence !== known.sequence || batch.state !== known.state) changed = true;
      if(retain || this.questionBatchCopies.has(message.id))this.questionBatchCopies.set(message.id, batch);
      return batch === message.question_batch ? message : {...message, question_batch: batch};
    });
    return {messages: current, changed};
  }

  /** A server copy read outside the loaded history; the loaded copy follows a newer batch. */
  private noteRead(messages: Message[]): Message[] {
    const {messages: current, changed} = this.noteCopies(messages);
    if (changed) this.patch({messages: this.state.messages, questionRevision: (this.state.questionRevision ?? 0) + 1});
    return current;
  }

  /** Records the copies of messages read outside the loaded history without publishing; `changed` says a newer question batch was seen. */
  private noteCopies(messages: Message[]): {messages: Message[]; changed: boolean} {
    const {messages: current, changed} = this.currentBatches(messages);
    const retained=this.retainedMessageIDs();
    for(const message of current)if(retained.has(message.id))this.messageCopies.set(message.id,message);
    return {messages: current, changed};
  }

  private patch(patch: Partial<RoomView>): void {
    patch.loadingOlder = this.olderOwner !== undefined && this.olderOwner === this.channelRequest;
    patch.loadingNewer = this.newerOwner !== undefined && this.newerOwner === this.channelRequest;
    if (patch.messages) {
      const all = patch.messages;
      if (patch.selectedChannelID !== undefined && patch.selectedChannelID !== this.state.selectedChannelID) { this.missing.clear(); }
      const fromStart = patch.messageChange?.reason === "newer" || patch.messageChange?.reason === "latest" || patch.messageChange?.reason !== "older" && this.following;
      if (all.length > messageWindowLimit) {
        patch.messages = fromStart ? all.slice(-messageWindowLimit) : all.slice(0,messageWindowLimit);
        // Arrivals shown and now trimmed off the end are known messages the window lacks.
        if (!fromStart) {
          const shownEnd = this.state.messages.at(-1)?.accepted_sequence ?? 0, memberID = this.state.snapshot?.caller.member_id;
          for (const trimmed of all.slice(messageWindowLimit)) if (trimmed.accepted_sequence > shownEnd) this.missing.set(trimmed.accepted_sequence, trimmed.sender_member_id !== memberID);
        }
        if (fromStart) { patch.hasMore = true; patch.olderCursor = patch.messages[0].accepted_sequence-1; }
      }
      const channel = patch.selectedChannelID ?? this.state.selectedChannelID;
      const last = patch.messages.at(-1)?.accepted_sequence ?? 0;
      const shownSequences = new Set(patch.messages.map(m => m.accepted_sequence));
      // Known messages the window shows, or that lie below its first message (older history, which Load older reaches), are not newer.
      const first = patch.messages[0]?.accepted_sequence ?? 0;
      for (const sequence of [...this.missing.keys()]) if (shownSequences.has(sequence) || sequence < first) this.missing.delete(sequence);
      patch.hasNewer = patch.messages.length>0 && ((this.channelHeads.get(channel ?? "") ?? 0) > last || this.missing.size > 0);
      if (patch.hasNewer && !this.state.hasNewer) this.announcementFloor = this.state.messages.at(-1)?.accepted_sequence ?? 0;
      patch.newerCount = patch.hasNewer ? this.countMissing() : 0;
      if (!patch.hasNewer) this.missing.clear();
      const {messages, changed} = this.currentBatches(patch.messages,true);
      patch = {...patch, messages, ...(changed && patch.questionRevision === undefined ? {questionRevision: (this.state.questionRevision ?? 0) + 1} : {})};
    }
    this.state = {...this.state, ...patch};
    if(patch.messages)for(const message of patch.messages)this.messageCopies.set(message.id,message);
    this.pruneMessageCaches();
    // a window or view that no longer retains a message drops its owed change; the notice follows in the same publication.
    {const stale = this.noticeWanted(); if (this.state.outOfDate !== stale && !(stale === false && this.state.outOfDate === undefined)) this.state = {...this.state, outOfDate: stale};}
    if (patch.snapshot) this.workers.reconcileMembers(new Set(patch.snapshot.members.filter(member => member.membership !== "dismissed").map(member => member.id)));
    this.state.submission = this.messageSubmission(this.state.selectedChannelID);
    this.state.messageSubmissions = Object.fromEntries([...this.pendingMessages.keys()].map((channelID) => [channelID,this.messageSubmission(channelID)!]));
    if (this.quiet > 0) { this.quietChanged = true; return; }
    for (const listener of this.listeners) listener(this.state);
  }

  /** Applies several updates and tells the subscribers once, with the final state (a mixed answer shows no intermediate state). */
  private publishOnce(apply: () => void): void {
    this.quiet++;
    try { apply(); } finally {
      this.quiet--;
      if (this.quiet === 0 && this.quietChanged) { this.quietChanged = false; for (const listener of this.listeners) listener(this.state); }
    }
  }
}

function questionResult(result: QuestionBatchResult, messageID: string, state: QuestionBatchResult["state"]): QuestionBatchResult {
  // An unreadable success may still have committed: it is uncertain, like a lost response.
  if (typeof result !== "object" || result === null || result.message_id !== messageID || result.state !== state || !Number.isSafeInteger(result.sequence) ||
    (state === "answered" && result.reply_status !== "sent")) {
    throw new TransportResponseLostError(new Error("The room returned an invalid question result."));
  }
  return result;
}

function historyState(page: MessagePage): Pick<RoomView, "messages" | "hasMore" | "olderCursor" | "loadingOlder"> {
  return {
    messages: [...page.messages].sort((left, right) => left.accepted_sequence - right.accepted_sequence),
    hasMore: page.has_more,
    olderCursor: page.next_at_or_before_sequence ?? undefined,
    loadingOlder: false
  };
}

function describeError(error: unknown): Text {
  return failureShown(error);
}

/**
 * whether the room refused a read-mark write. An HTTP answer counts, also when the transport wrapped it as a lost response (a 5xx
 * after a write); the proxy's "the room is not running" answer does not, because that is an outage and the marks go out again on reconnect.
 */
function readMarkRefused(error: unknown): boolean {
  const answer = error instanceof TransportResponseLostError ? error.cause : error;
  if (!(answer instanceof HTTPError)) return false;
  return (answer.document as {error?: {code?: unknown}} | null | undefined)?.error?.code !== "upstream_unavailable";
}

/** Receipt transitions are monotone: Seen is immutable, and Replied wins. */
export function mergeReadState(current: ReadState[] | null | undefined, incoming: ReadState[] | null | undefined): ReadState[] | null | undefined {
  if (!Array.isArray(current) || !Array.isArray(incoming)) return Array.isArray(incoming) ? incoming : current;
  const known = new Map(current.map((entry) => [entry.member_id, entry]));
  return incoming.map((entry) => {
    const previous = known.get(entry.member_id);
    if (!previous) return entry;
    const keepReply = previous.reply_state === "replied" || previous.reply_state !== null && entry.reply_state === null;
    return {...entry, seen_at: previous.seen_at ?? entry.seen_at,
      reply_state: keepReply ? previous.reply_state : entry.reply_state,
      replied_at: keepReply ? previous.replied_at : entry.replied_at};
  });
}
