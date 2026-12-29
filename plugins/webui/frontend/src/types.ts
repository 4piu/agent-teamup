import type {Text} from "./words";
export type ConnectionState = "connecting" | "connected" | "lost" | "terminal";
export type HumanStatusState = "available" | "busy" | "away";
export interface HumanStatus {state: HumanStatusState; automatic: boolean; updated_at: string}

export interface Member {
  id: string;
  kind: "human" | "agent" | string;
  display_name: string;
  /** null selects the member-ID artwork. */
  avatar_seed: string | null;
  avatar_family?: string | null;
  description?: string;
  membership: "active" | "dismissed";
  /** Whether the member is connected; the server decides it. */
  presence: "online" | "offline";
  /** An agent's last observed state; null for humans and for offline agents with nothing retained. */
  activity: MemberActivity | null;
  human_status?: HumanStatus | null;
  /** An agent's retained runtime items; null for humans or when none is retained. */
  runtime: MemberRuntime | null;
  mail_paused?: boolean;
  worker: Worker | null;
  /**
   * How an online agent's external connector build relates to the server's,
   * read-only. Absent for humans, offline agents and servers that predate it.
   * Only "different" is shown; "unknown" (including every connector that
   * reports no build) is never a warning.
   */
  connector_build_state?: "same" | "different" | "unknown" | string;
  control_mode: "byoc" | "managed" | null;
  revision: number;
  authority_epoch: number;
  created_at: string;
  updated_at: string;
  dismissed_at?: string;
  last_online_at: string | null;
  profile?: string;
}

export type LimitResumePolicy = "always" | "mail" | "never";
export interface LimitHold {
  since: string;
  resets_at: string | null;
  retry_at: string;
}
export interface MemberActivity {
  limit_hold?: LimitHold | null;
  status: "idle" | "busy" | "waiting" | "unavailable" | "unknown";
  reason: Reason | null;
  /** Time of the last observation of this state, not how long it has lasted. */
  observed_at: string | null;
  /** True when this is the last observation of an earlier session. */
  historical: boolean;
}

/** One runtime observation: its own time, evidence source and session flag. */
interface RuntimeItem {
  observed_at: string;
  source: string;
  /** True when the member is offline or the item came from an earlier session. */
  historical: boolean;
}

export interface RuntimeLimitWindow extends RuntimeItem {
  bucket_id: string;
  bucket_label: string | null;
  slot: string;
  kind: "five_hour" | "weekly" | "other";
  window_minutes: number;
  used_percent: number;
  resets_at: string | null;
}

export interface MemberRuntime {
  harness: (RuntimeItem & {id: string; version: string | null}) | null;
  model: (RuntimeItem & {id: string; effort: string | null}) | null;
  context: (RuntimeItem & {used_tokens: number; window_tokens: number | null}) | null;
  limits: RuntimeLimitWindow[];
  plan: (RuntimeItem & {name: string}) | null;
  credits: (RuntimeItem & {balance: string | null; has_credits: boolean | null; unlimited: boolean | null}) | null;
  session_cost: (RuntimeItem & {usd: number}) | null;
  cwd: (RuntimeItem & {path: string}) | null;
  branch: (RuntimeItem & {name: string}) | null;
  subagents: (RuntimeItem & {running: number}) | null;
  compaction: (RuntimeItem & {in_progress: boolean | null; last_finished_at: string | null}) | null;
  title: (RuntimeItem & {text: string | null; kind: "custom" | "generated" | null}) | null;
}

/** A removed member's final dismissal record and associated worker command. */
export interface Dismissal {
  dismissal_id: string; member_id: string; kind: "dismiss" | "leave" | "system" | "remove";
  created_at: string; command_id: string | null; delete_native_session: boolean;
}

export interface DismissBody {
  expected_revision: number;
  confirm: true;
  options: {delete_native_session: boolean};
  idempotency_key: string;
}

export interface Channel {
  kind: "room" | "private_mail";
  id: string;
  name: string;
  description?: string;
  global: boolean;
  status: string;
  revision: number;
  created_at: string;
  updated_at: string;
  archived_at?: string;
}

export interface Instruction {
  channel_id: string;
  text: string;
  revision: number;
  author_role: string;
  author_member_id?: string;
  updated_at: string;
}

export interface RoomInstructions {
  room_id: string; text: string; revision: number;
  author_role: string | null; author_member_id: string | null; updated_at: string | null;
}

export interface Reason { code: string; summary: string; retry_at: string | null }
export type LiveMember = Member;

export interface LiveSnapshot {
  members: LiveMember[];
  runtime: {state: string};
}

export interface RoomSnapshot {
  project: {project_id: string};
  through_sequence: number;
  members: Member[];
  channels: Channel[];
  cohorts: Array<{channel_id: string; member_ids: string[]}>;
  instructions: Instruction[];
  room_instructions: RoomInstructions;
  enabled_services?: Array<{service_id: string; plugin_id: string; revision: number}>;
  caller: {role: string; member_id?: string};
  live: LiveSnapshot;
}

export interface ManagedAdapter { adapter_id: string; adapter_version: string; subject_namespace: string }

export interface PluginStatus {
  state: string;
  plugin_id: string;
  display_name?: string;
  component_kind?: "service" | "connector" | "client";
  service_id?: string;
  manifest_path?: string;
  observed_version?: string;
  source_kind?: "dir" | "file" | "local" | "url" | "release" | "upload";
  pinned_version?: string;
  pinned_manifest_path?: string;
  running_version?: string;
  restart_needed: boolean;
  enabled: boolean;
  config_path?: string;
  managed_adapters: ManagedAdapter[];
  registration_revision?: number;
  enablement_revision?: number;
  registration_changed?: boolean;
  resource_disclosures?: Record<string, unknown>;
  runtime_state?: string;
  runtime_reason?: string;
  runtime_generation?: number;
  runtime_started_at?: string;
  runtime_exited_at?: string;
  last_failure?: string;
  service_availability?: string;
  health_published_at?: string;
  health_fresh_until?: string;
}

export type WorkerKind = "pause" | "resume" | "start" | "stop" | "clear" | "compact" | "change_model" | "change_autocompact" | "stop_task" | "remove";
export interface WorkerCommand {
  command_id: string; member_id: string; kind: WorkerKind | "create" | "add_existing"; args: Record<string, unknown>;
  sender: {kind: "member" | "operator"; member_id: string | null};
  state: "pending" | "done" | "refused" | "failed" | "unknown";
  result_text: string | null; result?: {type: "remove"; conversation: "kept" | "archived" | "deleted" | "unchanged"; reason?: string} | {type: "undo"; undone: string[]; not_undone: Array<{step: string; reason: string; detail: string}>} | null;
  created_at: string; finished_at: string | null;
}
export interface OpenCommand {command: WorkerCommand; member_name: string}
export interface WorkerActivity {text: string; since: string}
export interface WorkerAppCommand {
  name: string;
  description: string;
  hint: string;
  turn: boolean | null;
}
export type WorkerConversationSend = {outcome: "sent" | "done"; reply: string | null};

export interface ConversationItem {
  id: string; kind: "prompt" | "reply" | "tool" | "gap"; at: string | null;
  text?: string; text_bytes?: number;
  tool?: {name: string; summary: string; status: "running" | "done" | "failed"; input: string; output: string; input_bytes: number; output_bytes: number};
}
export interface ConversationPage {conversation: string; items: ConversationItem[]; older: string | null; newer: string; replaced: boolean}
export interface Worker {
  activity: WorkerActivity | null;
  /** A state this page does not know is shown as its own word and never hides the member. */
  state: "starting" | "running" | "recovering" | "limited" | "stopped" | "needs_you" | (string & {});
  sub_state: "idle" | "busy" | null; context: {used_tokens: number; window_tokens: number | null} | null; reason: string | null;
  /** The app's own message behind a failed turn: up to 2,000 characters of plain text, null with every other reason. */
  reason_detail: string | null; host_id: string; adapter: HostAdapter["adapter"];
  model: string | null; effort: string | null; autocompact: "auto" | number | null;
  /** Non-null exactly when `state` is `limited`. */
  resumes_at: string | null; limits: RuntimeLimitWindow[]; reported_at: string;
}
export interface HostAdapter {
  available: boolean; unavailable_reason?: string;
  capabilities: {compact: boolean; stop_task: boolean; change_model: boolean};
  autocompact?: {min: number; max: number};
  adapter: "claude-stream-json" | "codex-app-server" | "copilot-acp" | "opencode-service" | "antigravity-acp";
  models: Array<{model: string; efforts: string[]}>;
  default_model: string | null; default_effort: string | null;
  remove_options: Array<"keep" | "archive" | "delete">;
  candidates: Array<{conversation: string; title: string; folder: string}>;
}
export interface WorkerHost {host_id: string; display_name: string; report: {default_folder: string; adapters: HostAdapter[]} | null; reported_at: string | null}
export interface CreateWorkerArgs {host: string; template: string; folder: string; model: string; effort: string | null; autocompact: "auto" | number; display_name: string; description: string}
export interface AddExistingWorkerArgs {host: string; template: string; adapter: HostAdapter["adapter"]; conversation: string; autocompact: "auto" | number; display_name: string; description: string}

export interface Message {
  id: string;
  accepted_sequence: number;
  sender_member_id: string;
  sender_label?: string;
  regarding_message_id?: string | null;
  channel_id: string;
  recipient_member_ids: string[];
  content: {format: string; text: string};
  priority: MessagePriority;
  reply_to_message_id?: string | null;
  created_at: string;
  reply_by?: string | null;
  read_state?: ReadState[] | null;
  attachments?: Attachment[];
  reactions?: ReactionSummaryPage;
  bookmarked?: boolean;
  /** Present only in search results. */
  search_excerpt?: SearchExcerpt;
  search_files?: Array<{attachment_id: string; ranges: Array<[number, number]>}>;
  /** The message's structured questions for one answerer, or null. */
  question_batch?: QuestionBatch | null;
  /** Set only on the reply a question-batch submit generated: a copy of the answered batch. */
  question_batch_answer?: QuestionBatchAnswer | null;
  mentions?: Mention[];
}
export interface Mention {start:number;length:number;kind:"member"|"channel";id:string;name:string|null;state:string;source:string}

export interface ReactionSummary {
  emoji: string;
  count: number;
  reacted_by_caller: boolean;
  member_ids: string[];
  more_members: number;
}

export interface ReactionSummaryPage {
  sequence: number;
  items: ReactionSummary[];
  more_emoji: number;
  next_cursor: string | null;
}

export interface ReactionSummaryListPage {
  sequence: number;
  items: ReactionSummary[];
  next_cursor: string | null;
}

export interface Reactor {
  member_id: string;
  display_name: string;
  membership: string;
  created_at: string;
}

export interface ReactorPage {
  sequence: number;
  items: Reactor[];
  next_cursor: string | null;
}

export interface ReactionReceipt {
  message_id: string;
  emoji: string;
  changed: boolean;
  reactions_sequence: number;
}

/** One choice; recommended only labels it and is never selected by itself. */
export interface QuestionChoice { id: string; label: string; recommended: boolean }
/** One immutable question; custom text is always allowed. */
export interface Question { id: string; prompt: string; choices: QuestionChoice[]; multi_select: boolean }
/** A submitted answer: chosen choice IDs in choice order, and the custom text ("" when none). */
export interface QuestionAnswer { question_id: string; choice_ids: string[]; text: string }
export type QuestionBatchState = "open" | "answered" | "withdrawn" | "dismissed";
/**
 * A message's questions and their state. Sequence is the event sequence of
 * the batch's last change: of two copies, the higher one is current.
 */
export interface QuestionBatch {
  answerer_member_id: string;
  state: QuestionBatchState;
  sequence: number;
  questions: Question[];
  answers: QuestionAnswer[] | null;
  closed_by_member_id: string | null;
  closed_at: string | null;
  reply_status: "sent" | null;
  reply_message_id: string | null;
}
/** The answered batch a generated reply carries: questions and one answer each, in order. */
export interface QuestionBatchAnswer {
  source_message_id: string;
  questions: Question[];
  answers: QuestionAnswer[];
  closed_by_member_id: string;
}
/** A question action result; reply fields only for answered. */
export interface QuestionBatchResult {
  message_id: string;
  state: Exclude<QuestionBatchState, "open">;
  sequence: number;
  reply_status?: "sent";
  reply_message_id?: string | null;
}
/** One page of the caller's own answerer queue, oldest first. */
export interface QuestionBatchPage { items: Message[]; next_after_sequence?: number; next_before_sequence?: number; has_more: boolean; total: number | null }

export interface Attachment {
  id: string;
  file_name: string;
  media_type: string;
  size_bytes: number;
  sha256: string;
  removed: boolean;
}
export interface AttachmentEntry extends Attachment {
  message_id: string;
  channel_id: string;
  sender_member_id: string;
  created_at: string;
  accepted_sequence: number;
}
export interface AttachmentPage {
  attachments: AttachmentEntry[];
  next_cursor: string | null;
  total_bytes: string;
  total_count: number;
}
/** The operator's current folder configuration; values are validated by each reader. */
export interface ConfigDocument {
  revision: string;
  entries: Array<{key: string; running: unknown}>;
  templates: unknown;
  plugins: Record<string, unknown>;
  /** Operator and service answers: the configuration files were edited and not yet loaded. */
  files_edited?: boolean;
}

export interface AttachmentLimits {
  max_message_bytes: number;
  max_attachment_bytes: number;
  max_message_attachments: number;
}

/** Where a search result matched: ranges are half-open code-point spans within text. */
export interface SearchExcerpt {
  text: string;
  /** Code-point offset of text within the complete message body. */
  text_start: number;
  ranges: Array<[number, number]>;
  cut_before: boolean;
  cut_after: boolean;
}

export interface MessagePage {
  messages: Message[];
  has_more: boolean;
  next_at_or_before_sequence?: number | null;
}

export interface MessageCreateRequest {
  channel_id: string;
  recipient_member_ids: string[];
  priority: MessagePriority;
  content: {format: "text/plain" | "text/markdown"; text: string};
  reply_to_message_id: string | null;
  selector_provenance: Record<string, unknown> | null;
  mentions?: Array<{start:number;length:number;kind:"member"|"channel";id:string}>;
}

export type MessagePriority = "urgent" | "normal" | "low";

export interface MessageAdmissionResponse {
  message: Message;
  idempotency_replayed: boolean;
}
/** One recipient's receipt. Null read_state means the message was not tracked. */
export interface ReadState {
  owes_reply: boolean;
  member_id: string;
  seen_at: string | null;
  reply_state: "reminded" | "notified" | "replied" | null;
  replied_at: string | null;
}
export interface InboxPage {
  messages: Message[];
  has_more: boolean;
  next_after_sequence: number;
  unseen_total: number;
  unseen_urgent: number;
}
export interface SeenResponse {
  items: Array<{id: string; state: "seen"; seen_at: string} | {id: string; state: "not_found"}>;
}
/** The human's own unseen receipts and per-channel message counts. */
export interface InboxView {
  /** The unread summary's through_sequence: what a mark-as-read request covers. */
  throughSequence?: number;
  unreadTotal: number;
  unreadPriority: number;
  byChannel: Record<string, number>;
  firstUnread?: Record<string, {id: string; sequence: number}>;
}

export interface UnreadSummary {
  through_sequence: number;
  total: number;
  urgent: number;
  channels: Array<{channel_id: string; unread: number; first_unread_message_id: string; first_unread_sequence: number}>;
}

export interface UnreadEntry {
  channelID: string;
  id: string;
  sequence: number;
  count: number;
  reached: boolean;
}

/**
 * Why the message list last changed. Only "live" is a new arrival observed
 * through the event stream; a reconnect, a mutation's refresh or the first
 * load is "resync", and the reader's own paging is "older".
 */
export type MessageChangeReason = "live" | "resync" | "older" | "channel" | "read-state" | "newer" | "latest" | "jump";
export interface MessageChange { reason: MessageChangeReason; serial: number }

export interface RoomView {
  attachmentRevision?: number;
  connection: ConnectionState;
  error?: Text;
  /** Terminal until the person reloads: the room expects another protocol, or a newer connection replaced this tab. */
  blocked?: "teamup_updated" | "replaced" | "room_too_old";
  snapshot?: RoomSnapshot;
  live?: LiveSnapshot;
  selectedChannelID?: string;
  messages: Message[];
  messageChange?: MessageChange;
  inbox?: InboxView;
  unreadEntry?: UnreadEntry;
  /** False from entering a channel until its unread entry is captured from the unread summary; nothing in it is Seen before. */
  entryCaptured?: boolean;
  channelCreation?: {state: "sending" | "uncertain"; name: string; description?: string; message: Text};
  olderCursor?: number;
  hasMore: boolean;
  loadingOlder: boolean;
  hasNewer?: boolean;
  loadingNewer?: boolean;
  newerCount?: number;
  submission?: {state: "sending" | "uncertain"; message: Text; progress?: {loaded: number; total?: number}};
  messageSubmissions?: Record<string, {state: "sending" | "uncertain"; message: Text}>;
  /** Open question batches waiting for the human's answer; undefined until read. */
  questionCount?: number;
  /** Bumped whenever a question batch copy changes, so views re-read their lists. */
  questionRevision?: number;
  /** Moves once for each question event that can concern the person; the Questions lists read their first page again on it. */
  questionListRevision?: number;
  /**
   * Advances once for every batch of new messages the room told this tab about and it read, in any channel, and when one it knew
   * turned out to be deleted. Mentions, For you and Questions read again when it moves.
   */
  messageFeedRevision?: number;
  /** The newest sequence among the messages read that way; a list that reads again reads up to it, not up to the snapshot's older watermark. */
  messageFeedHead?: number;
  /** Personal-list catch-up boundary: a new stream generation or an explicit room resync. */
  personalRefreshRevision?: number;
  /** A background read failed and older data is still shown. Cleared by the next read of the same thing, or by Refresh. */
  outOfDate?: boolean;
  /** Marking messages as read failed: the sentence for why, shown with Try again; "retrying" while that request runs. */
  readMarks?: {reason: Text; retrying: boolean};
}
