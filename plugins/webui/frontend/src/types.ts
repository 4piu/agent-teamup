export type ConnectionState = "connecting" | "connected" | "reconnecting" | "disconnected";

export interface Member {
  id: string;
  kind: "human" | "agent" | string;
  display_name: string;
  description?: string;
  membership: "active" | "dismissed";
  status: "idle" | "busy" | "unavailable" | "offline" | "unknown" | "online";
  delivery_paused: boolean;
  reason: Reason | null;
  observed_at: string | null;
  control_mode: "byoc" | "managed" | null;
  revision: number;
  authority_epoch: number;
  created_at: string;
  updated_at: string;
  dismissed_at?: string;
  last_online_at: string | null;
  profile?: string;
}

/** A member's one dismissal and the cleanup it owes. Dismissal is final. */
export interface Dismissal {
  dismissal_id: string;
  member_id: string;
  kind: "dismiss" | "leave" | "legacy";
  created_at: string;
  options: {delete_native_session: boolean} | null;
  cleanup: {state: "pending" | "none" | "not_recorded"};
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

export interface Reason { code: string; summary: string; retry_at: string | null }
export interface PriorityResult { action: "none" | "steer" | "interrupt"; outcome: "not_attempted" | "applied" | "not_applied" | "unknown"; reason: Reason | null }
export type LiveMember = Member;

export interface LiveSnapshot {
  members: LiveMember[];
  runtime: {state: string; idle_grace_active: boolean};
}

export interface RoomSnapshot {
  project: {project_id: string};
  send_wait_timeout_ms: number;
  through_sequence: number;
  members: Member[];
  channels: Channel[];
  cohorts: Array<{channel_id: string; member_ids: string[]}>;
  instructions: Instruction[];
  enabled_services?: Array<{service_id: string; plugin_id: string; revision: number}>;
  caller: {role: string; member_id?: string; inbox_cursor?: number};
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

export type ServiceCommandState = "accepted" | "dispatched" | "succeeded" | "failed" | "outcome_unknown" | "cancelled";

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
}

export interface Message {
  id: string;
  accepted_sequence: number;
  sender_member_id: string;
  channel_id: string;
  recipient_member_ids: string[];
  content: {format: string; text: string};
  priority: "normal" | "priority";
  reply_to_message_id?: string | null;
  created_at: string;
}

export interface MessagePage {
  messages: Message[];
  has_more: boolean;
  next_at_or_before_sequence?: number | null;
}

export type DeliveryState = "pending" | "executing" | "succeeded" | "failed" | "outcome_unknown" | "cancelled";

export interface Delivery {
  id: string;
  creation_sequence: number;
  message_id: string;
  recipient_member_id: string;
  predecessor_delivery_id?: string;
  priority: "normal" | "priority";
  state: DeliveryState;
  revision: number;
  created_at: string;
  updated_at: string;
  started_at?: string;
  terminal_at?: string;
  reason: Reason | null;
}

export interface DeliveryPage {
  deliveries: Delivery[];
  through_creation_sequence: number;
  next_after_creation_sequence?: number | null;
}

export interface MessageCreateRequest {
  channel_id: string;
  recipient_member_ids: string[];
  priority: "normal" | "priority";
  content: {format: "text/plain"; text: string};
  reply_to_message_id: string | null;
  selector_provenance: Record<string, unknown> | null;
}

export interface RecipientResult {
  recipient_member_id: string;
  delivery_id: string | null;
  disposition: "inbox" | "queued" | "accepted" | "steered" | "interrupted" | "failed" | "cancelled" | "awaiting_receipt" | "outcome_unknown";
  queue_location: "teamup" | "native" | null;
  priority_result: PriorityResult | null;
  recipient: Member;
  reason: Reason | null;
}
export interface MessageAdmissionResponse {
  message: Message;
  recipient_results: RecipientResult[];
  idempotency_replayed: boolean;
}
export interface ClearQueueResult {
  member_id: string;
  cancelled_delivery_ids: string[];
  cancelled_count: number;
  excluded_executing_count: number;
  idempotency_replayed: boolean;
}
export interface DeliveryFence {
  member_id: string;
  state: "released" | "fenced";
  revision: number;
  operation_token?: string;
}
export interface FenceResult { fence: DeliveryFence; cancelled_deliveries: number; replayed: boolean }
export interface RedeliveryResponse {
  delivery: Delivery;
  idempotency_replayed: boolean;
}

export interface RoomView {
  connection: ConnectionState;
  error?: string;
  snapshot?: RoomSnapshot;
  live?: LiveSnapshot;
  selectedChannelID?: string;
  messages: Message[];
  deliveries: Record<string, Delivery[]>;
  recipientResults?: Record<string, RecipientResult[]>;
  redeliverySubmissions?: Record<string, {state: "sending" | "uncertain"; message: string}>;
  memberActions?: Record<string, {state: "sending" | "uncertain"; message: string}>;
  channelCreation?: {state: "sending" | "uncertain"; name: string; description?: string; message: string};
  clearResults?: Record<string, ClearQueueResult>;
  olderCursor?: number;
  hasMore: boolean;
  loadingOlder: boolean;
  submission?: {state: "sending" | "uncertain"; message: string};
  messageSubmissions?: Record<string, {state: "sending" | "uncertain"; message: string}>;
  deliveryNotice?: string;
  deliveryNoticeMessageID?: string;
}
