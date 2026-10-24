export type ConnectionState = "connecting" | "connected" | "reconnecting" | "disconnected";
export type HumanStatusState = "available" | "busy" | "away";
export interface HumanStatus {state: HumanStatusState; automatic: boolean; updated_at: string}

export interface Member {
  id: string;
  kind: "human" | "agent" | string;
  display_name: string;
  description?: string;
  membership: "active" | "dismissed";
  /** Whether the member is connected; the server decides it. */
  presence: "online" | "offline";
  /** An agent's last observed state; null for humans and for offline agents with nothing retained. */
  activity: MemberActivity | null;
  human_status?: HumanStatus | null;
  /** An agent's retained runtime items; null for humans or when none is retained. */
  runtime: MemberRuntime | null;
  delivery_paused: boolean;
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

export interface MemberActivity {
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

/** A member's one dismissal and the cleanup it owes. Dismissal is final. */
export interface Dismissal {
  dismissal_id: string;
  member_id: string;
  kind: "dismiss" | "leave" | "legacy";
  created_at: string;
  options: {delete_native_session: boolean} | null;
  cleanup: {state: "pending" | "proved" | "partial" | "none" | "not_recorded"};
}

export interface DismissBody {
  expected_revision: number;
  confirm: true;
  options: {delete_native_session: boolean};
  idempotency_key: string;
}

export interface Channel {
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
  runtime: {state: string; idle_grace_active: boolean};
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
  component_kind?: "service" | "connector" | "client";
  service_id?: string;
  manifest_path?: string;
  observed_version?: string;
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

export interface ServiceOperation {
  id: string;
  version: number;
  description: string;
  destructive: boolean;
  allowed_callers: Array<"operator" | "agent">;
  input_schema: Record<string, unknown>;
  result_schema: Record<string, unknown>;
}

export interface ServiceView {
  service_id: string;
  plugin_id: string;
  enablement_revision: number;
  runtime_state: string;
  availability: string;
  operations: ServiceOperation[];
  published_at?: string;
  fresh_until?: string;
  fresh: boolean;
}

export type ServiceCommandState = "accepted" | "dispatched" | "succeeded" | "failed" | "outcome_unknown" | "cancelled" | "cancelling" | "forced";

export interface ServiceCommand {
  creation_sequence: number;
  command_id: string;
  service_id: string;
  operation_id: string;
  operation_version: number;
  destructive: boolean;
  arguments: Record<string, unknown>;
  requester_role: string;
  requester_member_id?: string;
  state: ServiceCommandState;
  revision: number;
  created_at: string;
  updated_at: string;
  dispatched_at?: string;
  terminal_at?: string;
  terminal_code?: string;
  terminal_summary?: string;
  result?: Record<string, unknown>;
}

export interface WorkerBindingSummary {
  binding_id: string;
  origin_command_id: string;
  revision: number;
  binding_state: string;
  pause_state: "none" | "fencing" | "pausing" | "paused" | "resuming" | "error";
  profile_id: string;
  member_id: string | null;
  effective_settings?: {
    model: string | null;
    reasoning_effort: string | null;
    observed_at: string;
  };
  conversation_state: string;
  controller_state: string;
  turn_state: string;
  attachment_state: string;
  availability_code: string;
  availability_observed_at: string | null;
  created_at: string;
  updated_at: string;
  last_acquired_at: string | null;
  last_released_at: string | null;
  last_online_at: string | null;
  last_failure_at: string | null;
  process_summary?: ProcessSummary;
  /** What the manager says this binding's conversation can do (AT-71 §5.1); absent or false means Steer is not offered. */
  conversation_capabilities?: {steer: boolean};
}

export interface ProcessSummary {processes:number;unclassified:number;helpers:number;scanned_at:string;scan_age_seconds:number;stale_after_seconds:number;oldest_non_helper?:{argv0:string;elapsed_seconds:number}}
export interface ProcessPreview {text:string;truncated:boolean;full_bytes:number}
export interface WorkerProcess {pid:number;start_time:string;elapsed_seconds:number;argv:ProcessPreview;cwd:ProcessPreview;relation:"descendant"|"escaped";class:"process"|"unclassified"|"helper"}
export interface WorkerProcessPage {scan_id:string;scanned_at:string;os:string;baseline_version:string|null;rows:WorkerProcess[];unreadable:number;totals:{processes:number;unclassified:number;helpers:number};next_cursor:string|null;has_more:boolean;classification_summary?:string;too_large?:{bytes:number;budget:number}}

export interface Message {
  id: string;
  accepted_sequence: number;
  sender_member_id: string;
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
  /** Present only in search results. */
  search_excerpt?: SearchExcerpt;
  /** The message's structured questions for one answerer, or null. */
  question_batch?: QuestionBatch | null;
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
export type QuestionBatchState = "open" | "answered" | "withdrawn";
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
  reply_status: "sent" | "asker_unavailable" | null;
  reply_message_id: string | null;
}
/** A submit or withdraw result; reply fields only for answered. */
export interface QuestionBatchResult {
  message_id: string;
  state: "answered" | "withdrawn";
  sequence: number;
  reply_status?: "sent" | "asker_unavailable";
  reply_message_id?: string | null;
}
/** One page of the caller's own answerer queue, oldest first. */
export interface QuestionBatchPage { items: Message[]; next_after_sequence: number; has_more: boolean; total: number }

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
export interface DeliveryFence {
  member_id: string;
  state: "released" | "fenced";
  revision: number;
  operation_token?: string;
}
export interface FenceResult { fence: DeliveryFence; replayed: boolean }

export type ClosedReason = "recipient_dismissed" | "channel_deleted";
/** One recipient's read state. The message's list is null before read tracking began ("not tracked"). */
export interface ReadState {
  member_id: string;
  state: "unread" | "acknowledged" | "closed";
  /** First time the recipient's client presented the message (metadata, not a state). */
  seen_at?: string;
  acknowledged_at?: string;
  closed_reason?: ClosedReason;
  closed_at?: string;
  replied_at?: string | null;
  reply_state?: "reminded" | "notified" | "replied" | null;
}
export interface DeliveryClosedNotice {
  id: string;
  sequence: number;
  kind: "delivery_closed";
  created_at: string;
  state: "unread" | "acknowledged";
  acknowledged_at?: string;
  body: {message_id: string; channel_id: string; channel_name: string; recipient_member_id: string; recipient_label: string;
    closed_reason: ClosedReason; excerpt: string; excerpt_of_bytes: number};
}
export interface ReplyRequestedNotice {
  id: string; sequence: number; kind: "reply_requested"; created_at: string; state: "unread" | "acknowledged"; acknowledged_at?: string;
  body: {message_id: string; channel_id: string; channel_name: string; sender_member_id: string; sender_label: string;
    reply_by: string; excerpt: string; text_bytes: number};
}
export interface ReplyOverdueNotice {
  id: string; sequence: number; kind: "reply_overdue"; created_at: string; state: "unread" | "acknowledged"; acknowledged_at?: string;
  body: {message_id: string; channel_id: string; channel_name: string; recipient_member_id: string; recipient_label: string;
    reply_by: string; excerpt: string; text_bytes: number; reminded: boolean; read_state: "unread" | "read";
    presence: "online" | "offline"; paused: boolean; activity_status: "idle" | "busy" | "waiting" | "unavailable" | "unknown";
    activity_reason: string | null; activity_observed_at: string | null};
}
export type Notice = DeliveryClosedNotice | ReplyRequestedNotice | ReplyOverdueNotice;
export interface InboxPage {
  messages: Message[];
  notices: Notice[];
  has_more: boolean;
  next_after_sequence: number;
  unread_total: number;
  unread_priority: number;
  unread_notices: number;
}
export interface AcknowledgeResponse {
  items: Array<{id: string; state: "acknowledged" | "closed" | "not_found"; seen_at?: string; acknowledged_at?: string; closed_reason?: ClosedReason}>;
}
/** The human's own unread mailbox: totals, per-channel message counts, and unread notices. */
export interface InboxView {
  unreadTotal: number;
  unreadPriority: number;
  unreadNotices: number;
  byChannel: Record<string, number>;
  firstUnread?: Record<string, {id: string; sequence: number}>;
  notices: Notice[];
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
export type MessageChangeReason = "live" | "resync" | "older" | "channel" | "read-state";
export interface MessageChange { reason: MessageChangeReason; serial: number }

export interface RoomView {
  attachmentRevision?: number;
  connection: ConnectionState;
  error?: string;
  /** A user-requested reconnect is pending until its replacement stream proves live. */
  retrying?: boolean;
  connectionIssue?: "unreachable" | "response";
  /** The last failed reconnect was explicitly requested by the user. */
  userRetryFailed?: boolean;
  snapshot?: RoomSnapshot;
  live?: LiveSnapshot;
  selectedChannelID?: string;
  messages: Message[];
  messageChange?: MessageChange;
  inbox?: InboxView;
  unreadEntry?: UnreadEntry;
  noticeActions?: Record<string, string>;
  memberActions?: Record<string, {state: "sending" | "uncertain"; message: string}>;
  channelCreation?: {state: "sending" | "uncertain"; name: string; description?: string; message: string};
  olderCursor?: number;
  hasMore: boolean;
  loadingOlder: boolean;
  submission?: {state: "sending" | "uncertain"; message: string; progress?: {loaded: number; total?: number}};
  messageSubmissions?: Record<string, {state: "sending" | "uncertain"; message: string}>;
  /** Open question batches waiting for the human's answer; undefined until read. */
  questionCount?: number;
  /** Bumped whenever a question batch copy changes, so views re-read their lists. */
  questionRevision?: number;
  /**
   * Advances once for every batch of new messages the room told this tab about and it read, in any channel, and when one it knew
   * turned out to be deleted (AT-134). Mentions, For you and Questions read again when it moves.
   */
  messageFeedRevision?: number;
  /** The newest sequence among the messages read that way; a list that reads again reads up to it, not up to the snapshot's older watermark. */
  messageFeedHead?: number;
  /** A background read failed and older data is still shown (AT-144 D1). Cleared by the next read of the same thing, or by Refresh. */
  outOfDate?: boolean;
  /** Marking messages as read failed (AT-144 D1): the sentence for why, shown with Try again; "retrying" while that request runs. */
  readMarks?: {reason: string; retrying: boolean};
}
