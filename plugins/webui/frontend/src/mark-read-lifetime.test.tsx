// @vitest-environment jsdom
import {act, useState} from "react";
import {createRoot} from "react-dom/client";
import {useChannelMarkRead, ChannelMarkReadNotice, MarkEverythingDialog} from "./mark-read";
import {describe, expect, it, vi, afterEach} from "vitest";
import {readReceipts, unreadFor} from "./composition";
import {goneTextFn, serverTextFn, unreachableTextFn} from "./failure";
import {createBrowserTransport, HTTPError, initialChannel, mergeReadState, readBound, RoomController, TransportResponseLostError, type EventSourceLike, type RoomTransport} from "./state";
import type {SeenResponse, LiveSnapshot, Member, Message, MessageAdmissionResponse, MessageCreateRequest, MessagePage, QuestionBatch, QuestionBatchPage, QuestionBatchResult, RoomSnapshot, UnreadSummary} from "./types";
import {batch} from "./question-fixtures";

class FakeSource implements EventSourceLike {
  onopen: (() => void) | null = null;
  onerror: (() => void) | null = null;
  onmessage: (() => void) | null = null;
  closed = false;
  private readonly listeners = new Map<string, Array<(event: MessageEvent<string>) => void>>();
  addEventListener(type: string, listener: (event: MessageEvent<string>) => void): void {
    this.listeners.set(type, [...(this.listeners.get(type) ?? []), listener]);
  }
  close(): void { this.closed = true; }
  emit(type: string, value: unknown): void {
    const event = {data: JSON.stringify(value)} as MessageEvent<string>;
    for (const listener of this.listeners.get(type) ?? []) listener(event);
  }
}

class FakeTransport implements RoomTransport {
  readonly requests: string[] = [];
  readonly calls: Array<{path: string; init?: RequestInit}> = [];
  readonly sources: FakeSource[] = [];
  readonly timers: Array<{callback: () => void; cancelled: boolean; delay: number}> = [];
  responses: unknown[] = [];
  messageResponses: unknown[] = [];
  channelResponses: unknown[] = [];
  // Mailbox routes answer from their own queues so the room's ordered
  // snapshot/history responses stay as written. Empty queues fall back to an
  // empty inbox, an all-Seen response and a recorded use.
  inboxResponses: unknown[] = [];
  messageReads = new Map<string, unknown[]>();
  memberReads = new Map<string, unknown[]>();
  seenResponses: unknown[] = [];
  seenThroughResponses: unknown[] = [];
  activityResponses: unknown[] = [];
  async fetchJSON<T>(path: string, init?: RequestInit): Promise<T> {
    this.requests.push(path);
    this.calls.push({path, init});
    if (path === "/api/v1/hosts") return {hosts:[]} as T;
    // AT-470: the page reads its configuration when it starts; the answer is its own so the ordered queues stay as written.
    if (path === "/api/v1/config" && (init?.method ?? "GET") === "GET") return {revision: "r1", templates: {}, plugins: {}, problems: [], entries: []} as T;
    if (path.startsWith("/api/v1/workers/open-commands")) return {items:[],has_more:false} as T;
    if (path === "/api/v1/channels" && init?.method === "POST" && this.channelResponses.length > 0) {
      const value = this.channelResponses.shift();
      if (value instanceof Error) throw value;
      return value as T;
    }
    const next = (queue: unknown[], fallback: () => unknown): T => {
      const value = queue.length > 0 ? queue.shift() : fallback();
      if (value instanceof Error) throw value;
      return value as T;
    };
    if (/^\/api\/v1\/members\/[^/]+\/unread$/.test(path)) return next(this.inboxResponses, () => ({through_sequence: 0, total: 0, urgent: 0, channels: []}));
    if (/^\/api\/v1\/members\/[^/]+\/inbox:seen$/.test(path)) {
      return next(this.seenResponses, () => ({items: (JSON.parse(String(init?.body)) as {ids: string[]}).ids.map((id) => ({id, state: "seen", seen_at: "2026-01-01T00:00:09Z"}))}));
    }
    if (/^\/api\/v1\/members\/[^/]+\/inbox:seen-through$/.test(path)) return next(this.seenThroughResponses, () => ({seen: 0}));
    if (this.memberReads.has(path)) return next(this.memberReads.get(path)!, () => undefined);
    if (path === "/api/v1/session:use") return next(this.activityResponses, () => undefined);
    const messageRead = /^\/api\/v1\/messages\/([^/?]+)$/.exec(path);
    if (messageRead && (init?.method ?? "GET") === "GET") {
      const queue = this.messageReads.get(decodeURIComponent(messageRead[1]));
      if (!queue || queue.length === 0) throw new Error("unexpected message read");
      return next(queue, () => undefined);
    }
    if (path === "/api/v1/messages" && init?.method === "POST") {
      if (this.messageResponses.length === 0) throw new Error("unexpected message mutation");
      const value = this.messageResponses.shift();
      if (value instanceof Error) throw value;
      return value as T;
    }
    if (this.responses.length === 0) throw new Error("unexpected fetch");
    const value = this.responses.shift();
    if (value instanceof Error) throw value;
    return value as T;
  }
  events(path: string): FakeSource {
    this.requests.push(path);
    const source = new FakeSource();
    this.sources.push(source);
    return source;
  }
  later(callback: () => void, delay: number): number {
    this.timers.push({callback, cancelled: false, delay});
    return this.timers.length - 1;
  }
  cancelLater(handle: number): void { this.timers[handle].cancelled = true; }
  runTimer(index: number): void { if (!this.timers[index].cancelled) this.timers[index].callback(); }
  private readonly ran = new Set<number>();
  /** Runs the newest waiting timer that was set for this delay. */
  runDelay(delay: number): void {
    for (let index = this.timers.length - 1; index >= 0; index--) {
      if (this.ran.has(index) || this.timers[index].cancelled || this.timers[index].delay !== delay) continue;
      this.ran.add(index); this.timers[index].callback(); return;
    }
    throw new Error(`no waiting timer for ${delay} ms`);
  }
  /** Runs every timer that is waiting now, including those it starts. */
  runPending(): void {
    for (let index = 0; index < this.timers.length; index++) {
      if (this.ran.has(index) || this.timers[index].cancelled) continue;
      this.ran.add(index); this.timers[index].callback();
    }
  }
}

const live = (state = "ready"): LiveSnapshot => ({members: [], runtime: {state}});
const snapshot = (through: number, liveState = "ready"): RoomSnapshot => ({
  project: {project_id: "prj_test"}, through_sequence: through,
  members: [{id: "mem_human", kind: "human", display_name: "Boss", avatar_seed: null, membership:"active", authority_epoch:1, presence:"online", runtime: null, activity:null,worker:null, last_online_at:null, control_mode:null, revision:1, created_at:"2026-01-01T00:00:00Z", updated_at:"2026-01-01T00:00:00Z"}],
  channels: [
    {kind: "room", id: "chn_global", name: "global", global: true, status: "active", revision: 1, created_at: "2026-01-01T00:00:00Z", updated_at: "2026-01-01T00:00:00Z"},
    {kind: "room", id: "chn_build", name: "build", global: false, status: "active", revision: 1, created_at: "2026-01-01T00:00:00Z", updated_at: "2026-01-01T00:00:00Z"}
  ], cohorts: [], room_instructions: {room_id:"room_test",text:"",revision:0,author_role:null,author_member_id:null,updated_at:null}, instructions: [], caller: {role: "operator", member_id: "mem_human"}, live: live(liveState)
});
const page = (sequence: number, hasMore = false, next?: number): MessagePage => ({
  messages: [{id: `msg_${sequence}`, accepted_sequence: sequence, sender_member_id: "mem_human", channel_id: "chn_global", recipient_member_ids: [], content: {format: "text/plain", text: String(sequence)}, priority: "normal", created_at: "2026-01-01T00:00:00Z"}],
  has_more: hasMore, next_at_or_before_sequence: next
});
/** The unread summary the room would answer for these messages (each one unread for the caller). */
const inbox = (patch: {messages?: Message[]; [ignored: string]: unknown} = {}): UnreadSummary => {
  const channels = new Map<string, {channel_id: string; unread: number; first_unread_message_id: string; first_unread_sequence: number}>();
  for (const message of patch.messages ?? []) {
    const entry = channels.get(message.channel_id);
    if (!entry) channels.set(message.channel_id, {channel_id: message.channel_id, unread: 1, first_unread_message_id: message.id, first_unread_sequence: message.accepted_sequence});
    else { entry.unread++; if (message.accepted_sequence < entry.first_unread_sequence) { entry.first_unread_sequence = message.accepted_sequence; entry.first_unread_message_id = message.id; } }
  }
  const messages = patch.messages ?? [];
  return {through_sequence: 0, total: messages.length, urgent: messages.filter(message => message.priority === "urgent").length, channels: [...channels.values()]};
};
const settle = async () => { for (let index = 0; index < 12; index++) await Promise.resolve(); };



// Keep the real request/controller, channel hook, notices, dialog state and buttons.
// Native dialog focus/portals are outside this cutoff-identity regression.
vi.mock("./ui", async original => ({...await original<typeof import("./ui")>(),
  Dialog: ({children}: {children: import("react").ReactNode}) => <div role="dialog">{children}</div>,
}));

it.each([false, true])("replacing a failed channel action uses a fresh cutoff (explicit dismissal = %s)", async (dismissFirst) => {
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  const transport = new FakeTransport();
  transport.responses = [snapshot(9), {messages: [], has_more: false}];
  const summary = (through: number): UnreadSummary => ({through_sequence: through, total: 1, urgent: 0,
    channels: [{channel_id: "chn_global", unread: 1, first_unread_message_id: "msg_2", first_unread_sequence: 2}]});
  transport.inboxResponses = [summary(7)];
  transport.seenThroughResponses = [new TransportResponseLostError(), {seen: 0}, {seen: 0}];
  const controller = new RoomController(transport), host = document.createElement("div");
  document.body.append(host); const root = createRoot(host);
  function View() {
    const mark = useChannelMarkRead(id => controller.captureMarkRequest(id), request => controller.sendMarkRequest(request));
    return <><button onClick={() => void mark.start("chn_global")}>Mark global</button><button onClick={() => void mark.start("chn_build")}>Mark build</button>
      <ChannelMarkReadNotice state={mark.state} label="# global" retry={() => void mark.retry()} dismiss={mark.dismiss}/></>;
  }
  const click = async (label: string) => act(async () => { [...host.querySelectorAll("button")].find(element => element.textContent === label)!.click(); await settle(); });
  try {
    await controller.start(); await settle(); await act(async () => root.render(<View/>));
    await click("Mark global"); expect(host.textContent).toContain("Try again");
    if (dismissFirst) await act(async () => { host.querySelector<HTMLButtonElement>('button[aria-label="Dismiss mark-as-read error"]')!.click(); await settle(); });
    await click("Mark build"); expect(host.textContent).not.toContain("Try again");
    transport.inboxResponses = [summary(9)]; await controller.refreshInbox();
    await click("Mark global");
    const bodies = transport.calls.filter(call => call.path.endsWith("/inbox:seen-through")).map(call => JSON.parse(String(call.init?.body)));
    expect(bodies.map(body => body.channel_id)).toEqual(["chn_global", "chn_build", "chn_global"]);
    expect(bodies[2].through_sequence).toBe(9);
  } finally { act(() => root.unmount()); controller.stop(); host.remove(); vi.unstubAllGlobals(); }
});

it.each([false, true])("closing a global action starts a fresh cutoff (answer before close = %s)", async (answerFirst) => {
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  let reject!: (error: Error) => void;
  const pending = new Promise((_, fail) => { reject = fail; });
  const transport = new FakeTransport();
  transport.responses = [snapshot(8), {messages: [], has_more: false}];
  const summary = (through: number): UnreadSummary => ({through_sequence: through, total: 1, urgent: 0,
    channels: [{channel_id: "chn_global", unread: 1, first_unread_message_id: "msg_2", first_unread_sequence: 2}]});
  transport.inboxResponses = [summary(7)]; transport.seenThroughResponses = [pending, {seen: 0}];
  const controller = new RoomController(transport), host = document.createElement("div");
  document.body.append(host); const root = createRoot(host);
  function View() {
    const [open, setOpen] = useState(false);
    return <><button onClick={() => setOpen(true)}>Open mark dialog</button>{open && <MarkEverythingDialog inbox={controller.current().inbox}
      capture={() => controller.captureMarkRequest()} send={request => controller.sendMarkRequest(request)} onClose={() => setOpen(false)}/>}</>;
  }
  const click = async (label: string) => act(async () => { [...host.querySelectorAll("button")].find(element => element.textContent === label)!.click(); await settle(); });
  try {
    await controller.start(); await settle(); await act(async () => root.render(<View/>));
    await click("Open mark dialog"); await click("Mark all as read");
    if (answerFirst) await act(async () => { reject(new TransportResponseLostError()); await settle(); });
    await click("Cancel"); expect(host.querySelector('[role="dialog"]')).toBeNull();
    if (!answerFirst) await act(async () => { reject(new TransportResponseLostError()); await settle(); });
    transport.inboxResponses = [summary(8)]; await controller.refreshInbox();
    await click("Open mark dialog"); await click("Mark all as read");
    const bodies = transport.calls.filter(call => call.path.endsWith("/inbox:seen-through")).map(call => JSON.parse(String(call.init?.body)));
    expect(bodies).toHaveLength(2); expect(bodies[1].through_sequence).toBe(8);
  } finally { act(() => root.unmount()); controller.stop(); host.remove(); vi.unstubAllGlobals(); }
});
