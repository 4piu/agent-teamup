export type ConnectionState = "connecting" | "connected" | "reconnecting" | "disconnected";

export interface Member {
  id: string;
  kind: "human" | "agent" | string;
  display_name: string;
  description?: string;
  status: string;
  revision: number;
  created_at: string;
  updated_at: string;
  dismissed_at?: string;
  last_online_at?: string;
  online: boolean;
  profile?: string;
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

export interface AgentAvailability {
  state: string;
  reason_code?: string;
  summary?: string;
  evidence_at: string;
  retry_at?: string;
}

export interface AgentStatus {
  member_id: string;
  methods: AgentMethod[];
  availability: AgentAvailability;
  work_state: string;
  published_at: string;
  fresh_until: string;
}

export interface AgentMethod {
  method_id: string;
  contract_version: number;
  display_label: string;
  arguments_schema: Record<string, unknown>;
  result_schema?: Record<string, unknown>;
  maximum_arguments_bytes: number;
  success_boundary: string;
}

export interface LiveMember {
  member_id: string;
  online: boolean;
  agent_status?: AgentStatus;
}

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
  caller: {role: string; member_id?: string; inbox_cursor?: number};
  live: LiveSnapshot;
}

export interface Message {
  id: string;
  accepted_sequence: number;
  sender_member_id: string;
  channel_id: string;
  recipient_member_ids: string[];
  content: {format: string; text: string};
  importance: string;
  reply_to_message_id?: string;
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
  method_id: string;
  contract_version: number;
  arguments: Record<string, unknown>;
  state: DeliveryState;
  revision: number;
  created_at: string;
  updated_at: string;
  started_at?: string;
  terminal_at?: string;
  terminal_code?: string;
  terminal_summary?: string;
  result?: Record<string, unknown>;
}

export interface DeliveryPage {
  deliveries: Delivery[];
  through_creation_sequence: number;
  next_after_creation_sequence?: number | null;
}

export interface DeliveryMethodRequest {
  method_id: string;
  contract_version: number;
  arguments: Record<string, unknown>;
}

export interface MessageCreateRequest {
  channel_id: string;
  recipient_member_ids: string[];
  importance: "low" | "normal" | "high" | "critical";
  content: {format: "text/plain"; text: string};
  reply_to_message_id?: string;
  agent_delivery?: DeliveryMethodRequest;
  offline_agent_behavior?: "reject" | "inbox_only";
}

export interface MessageAdmissionResponse {
  message: Message;
  initial_deliveries: Array<{
    id: string;
    creation_sequence: number;
    recipient_member_id: string;
    method_id: string;
    contract_version: number;
    arguments: Record<string, unknown>;
    initial_state: "pending";
  }>;
  idempotency_replayed: boolean;
}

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
  olderCursor?: number;
  hasMore: boolean;
  loadingOlder: boolean;
  submission?: {state: "sending" | "uncertain"; message: string};
  deliveryNotice?: string;
}
