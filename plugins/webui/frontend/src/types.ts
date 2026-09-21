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
  availability: AgentAvailability;
  work_state: string;
  published_at: string;
  fresh_until: string;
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

export interface RoomView {
  connection: ConnectionState;
  error?: string;
  snapshot?: RoomSnapshot;
  live?: LiveSnapshot;
  selectedChannelID?: string;
  messages: Message[];
  olderCursor?: number;
  hasMore: boolean;
  loadingOlder: boolean;
}
