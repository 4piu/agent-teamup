// Test fixture for the JUMPTO and PAGEPATHS tests: a room served by route, with a request log.
import {answerBatch} from "./batch-fake";
import {HTTPError, type EventSourceLike, type RoomTransport} from "./state";
import type {InboxView, LiveSnapshot, Message, RoomSnapshot} from "./types";

export const me = "mem_me";
export const channelA = "chn_a", channelB = "chn_b";
export const at = "2026-01-01T00:00:00Z";

export function message(sequence: number, channel = channelA, patch: Partial<Message> = {}): Message {
  return {id: `msg_${channel}_${sequence}`, accepted_sequence: sequence, sender_member_id: "mem_other", channel_id: channel, recipient_member_ids: [me], content: {format: "text/plain", text: `m${sequence}`}, priority: "normal", created_at: at, read_state: [], reply_to_message_id: null, attachments: [], ...patch};
}

class Source implements EventSourceLike {
  onopen: (() => void) | null = null; onerror: (() => void) | null = null; onmessage: (() => void) | null = null;
  private readonly listeners = new Map<string, Array<(event: MessageEvent<string>) => void>>();
  addEventListener(type: string, listener: (event: MessageEvent<string>) => void): void { this.listeners.set(type, [...(this.listeners.get(type) ?? []), listener]); }
  close(): void { /* nothing to release */ }
  emit(type: string, value: unknown): void { for (const listener of this.listeners.get(type) ?? []) listener({data: JSON.stringify(value)} as MessageEvent<string>); }
}

export interface UnreadSummary {through_sequence: number; total: number; urgent: number; channels: Array<{channel_id: string; unread: number; first_unread_message_id: string; first_unread_sequence: number}>}
export const noUnread: UnreadSummary = {through_sequence: 0, total: 0, urgent: 0, channels: []};

/** Serves messages by channel (ascending), the snapshot, single messages and the unread summary; logs every request. */
export class PathsRoom implements RoomTransport {
  readonly requests: string[] = [];
  readonly sources: Source[] = [];
  readonly timers: Array<{callback: () => void; cancelled: boolean; delay: number}> = [];
  readonly channels = new Map<string, Message[]>();
  unread: UnreadSummary = noUnread;
  /** A path prefix mapped to the status the room answers with; one-shot when `once`. */
  readonly failing = new Map<string, number>();
  members: RoomSnapshot["members"] = [{id: me, kind: "human", display_name: "Me", avatar_seed: null, membership: "active", authority_epoch: 1, presence: "online", runtime: null, activity: null, worker: null, last_online_at: null, control_mode: null, revision: 1, created_at: at, updated_at: at} as RoomSnapshot["members"][number]];
  extra = new Map<string, (path: string, init?: RequestInit) => unknown>();

  constructor(channels: Record<string, Message[]>) { for (const [id, list] of Object.entries(channels)) this.channels.set(id, list); }

  through(): number { return Math.max(0, ...[...this.channels.values()].flat().map(m => m.accepted_sequence)); }
  snapshot(): RoomSnapshot {
    const live: LiveSnapshot = {members: [], runtime: {state: "ready"}} as unknown as LiveSnapshot;
    return {project: {project_id: "prj_test"}, through_sequence: this.through(), members: this.members, live,
      channels: [...this.channels.keys()].map(id => ({kind: "room", id, name: id.slice(4), global: id === channelA, status: "active", revision: 1, created_at: at, updated_at: at})),
      cohorts: [], room_instructions: {room_id: "room_test", text: "", revision: 0, author_role: null, author_member_id: null, updated_at: null}, instructions: [], caller: {role: "operator", member_id: me}} as unknown as RoomSnapshot;
  }
  count(pattern: RegExp): number { return this.requests.filter(path => pattern.test(path)).length; }
  since(mark: number): string[] { return this.requests.slice(mark); }

  async fetchJSON<T>(path: string, init?: RequestInit): Promise<T> {
    this.requests.push(path);
    for (const [prefix, status] of this.failing) if (path.startsWith(prefix)) { this.failing.delete(prefix); throw new HTTPError(status, {error: {message: "refused"}}); }
    for (const [prefix, handler] of this.extra) if (path.startsWith(prefix)) return handler(path, init) as T;
    if (path === "/api/v1/snapshot") return this.snapshot() as T;
    if (path === "/api/v1/hosts") return {hosts: []} as T;
    const memberRead = /^\/api\/v1\/members\/(mem_[^/?]+)$/.exec(path);
    if (memberRead) return {...this.members[0], id: memberRead[1]} as T;
    if (/\/question-batches\?/.test(path)) {
      const open = path.includes("state=open");
      return {items: [], next_after_sequence: 0, next_before_sequence: 0, has_more: false, total: open ? 0 : null} as T;
    }
    if (path.startsWith("/api/v1/workers/open-commands")) return {items: [], has_more: false} as T;
    if (path.startsWith(`/api/v1/members/${me}/unread`)) return this.unread as T;
    if (path.startsWith(`/api/v1/members/${me}/inbox`)) return {messages: [], has_more: false, next_after_sequence: 0, unseen_total: 0, unseen_urgent: 0} as T;
    const batch = await answerBatch(path, (id) => {
      const found = [...this.channels.values()].flat().find(m => m.id === id);
      if (!found) throw new HTTPError(404, {error: {message: "No such message."}});
      return found;
    });
    if (batch) return batch as T;
    const one = /^\/api\/v1\/messages\/([^/?]+)$/.exec(path);
    if (one) {
      const found = [...this.channels.values()].flat().find(m => m.id === decodeURIComponent(one[1]));
      if (!found) throw new HTTPError(404, {error: {message: "No such message."}});
      return found as T;
    }
    if (path.startsWith("/api/v1/messages?")) {
      const query = new URLSearchParams(path.slice(path.indexOf("?") + 1));
      const list = this.channels.get(query.get("channel_id") ?? "") ?? [], limit = Number(query.get("limit") ?? 40);
      if (query.has("after_sequence")) {
        const rest = list.filter(m => m.accepted_sequence > Number(query.get("after_sequence")));
        return {messages: rest.slice(0, limit), has_more: rest.length > limit, next_after_sequence: rest.slice(0, limit).at(-1)?.accepted_sequence ?? 0} as T;
      }
      const upto = list.filter(m => m.accepted_sequence <= Number(query.get("at_or_before_sequence") ?? Infinity));
      const page = upto.slice(-limit);
      return {messages: page, has_more: upto.length > page.length, next_at_or_before_sequence: upto.length > page.length ? page[0].accepted_sequence - 1 : null} as T;
    }
    return undefined as T;
  }
  events(path: string): EventSourceLike { void path; const source = new Source(); this.sources.push(source); return source; }
  later(callback: () => void, delay: number): number { this.timers.push({callback, cancelled: false, delay}); return this.timers.length - 1; }
  cancelLater(handle: number): void { this.timers[handle].cancelled = true; }
  /** Runs every timer that is due (all of them: the tests don't wait). */
  runTimers(): void { for (const timer of this.timers) if (!timer.cancelled) { timer.cancelled = true; timer.callback(); } }
  emit(type: string, value: unknown): void { this.sources.at(-1)!.emit(type, value); }
  durable(sequence: number, event_type: string, resource_type: string, resource_id: string, extra: Record<string, unknown> = {}): void {
    this.emit("durable.event", {sequence, event_type, resource_type, resource_id, ...extra});
  }
}

export const settle = async (turns = 24) => { for (let index = 0; index < turns; index++) await Promise.resolve(); };
export const range = (from: number, to: number, channel = channelA): Message[] => Array.from({length: to - from + 1}, (_, index) => message(from + index, channel));
export type { InboxView };
