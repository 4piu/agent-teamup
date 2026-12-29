import {describe, expect, it, vi} from "vitest";
import {batchIDs} from "./batch-fake";
import {readReceipts, unreadFor} from "./composition";
import {goneTextFn, serverTextFn, unreachableTextFn} from "./failure";
import {createBrowserTransport, HTTPError, initialChannel, mergeReadState, readBound, RoomController, TransportResponseLostError, attachmentLimitsOf, priorityDelaysOf, type EventSourceLike, type RoomTransport} from "./state";
import type {SeenResponse, LiveSnapshot, Member, Message, MessageAdmissionResponse, MessageCreateRequest, MessagePage, QuestionBatch, QuestionBatchPage, QuestionBatchResult, RoomSnapshot, UnreadSummary} from "./types";
import {batch} from "./question-fixtures";
import {say, words} from "./words";

describe("attachment limits from the running configuration", () => {
  const document = () => ({revision: "abcdef012345", templates: {}, plugins: {}, entries: [
    {key: "max_message_attachments", running: 3, saved: 9, default: 5},
    {key: "max_message_bytes", running: 8192, saved: 100, default: 200},
    {key: "max_attachment_bytes", running: 4096, saved: 2048, default: 1024}
  ]});
  it("uses exact running keys", () => {
    expect(attachmentLimitsOf(document())).toEqual({max_attachment_bytes: 4096, max_message_attachments: 3, max_message_bytes: 8192});
  });
  it.each([undefined, null, {}, {entries: null}, {entries: []}])("rejects an incomplete document %j", (value) => {
    expect(() => attachmentLimitsOf(value as never)).toThrow("The room did not provide valid attachment limits.");
  });
  for (const key of ["max_attachment_bytes", "max_message_attachments", "max_message_bytes"]) {
    it.each([undefined, null, 0, -1, 1.5, "4096", Number.MAX_SAFE_INTEGER + 1])(`rejects invalid running ${key} %j without saved/default substitution`, (value) => {
      const config = document(); (config.entries.find(entry => entry.key === key)! as {running: unknown}).running = value;
      expect(() => attachmentLimitsOf(config as never)).toThrow("The room did not provide valid attachment limits.");
    });
  }
});

describe("priority delays from the running configuration", () => {
  const entries = (normal: unknown, low: unknown) => ({revision: "r", templates: {}, plugins: {}, entries: [{key: "normal_delay_ms", running: normal}, {key: "low_delay_ms", running: low}]});
  it("uses exact running keys", () => { expect(priorityDelaysOf(entries(60000, -1) as never)).toEqual({normal_delay_ms: 60000, low_delay_ms: -1}); });
  it.each([[undefined, 1], [-1, 1], [1.5, 1], ["1", 1], [1, undefined], [1, -2], [1, 0.5]])("rejects %j, %j", (normal, low) => {
    expect(() => priorityDelaysOf(entries(normal, low) as never)).toThrow("The room did not provide valid delays.");
  });
});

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
    // the page reads its configuration when it starts; the answer is its own so the ordered queues below stay as written.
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
    const batch = batchIDs(path);
    if (batch) {
      // a batch read answers each ID from that message's queue, as the room answers the single reads it replaces.
      const messages: unknown[] = [], missing: string[] = [];
      for (const id of batch) {
        const queue = this.messageReads.get(id);
        if (!queue || queue.length === 0) throw new Error("unexpected message read");
        let value: unknown;
        value = queue.shift();
        if (typeof (value as {then?: unknown} | undefined)?.then === "function") { try { value = await value; } catch (error) { value = error; } }
        if (value instanceof HTTPError && value.status === 404) missing.push(id);
        else if (value instanceof Error) throw value;
        else messages.push(value);
      }
      return {messages, missing_message_ids: missing} as T;
    }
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

describe("bounded conversations and incremental inbox", () => {
  const range = (first: number, last: number, more = false): MessagePage => ({
    messages: Array.from({length: last - first + 1}, (_, i) => page(first + i).messages[0]),
    has_more: more, next_at_or_before_sequence: more ? first - 1 : undefined
  });
  it("bounds live history while retaining unchanged row objects and an older reload cursor", async () => {
    const transport = new FakeTransport(); transport.responses = [snapshot(300), range(1, 300)];
    const controller = new RoomController(transport); await controller.start();
    const retained = controller.current().messages[39];
    const source = transport.sources[0]; source.onopen?.(); source.emit("live.snapshot", live());
    for (let sequence = 301; sequence <= 330; sequence++) {
      transport.messageReads.set(`msg_${sequence}`, [page(sequence).messages[0]]);
      source.emit("durable.event", {sequence, event_type:"message.accepted", resource_type:"message", resource_id:`msg_${sequence}`});
    }
    transport.runTimer(transport.timers.length - 1); await settle();
    expect(controller.current().messages).toHaveLength(300);
    expect(controller.current().messages[0].accepted_sequence).toBe(31);
    expect(controller.current().hasMore).toBe(true);
    expect(controller.current().olderCursor).toBe(30);
    // An existing row outside the dropped prefix keeps its identity.
    expect(controller.current().messages.find(m => m.id === "msg_40")).toBe(retained);
    controller.stop();
  });
  it("older browsing drops the far end, then loads newer oldest-first without exceeding the window", async () => {
    const transport = new FakeTransport(); transport.responses = [snapshot(400), range(101, 400, true), range(61, 100, true)];
    const controller = new RoomController(transport); await controller.start(); await controller.loadOlder();
    expect(controller.current().messages).toHaveLength(300);
    expect(controller.current().messages.at(-1)?.accepted_sequence).toBe(360);
    expect(controller.current()).toMatchObject({hasNewer:true});
    transport.responses.push(range(361, 400));
    await controller.loadNewer();
    expect(transport.requests.at(-1)).toBe("/api/v1/messages?channel_id=chn_global&after_sequence=360&limit=100");
    expect(controller.current().messages.map(m => m.accepted_sequence)).toEqual(range(101,400).messages.map(m => m.accepted_sequence));
    expect(controller.current()).toMatchObject({hasNewer:false});
    controller.stop();
  });
  it("loads an unread target newer than a retained older window",async()=>{
    const transport=new FakeTransport();transport.responses=[snapshot(400),range(101,400,true),range(61,100,true)];
    const controller=new RoomController(transport);await controller.start();await controller.loadOlder();
    transport.messageReads.set("msg_390",[page(390).messages[0]]);transport.responses.push(range(361,400));
    expect(await controller.loadThrough("msg_390")).toBe(true);
    expect(controller.current().messages).toHaveLength(300);expect(controller.current().messages.some(m=>m.id==="msg_390")).toBe(true);
    controller.stop();
  });
  it("reads the unread summary after an addressed announcement and after own Seen, never the inbox pages", async () => {
    const transport = new FakeTransport(); transport.responses = [snapshot(1), range(1,1)];
    const controller = new RoomController(transport); await controller.start(); await settle();
    const source = transport.sources[0]; source.onopen?.(); source.emit("live.snapshot",live());
    const unread = {...page(2).messages[0], recipient_member_ids:["mem_human"], read_state:[{member_id:"mem_human",owes_reply: true, seen_at:null,reply_state:null,replied_at:null}]};
    transport.messageReads.set("msg_2",[unread]);
    source.emit("durable.event",{sequence:2,event_type:"message.accepted",resource_type:"message",resource_id:"msg_2"});
    transport.inboxResponses = [inbox({messages: [unread]}), inbox()];
    transport.runTimer(transport.timers.length-1); await settle(); transport.runPending(); await settle();
    expect(controller.current().inbox).toMatchObject({unreadTotal:1,byChannel:{chn_global:1},firstUnread:{chn_global:{id:"msg_2",sequence:2}}});
    await controller.markPresentedSeen(["msg_2"]); await settle(); transport.runPending(); await settle();
    expect(controller.current().inbox?.unreadTotal).toBe(0);
    // The start, the announcement and the Seen write each read the summary, and nothing reads the inbox pages.
    expect(transport.requests.filter(path=>path.endsWith("/unread"))).toHaveLength(3);
    expect(transport.requests.filter(path=>path.includes("/inbox"))).toEqual([expect.stringContaining("/inbox:seen")]);
    controller.stop();
  });
  it("keeps 30 arrivals outside an older window and counts only announced messages through newer pages",async()=>{
    const transport=new FakeTransport();transport.responses=[snapshot(400),range(101,400,true),range(61,100,true)];
    const controller=new RoomController(transport);await controller.start();await controller.loadOlder();
    const before=controller.current().messages,source=transport.sources[0];source.emit("live.snapshot",live());
    for(let sequence=401;sequence<=430;sequence++){
      transport.messageReads.set(`msg_${sequence}`,[{...page(sequence).messages[0],sender_member_id:"peer"}]);
      source.emit("durable.event",{sequence,event_type:"message.accepted",resource_type:"message",resource_id:`msg_${sequence}`});
    }
    transport.runTimer(transport.timers.length-1);await settle();
    expect(controller.current().messages).toBe(before);expect(controller.current().newerCount).toBe(30);
    transport.responses.push(range(361,400,true),{...range(401,430),messages:range(401,430).messages.map(m=>({...m,sender_member_id:"peer"}))});
    await controller.loadNewer();expect(controller.current().newerCount).toBe(30);
    await controller.loadNewer();expect(controller.current()).toMatchObject({newerCount:0,hasNewer:false});
    expect(controller.current().messages).toHaveLength(300);expect(controller.current().messages.at(-1)?.accepted_sequence).toBe(430);controller.stop();
  });
  it("counts the first arrival dropped while scrolled up and stops automatic newer reads after failure",async()=>{
    const transport=new FakeTransport();transport.responses=[snapshot(300),range(1,300)];
    const controller=new RoomController(transport);await controller.start();controller.setFollowingLatest(false);
    const source=transport.sources[0];source.emit("live.snapshot",live());transport.messageReads.set("msg_301",[{...page(301).messages[0],sender_member_id:"peer"}]);
    source.emit("durable.event",{sequence:301,event_type:"message.accepted",resource_type:"message",resource_id:"msg_301"});
    transport.runTimer(transport.timers.length-1);await settle();
    expect(controller.current()).toMatchObject({hasNewer:true,newerCount:1});expect(controller.current().messages.at(-1)?.accepted_sequence).toBe(300);
    transport.responses.push(new HTTPError(503));await controller.loadNewer(true);expect(controller.newerError).toBeTruthy();
    const calls=transport.requests.length;await controller.loadNewer(true);expect(transport.requests).toHaveLength(calls);
    controller.dismissNewerError();expect(controller.newerErrorHidden).toBe(true);
    transport.responses.push(range(301,301));await controller.loadNewer();expect(controller.current().hasNewer).toBe(false);expect(controller.newerError).toBeUndefined();controller.stop();
  });
  it("replaces an older window for Jump and for an admitted own send",async()=>{
    const transport=new FakeTransport();transport.responses=[snapshot(700),range(401,700,true),range(361,400,true),range(661,700,true),range(361,400,true)];
    const controller=new RoomController(transport);await controller.start();await controller.loadOlder();
    await controller.jumpToLatest();expect(controller.current().messages.map(m=>m.accepted_sequence)).toEqual(range(661,700).messages.map(m=>m.accepted_sequence));
    await controller.loadOlder();
    // More older pages force the window away from the latest once again.
    for(let last=360;last>=80;last-=40){transport.responses.push(range(last-39,last,last>40));await controller.loadOlder();}
    expect(controller.current().hasNewer).toBe(true);
    const admitted=page(701).messages[0];transport.messageResponses.push({message:admitted,idempotency_replayed:false});transport.responses.push(range(662,701,true));
    await controller.submitMessage({channel_id:"chn_global",recipient_member_ids:[],priority:"normal",content:admitted.content as MessageCreateRequest["content"],reply_to_message_id:null,selector_provenance:null});
    expect(controller.current().messages).toHaveLength(40);expect(controller.current().messages.at(-1)?.id).toBe("msg_701");expect(controller.current().hasNewer).toBe(false);controller.stop();
  });
  it("loads an unread target 500 messages back without ever publishing over 300 rows",async()=>{
    const transport=new FakeTransport();transport.responses=[snapshot(600),range(561,600,true)];
    for(let last=560;last>=80;last-=40)transport.responses.push(range(last-39,last,true));
    const controller=new RoomController(transport);await controller.start();
    const sizes:number[]=[];controller.subscribe(state=>sizes.push(state.messages.length));
    expect(await controller.loadThrough("msg_100")).toBe(true);expect(controller.current().messages.some(m=>m.id==="msg_100")).toBe(true);expect(Math.max(...sizes)).toBe(300);controller.stop();
  });
  it("retains question results only while their view rows remain",async()=>{
    const controller=new RoomController(new FakeTransport()),owner=Symbol("personal");
    const message={...page(1).messages[0],question_batch:batch()};
    controller.retainMessageWindow(owner,[message]);
    controller.recordQuestionResult(message.id,{message_id:message.id,state:"answered",sequence:30,reply_status:"sent",reply_message_id:"reply"},[]);
    expect(controller.currentQuestion(message).question_batch?.state).toBe("answered");
    controller.releaseMessageWindow(owner);
    expect(controller.currentQuestion(message).question_batch?.state).toBe("open");controller.stop();
  });
  it("reads the summary again after a change that arrives while the first read is in flight",async()=>{
    const transport=new FakeTransport(),pending=deferred<UnreadSummary>();transport.responses=[snapshot(1),range(1,1)];
    const found={...page(2).messages[0],recipient_member_ids:["mem_human"],read_state:[{member_id:"mem_human",owes_reply: true, seen_at:null,reply_state:null,replied_at:null}]};
    transport.inboxResponses=[pending.promise,inbox({messages:[found]}),inbox()];
    const controller=new RoomController(transport);await controller.start();
    const source=transport.sources[0];source.emit("live.snapshot",live());
    transport.messageReads.set(found.id,[found]);source.emit("durable.event",{sequence:2,event_type:"message.accepted",resource_type:"message",resource_id:found.id});
    transport.runTimer(transport.timers.length-1);await settle();
    pending.resolve(inbox());await settle();transport.runPending();await settle();expect(controller.current().inbox?.unreadTotal).toBe(1);
    await controller.markPresentedSeen([found.id]);await settle();transport.runPending();await settle();
    expect(controller.current().inbox?.unreadTotal).toBe(0);expect(transport.requests.filter(path=>path.endsWith("/unread"))).toHaveLength(3);controller.stop();
  });

});

const raceRange=(first:number,last:number,more=false):MessagePage=>({messages:Array.from({length:last-first+1},(_,i)=>page(first+i).messages[0]),has_more:more,next_at_or_before_sequence:more?first-1:undefined});
describe("concurrent paging and unread progress",()=>{
 it("keeps an announcement arriving during a forward read reachable",async()=>{
  const t=new FakeTransport();t.responses=[snapshot(400),raceRange(101,400,true),raceRange(61,100,true)];
  const c=new RoomController(t);await c.start();await c.loadOlder();
  const pending=deferred<MessagePage>();t.responses.push(pending.promise);const reading=c.loadNewer();
  const source=t.sources[0];source.emit("live.snapshot",live());t.messageReads.set("msg_401",[{...page(401).messages[0],sender_member_id:"peer"}]);
  source.emit("durable.event",{sequence:401,event_type:"message.accepted",resource_type:"message",resource_id:"msg_401"});t.runTimer(t.timers.length-1);await settle();
  expect(c.current().newerCount).toBe(1);pending.resolve(raceRange(361,400));await reading;
  expect(c.current()).toMatchObject({hasNewer:true,newerCount:1});
  t.responses.push({messages:[{...page(401).messages[0],sender_member_id:"peer"}],has_more:false});await c.loadNewer();
  expect(c.current().messages.at(-1)?.id).toBe("msg_401");expect(c.current()).toMatchObject({hasNewer:false,newerCount:0});c.stop();
 });
 // a message the room accepts while Jump's read is in flight is read from the room right after the page, so the view ends at the newest message.
 const jumpWithArrival=async(configure:(t:FakeTransport,source:FakeSource,announce:(n:number)=>void)=>void,after:(t:FakeTransport)=>void,answer=raceRange(361,400))=>{
  const t=new FakeTransport();t.responses=[snapshot(400),raceRange(101,400,true),raceRange(61,100,true)];
  const c=new RoomController(t);await c.start();await c.loadOlder();
  const pending=deferred<MessagePage>();t.responses.push(pending.promise);const reading=c.jumpToLatest();
  const source=t.sources[0];source.emit("live.snapshot",live());
  const announce=(n:number)=>{source.emit("durable.event",{sequence:n,event_type:"message.accepted",resource_type:"message",resource_id:`msg_${n}`});t.runTimer(t.timers.length-1);};
  configure(t,source,announce);await settle();
  after(t);pending.resolve(answer);await reading;
  return c;
 };
 const peer=(n:number)=>({...page(n).messages[0],sender_member_id:"peer"});
 it("a message accepted while Jump's read is in flight is shown at the end, with nothing left counted",async()=>{
  const c=await jumpWithArrival((t,_s,announce)=>{t.messageReads.set("msg_401",[peer(401)]);announce(401);},t=>t.responses.push(raceRange(362,401,true)));
  expect(c.current().messages.at(-1)?.accepted_sequence).toBe(401);expect(c.current()).toMatchObject({hasNewer:false,newerCount:0});c.stop();
 });
 it("Jump does not show a gap when an earlier announcement's own read fails: it is read again with the next read",async()=>{
  const slow=deferred<Message>();let tt!:FakeTransport;
  const c=await jumpWithArrival((t,_s,announce)=>{
    tt=t;t.messageReads.set("msg_401",[slow.promise,peer(401)]);t.messageReads.set("msg_402",[peer(402)]);announce(401);announce(402);
  },t=>{slow.reject(new HTTPError(503,"unavailable"));t.responses.push(raceRange(303,402,true));},raceRange(301,400));
  await settle();tt.runTimer(tt.timers.length-1);await settle();
  expect(c.current().messages.slice(-3).map(m=>m.accepted_sequence)).toEqual([400,401,402]);
  expect(c.current()).toMatchObject({hasNewer:false,newerCount:0});c.stop();
 });
 it("Jump does not wait for a read of another channel",async()=>{
  const t=new FakeTransport();t.responses=[snapshot(400),raceRange(101,400,true),raceRange(61,100,true)];
  const c=new RoomController(t);await c.start();await c.loadOlder();
  const pending=deferred<MessagePage>();t.responses.push(pending.promise);const reading=c.jumpToLatest();
  const source=t.sources[0];source.emit("live.snapshot",live());
  t.messageReads.set("msg_build_1",[deferred<Message>().promise]);
  source.emit("durable.event",{sequence:900,event_type:"message.accepted",resource_type:"message",resource_id:"msg_build_1"});t.runTimer(t.timers.length-1);await settle();
  pending.resolve(raceRange(361,400));await reading;
  expect(c.current().messages.at(-1)?.accepted_sequence).toBe(400);expect(c.current().loadingOlder).toBe(false);c.stop();
 });
 it("when the room's next page cannot be read, Jump leaves the window with the newer-page error and the arrival counted",async()=>{
  const c=await jumpWithArrival((t,_s,announce)=>{t.messageReads.set("msg_401",[peer(401)]);announce(401);},t=>t.responses.push(new Error("offline")));
  expect(c.current().messages.at(-1)?.accepted_sequence).toBe(400);expect(c.current()).toMatchObject({hasNewer:true,newerCount:1});expect(c.newerError).toBeTruthy();c.stop();
 });
 it("under a steady stream Jump reads the latest page at most twice and ends at the newest message with nothing counted",async()=>{
  const t=new FakeTransport();t.responses=[snapshot(400),raceRange(101,400,true),raceRange(61,100,true)];
  const c=new RoomController(t);await c.start();await c.loadOlder();
  const history=()=>t.requests.filter(path=>path.includes("at_or_before_sequence")).length;
  const before=history();
  const first=deferred<MessagePage>(),second=deferred<MessagePage>();t.responses.push(first.promise,second.promise);
  const reading=c.jumpToLatest();
  const source=t.sources[0];source.emit("live.snapshot",live());
  const arrive=async(n:number)=>{t.messageReads.set(`msg_${n}`,[peer(n)]);source.emit("durable.event",{sequence:n,event_type:"message.accepted",resource_type:"message",resource_id:`msg_${n}`});t.runTimer(t.timers.length-1);await settle();};
  await arrive(401);first.resolve(raceRange(361,400));await settle();
  // The follow-up read is out; more arrive while it is, and every one of them lands in the window as a live arrival.
  await arrive(402);await arrive(403);
  // until the read lands, 401 (counted before the first publication) is missing below the newer ones; nothing is hidden or counted wrongly.
  expect(c.current().messages.slice(-3).map(m=>m.accepted_sequence)).toEqual([400,402,403]);
  second.resolve(raceRange(362,401));await reading;
  expect(history()-before).toBe(2);
  expect(c.current().messages.slice(-3).map(m=>m.accepted_sequence)).toEqual([401,402,403]);
  expect(c.current()).toMatchObject({hasNewer:false,newerCount:0,loadingOlder:false});c.stop();
 });
 it("when the channel head lies beyond what the room returns, Jump ends after one re-read, the head settling to what the room returned",async()=>{
  const t=new FakeTransport();t.responses=[snapshot(400),raceRange(101,400,true),raceRange(61,100,true)];
  const c=new RoomController(t);await c.start();await c.loadOlder();
  const history=()=>t.requests.filter(path=>path.includes("at_or_before_sequence")).length;
  const before=history();
  const pending=deferred<MessagePage>();t.responses.push(pending.promise,raceRange(362,401),raceRange(362,401));
  const reading=c.jumpToLatest();
  const source=t.sources[0];source.emit("live.snapshot",live());
  // 402 is read, then the room no longer returns it: the head stays beyond every page.
  t.messageReads.set("msg_402",[peer(402)]);source.emit("durable.event",{sequence:402,event_type:"message.accepted",resource_type:"message",resource_id:"msg_402"});t.runTimer(t.timers.length-1);await settle();
  pending.resolve(raceRange(361,400));await reading;
  expect(history()-before).toBe(2);
  expect(c.current().messages.at(-1)?.accepted_sequence).toBe(401);expect(c.current().loadingOlder).toBe(false);c.stop();
 });
 it("an arrival after a later navigation took the window over is counted as newer",async()=>{
  const t=new FakeTransport();t.responses=[snapshot(400),raceRange(101,400,true),raceRange(61,100,true)];
  const c=new RoomController(t);await c.start();await c.loadOlder();
  const pending=deferred<MessagePage>();t.responses.push(pending.promise);const reading=c.jumpToLatest();
  const source=t.sources[0];source.emit("live.snapshot",live());
  t.messageReads.set("msg_10",[page(10).messages[0]]);t.responses.push(raceRange(1,10),raceRange(11,60,true));
  expect(await c.openAround("msg_10")).toBe(true);
  t.messageReads.set("msg_401",[peer(401)]);source.emit("durable.event",{sequence:401,event_type:"message.accepted",resource_type:"message",resource_id:"msg_401"});t.runTimer(t.timers.length-1);await settle();
  expect(c.current().newerCount).toBe(1);
  pending.resolve(raceRange(361,400));await reading;
  expect(c.current().messages.at(-1)?.accepted_sequence).toBe(60);expect(c.current()).toMatchObject({hasNewer:true,newerCount:1});c.stop();
 });
 it("an older page whose answer arrives while the person's gesture keeps the list from setting the scroll is added when it can, and shows Loading until then",async()=>{
  const t=new FakeTransport();t.responses=[snapshot(400),raceRange(101,400,true)];
  const c=new RoomController(t);await c.start();
  const settled=deferred<void>();c.setViewSettled(()=>settled.promise);
  t.responses.push(raceRange(61,100,true));const reading=c.loadOlder(true);await settle();
  expect(c.current().messages[0].accepted_sequence).toBe(101);expect(c.current().loadingOlder).toBe(true);
  settled.resolve();await reading;
  expect(c.current().messages[0].accepted_sequence).toBe(61);expect(c.current().loadingOlder).toBe(false);c.stop();
 });
 it("Loading is committed before the older read is sent, and the page is added by one commit in the task that wakes it",async()=>{
  const t=new FakeTransport();t.responses=[snapshot(400),raceRange(101,400,true)];
  const c=new RoomController(t);await c.start();
  const history=()=>t.requests.filter(path=>path.includes("at_or_before_sequence")).length;
  const commits:Array<{reads:number;loading:boolean|undefined;first:number}>=[];
  c.setViewCommit(apply=>{apply();commits.push({reads:history(),loading:c.current().loadingOlder,first:c.current().messages[0].accepted_sequence});});
  const settled=deferred<void>();c.setViewSettled(()=>settled.promise);
  const before=history();
  t.responses.push(raceRange(61,100,true));const reading=c.loadOlder(true);await settle();
  expect(commits).toEqual([{reads:before,loading:true,first:101}]);
  settled.resolve();
  // Only microtasks: nothing else can run between the wake and the add.
  for(let i=0;i<8;i++)await Promise.resolve();
  expect(commits.at(-1)).toMatchObject({loading:false,first:61});expect(commits).toHaveLength(2);
  await reading;c.stop();
 });
 it("a newer page waits for the same, and shows Loading until then",async()=>{
  const t=new FakeTransport();t.responses=[snapshot(400),raceRange(101,400,true),raceRange(61,100,true)];
  const c=new RoomController(t);await c.start();await c.loadOlder();
  const settled=deferred<void>();c.setViewSettled(()=>settled.promise);
  const end=c.current().messages.at(-1)!.accepted_sequence;
  t.responses.push(raceRange(361,400));const reading=c.loadNewer();await settle();
  expect(c.current().loadingNewer).toBe(true);expect(c.current().messages.at(-1)?.accepted_sequence).toBe(end);
  settled.resolve();await reading;
  expect(c.current().messages.at(-1)?.accepted_sequence).toBe(400);c.stop();
 });
 const followUp=async(more=false)=>{
  const t=new FakeTransport();t.responses=[snapshot(400),raceRange(101,400,true),raceRange(61,100,true)];
  const c=new RoomController(t);await c.start();await c.loadOlder();
  const first=deferred<MessagePage>(),second=deferred<MessagePage>();t.responses.push(first.promise,second.promise);
  const reading=c.jumpToLatest();const source=t.sources[0];source.emit("live.snapshot",live());
  const arrive=async(n:number)=>{t.messageReads.set(`msg_${n}`,[peer(n)]);source.emit("durable.event",{sequence:n,event_type:"message.accepted",resource_type:"message",resource_id:`msg_${n}`});t.runTimer(t.timers.length-1);await settle();};
  await arrive(401);first.resolve(raceRange(361,400,more));await settle();
  return {t,c,reading,second,arrive};
 };
 it("a Jump superseded by a later navigation no longer follows: an arrival in the new window is counted, not appended",async()=>{
  const {t,c,reading,second,arrive}=await followUp();
  t.messageReads.set("msg_10",[page(10).messages[0]]);t.responses.push(raceRange(1,10),raceRange(11,60,true));
  expect(await c.openAround("msg_10")).toBe(true);
  await arrive(402);
  expect(c.current().messages.at(-1)?.accepted_sequence).toBe(60);expect(c.current()).toMatchObject({hasNewer:true,newerCount:1});
  second.resolve(raceRange(362,401));await reading;
  expect(c.current().messages.at(-1)?.accepted_sequence).toBe(60);c.stop();
 });
 it("a failed follow-up read keeps what the window shows, with the gap named and Retry filling it",async()=>{
  const {t,c,reading,second,arrive}=await followUp();
  await arrive(402);
  expect(c.current().messages.slice(-2).map(m=>m.accepted_sequence)).toEqual([400,402]);
  second.reject(new Error("offline"));await reading;
  expect(c.current().messages.slice(-2).map(m=>m.accepted_sequence)).toEqual([400,402]);
  expect(c.current()).toMatchObject({hasNewer:true,newerCount:1,loadingOlder:false});expect(c.newerError).toBeTruthy();
  t.responses.push(raceRange(363,402,true));await c.loadNewer();
  expect(c.current().messages.slice(-3).map(m=>m.accepted_sequence)).toEqual([400,401,402]);
  expect(c.current()).toMatchObject({hasNewer:false,newerCount:0});expect(c.newerError).toBeUndefined();c.stop();
 });
 it("a failed Retry of the gap keeps the gap, the count and the error",async()=>{
  const {t,c,reading,second,arrive}=await followUp();
  await arrive(402);second.reject(new Error("offline"));await reading;
  t.responses.push(new Error("still offline"));await c.loadNewer();
  expect(c.current().messages.slice(-2).map(m=>m.accepted_sequence)).toEqual([400,402]);
  expect(c.current()).toMatchObject({hasNewer:true,newerCount:1});expect(c.newerError).toBeTruthy();
  // A later change that patches the window (a shown message gone) must not drop the gap: 401 is still missing.
  t.messageReads.set("msg_399",[new HTTPError(404)]);await c.refreshQuestionMessage("msg_399");
  expect(c.current().messages.some(m=>m.id==="msg_399")).toBe(false);
  expect(c.current().messages.slice(-2).map(m=>m.accepted_sequence)).toEqual([400,402]);
  expect(c.current()).toMatchObject({hasNewer:true,newerCount:1});c.stop();
 });
 it("Retry removes each repaired gap from the count if its follow-up fails",async()=>{
  const {t,c,reading,second,arrive}=await followUp();
  await arrive(402);
  second.reject(new HTTPError(503,"unavailable"));await reading;
  expect(c.current()).toMatchObject({hasNewer:true,newerCount:1});
  const retryPage=deferred<MessagePage>(),retryFollowup=deferred<MessagePage>();
  t.responses.push(retryPage.promise,retryFollowup.promise);
  const retry=c.loadNewer();
  await arrive(403);
  retryPage.resolve(raceRange(363,402));await settle();
  expect(c.current().messages.slice(-3).map(m=>m.accepted_sequence)).toEqual([400,401,402]);
  await arrive(404);
  retryFollowup.reject(new HTTPError(503,"unavailable"));await retry;
  const actual={count:c.current().newerCount,tail:c.current().messages.slice(-4).map(m=>m.accepted_sequence),error:c.newerError};
  c.stop();
  expect(actual).toMatchObject({count:1,tail:[400,401,402,404],error:expect.anything()});
 });
 it("Retry repeats the latest-page read even when no arrivals followed publication",async()=>{
  const {t,c,reading,second}=await followUp();
  second.reject(new HTTPError(503,"unavailable"));await reading;
  const initial=t.requests.length;
  t.responses.push({messages:[peer(401)],has_more:false});
  await c.loadNewer();
  const request=t.requests.slice(initial).find(path=>path.startsWith("/api/v1/messages?"));
  c.stop();
  expect(request).toContain("at_or_before_sequence=401");
 });
 it("the newer pager is loading during its gap Retry",async()=>{
  const {t,c,reading,second,arrive}=await followUp();
  await arrive(402);
  second.reject(new HTTPError(503,"unavailable"));await reading;
  const retryPage=deferred<MessagePage>();t.responses.push(retryPage.promise);
  const retry=c.loadNewer();
  const whileReading={loadingNewer:c.current().loadingNewer,loadingOlder:c.current().loadingOlder};
  retryPage.resolve(raceRange(363,402));await retry;c.stop();
  expect(whileReading).toEqual({loadingNewer:true,loadingOlder:false});
 });
 // as a state machine: after every step, the count is the other members' messages known and missing from the window above the floor,
 // hasNewer says whether anything known is missing or the head lies beyond, the window stays in order, and no arrival the reader saw is taken back.
 it("model: any order of arrivals, read successes and failures, Retry and navigation keeps the newer count and pager true to what the window lacks",async()=>{
  for (let seed=1;seed<=300;seed++) {
   let random=seed*2654435761%4294967296;const next=(n:number)=>{random=(random*1664525+1013904223)%4294967296;return Math.floor(random/4294967296*n);};
   const t=new FakeTransport();t.responses=[snapshot(400),raceRange(101,400,true),raceRange(61,100,true)];
   const c=new RoomController(t);await c.start();await c.loadOlder();
   const source=t.sources[0];source.emit("live.snapshot",live());
   const known=new Map<number,{own:boolean}>();const everArrived=new Set<number>();let modelRetry=false;let room=400,floor=400,navigated=false,navCount=0;
   const queue:Array<{promise:Promise<MessagePage>;resolve:(page:MessagePage)=>void;reject:(error:Error)=>void;done:boolean}>=[];
   const reads=()=>t.requests.filter(path=>path.startsWith("/api/v1/messages?"));
   let offset=reads().length;
   const history=()=>reads().length-offset;
   const topUp=()=>{while(queue.length<history()+3){const d=deferred<MessagePage>();const entry={promise:d.promise,resolve:d.resolve,reject:d.reject,done:false};queue.push(entry);t.responses.push(d.promise);}};
   const trail:string[]=[];const view=()=>c.current();
   const seqs=()=>view().messages.map(m=>m.accepted_sequence);
   let previous={hasNewer:view().hasNewer,end:seqs().at(-1)??0,shown:new Set(seqs())};
   const check=(step:string)=>{
    const shown=new Set(seqs());const list=seqs();
    // The floor is the window's end when the reader fell behind: the step in which the pager first showed newer messages.
    if(view().hasNewer&&!previous.hasNewer)floor=previous.end;
    const ctx=`seed ${seed} trail ${trail.join(",")} step ${step} newer ${view().hasNewer}/${view().newerCount} window ${list.slice(-4)} ranges ${list.reduce((acc:string[],n,i)=>{if(i===0||n!==list[i-1]+1)acc.push(String(n));if(i===list.length-1||list[i+1]!==n+1)acc[acc.length-1]+='-'+n;return acc;},[]).join(' ')} known ${[...known.keys()]}`;
    expect(list,ctx).toEqual([...new Set(list)].sort((x,y)=>x-y));
    let count=0,missing=0;for(const [sequence,item] of known) if(!shown.has(sequence)&&sequence>(list[0]??0)){missing++;if(!item.own&&sequence>floor)count++;}
    const head=room;
    // The window has no gaps except messages that arrived and are known to be missing from it.
    for(let i=1;i<list.length;i++)for(let gap=list[i-1]+1;gap<list[i];gap++)expect(everArrived.has(gap),`${ctx}: unexplained gap at ${gap}`).toBe(true);
    expect(view().hasNewer,ctx).toBe(missing>0||head>(list.at(-1)??0));
    if(view().hasNewer)expect(view().newerCount,ctx).toBe(count);else expect(view().newerCount,ctx).toBe(0);
    // The window limit (300 messages) trims the end opposite to a page added; that is not a seen arrival taken back.
    if(!navigated&&list.length<300)for(const sequence of previous.shown)if(sequence>400&&sequence>=(list[0]??0))expect(shown.has(sequence),`${ctx}: ${sequence} taken back`).toBe(true);
    previous={hasNewer:view().hasNewer,end:list.at(-1)??0,shown};
   };
   const arrive=async(own:boolean)=>{room++;known.set(room,{own});everArrived.add(room);t.messageReads.set(`msg_${room}`,[{...page(room).messages[0],sender_member_id:own?"mem_human":"peer"}]);
    source.emit("durable.event",{sequence:room,event_type:"message.accepted",resource_type:"message",resource_id:`msg_${room}`});t.runTimer(t.timers.length-1);await settle();};
   // Reads sent so far; a read is an orphan once a takeover (a refresh, navigation or another Jump) has superseded its request.
   const sent:Array<{entry:(typeof queue)[number];path:string;orphan:boolean}>=[];let collected=0;
   // An older read (a page before the window) is told from a latest-page read by its bound: the cursor lies below the window's end, the latest bound at or above it.
   const collect=()=>{for(;collected<history();collected++){let path=reads()[offset+collected];const bound=/at_or_before_sequence=(\d+)/.exec(path);if(bound&&Number(bound[1])<(seqs().at(-1)??0)&&!path.endsWith("&older"))path+="&older";sent.push({entry:queue[collected],path,orphan:false});}};
   const orphanAll=()=>{for(const item of sent)item.orphan=true;};
   const inflight=()=>sent.filter(({entry})=>!entry.done);
   const noLoading=(ctx:string)=>{expect(view().loadingNewer??false,`${ctx}: loadingNewer`).toBe(false);expect(view().loadingOlder??false,`${ctx}: loadingOlder`).toBe(false);};
   const steps=["arrive","arrive-own","jump","resolve","fail","retry","navigate","refresh","older"];let refreshCount=0,olderCount=0;
   for (let step=0;step<40;step++) {
    const kind=steps[next(steps.length)];trail.push(kind);
    if(kind==="arrive")await arrive(false);
    else if(kind==="arrive-own")await arrive(true);
    else if(kind==="jump"){topUp();collect();orphanAll();modelRetry=false;void c.jumpToLatest();await settle();collect();}
    else if(kind==="retry"){topUp();collect();const earlier=sent.length;
     // The pager's action: an idle newer pager issues a read, a busy one issues none.
     const idle=view().hasNewer&&!view().loadingNewer&&!view().loadingOlder,readsBefore=reads().length;
     // Both pagers are disabled while either end reads: the page's enabled state is "neither loading", and a press while disabled sends nothing.
     const busy=!idle;
     // The route comes from the model: Retry (the latest-page read) after a failed Jump read that nothing has superseded, else the forward read.
     const expectLatest=modelRetry;if(idle&&expectLatest)modelRetry=false;
     void c.loadNewer();await settle();collect();
     if(idle){expect(reads().length,`seed ${seed} trail ${trail.join(",")}: an idle newer pager issues a read`).toBeGreaterThan(readsBefore);
      const route=reads()[readsBefore];expect(expectLatest?route.includes("at_or_before_sequence"):route.includes("after_sequence"),`seed ${seed} trail ${trail.join(",")}: expected the ${expectLatest?"latest-page":"forward"} read, got ${route}`).toBe(true);}
     if(busy)expect(reads().length,`seed ${seed} trail ${trail.join(",")}: a busy newer pager issues none`).toBe(readsBefore);
     // A Retry after a failed Jump is a Jump's latest-page read: it takes the request over.
     if(sent.slice(earlier).some(item=>item.path.includes("at_or_before_sequence")&&!item.path.endsWith("&older"))){for(const item of sent.slice(0,earlier))item.orphan=true;}}
    else if(kind==="resolve"||kind==="fail"){const open=inflight();if(open.length===0)continue;const item=open[next(open.length)];const {entry,path}=item;entry.done=true;
     const after=/after_sequence=(\d+)/.exec(path);
     if(!item.orphan&&!after&&!path.endsWith("&older"))modelRetry=kind==="fail";
     if(kind==="fail")entry.reject(new HTTPError(503,"unavailable"));
     else if(path.endsWith("&older")){const bound=Number(/at_or_before_sequence=(\d+)/.exec(path)![1]);entry.resolve(raceRange(Math.max(1,bound-39),bound,bound>40));}
     else if(after)entry.resolve(Number(after[1])>=room?{messages:[],has_more:false}:raceRange(Number(after[1])+1,Math.min(room,Number(after[1])+100),Number(after[1])+100<room));
     else entry.resolve(raceRange(Math.max(1,room-next(40)),room,true));
     await settle();}
    else if(kind==="older"&&olderCount<2){
     // Load older: an idle older pager issues an older read; a busy one issues none. A takeover supersedes it like any other read.
     olderCount++;topUp();collect();const idle=view().hasMore&&!view().loadingOlder&&!view().loadingNewer&&view().olderCursor!==undefined,readsBefore=reads().length,cursor=view().olderCursor;
     void c.loadOlder();await settle();collect();
     if(idle){expect(reads().length,`seed ${seed} trail ${trail.join(",")}: an idle older pager issues a read`).toBeGreaterThan(readsBefore);expect(reads()[readsBefore],`seed ${seed}: the older read starts at the window's cursor`).toContain(`at_or_before_sequence=${cursor}`);}
     else expect(reads().length,`seed ${seed} trail ${trail.join(",")}: a disabled older pager issues none`).toBe(readsBefore);
    }
    else if(kind==="refresh"&&refreshCount<3){
     // A refresh takes the window over while reads may be out: those reads are superseded and must not leave a loading state behind.
     refreshCount++;collect();orphanAll();modelRetry=false;
     t.responses.length=0;queue.length=0;const top=seqs()[0];t.messageReads.set(`msg_${top}`,[page(top).messages[0]]);
     t.responses.push(snapshot(room));
     if(view().hasNewer)t.responses.push(raceRange(Math.max(1,top-39),top,true),raceRange(top+1,Math.min(room,top+100),top+100<room));
     else t.responses.push(raceRange(Math.max(1,room-39),room,true));
     navigated=true;await c.refreshAfterActivation();offset=reads().length;collected=0;
     previous={hasNewer:view().hasNewer,end:seqs().at(-1)??0,shown:new Set(seqs())};noLoading(`seed ${seed} trail ${trail.join(",")} after refresh`);check(step+" refresh");navigated=false;continue;
    }
    else if(kind==="navigate"&&navCount<3&&(seqs()[0]??0)>80){
     collect();orphanAll();modelRetry=false;t.responses.length=0;queue.length=0;navCount++;const target=(seqs()[0]??0)-30;t.messageReads.set(`msg_${target}`,[page(target).messages[0]]);t.responses.push(raceRange(target-9,target),raceRange(target+1,Math.min(room,target+50),target+50<room));
     expect(await c.openAround(`msg_${target}`)).toBe(true);offset=reads().length;collected=0;known.clear();navigated=true;floor=Math.min(room,target+50);
     // after navigation the controller starts again from window ending 60; the model continues with fresh arrivals only
     previous={hasNewer:view().hasNewer,end:seqs().at(-1)??0,shown:new Set(seqs())};check(step+" navigate");navigated=false;continue;
    } else continue;
    collect();check(`${step} ${kind}`);
    if(!sent.some(item=>!item.entry.done&&!item.orphan))noLoading(`seed ${seed} trail ${trail.join(",")} step ${step} nothing in flight`);
   }
   for(const {entry} of inflight())entry.resolve(raceRange(1,2));
   for(const entry of queue)if(!entry.done)entry.resolve(raceRange(1,2));
   c.stop();
  }
 });
 it("arrivals older than the latest page's first message are older history, not newer: Jump ends with nothing newer and nothing counted",async()=>{
  const t=new FakeTransport();t.responses=[snapshot(400),raceRange(101,400,true),raceRange(61,100,true)];
  const c=new RoomController(t);await c.start();await c.loadOlder();
  t.messageReads.set("msg_10",[page(10).messages[0]]);t.responses.push(raceRange(1,10),raceRange(11,60,true));
  expect(await c.openAround("msg_10")).toBe(true);
  const source=t.sources[0];source.emit("live.snapshot",live());
  for(const n of [401,402]){t.messageReads.set(`msg_${n}`,[peer(n)]);source.emit("durable.event",{sequence:n,event_type:"message.accepted",resource_type:"message",resource_id:`msg_${n}`});t.runTimer(t.timers.length-1);await settle();}
  expect(c.current()).toMatchObject({hasNewer:true,newerCount:2});
  t.responses.push(raceRange(403,442,true),raceRange(403,442,true));
  await c.jumpToLatest();
  expect(c.current().messages.at(-1)?.accepted_sequence).toBe(442);expect(c.current()).toMatchObject({hasNewer:false,newerCount:0});c.stop();
 });
 it("a refresh superseding a Retry takes over its loading state: the newer pager is released at once and stays released when the stale read returns",async()=>{
  const {t,c,reading,second,arrive}=await followUp();
  await arrive(402);
  second.reject(new HTTPError(503,"unavailable"));await reading;
  const stalePage=deferred<MessagePage>();
  t.responses.push(stalePage.promise);
  const retry=c.loadNewer();
  expect(c.current().loadingNewer).toBe(true);
  t.messageReads.set("msg_361",[peer(361)]);
  t.responses.push(snapshot(510),raceRange(312,361,true),raceRange(362,461,true));
  await c.refreshAfterActivation();
  expect(c.current().messages.at(-1)?.accepted_sequence).toBe(461);
  expect(c.current().loadingNewer??false).toBe(false);
  // The stale Retry is still held: Load newer is the forward read at once (not the stale promise, not a latest-page read) and keeps the reader's place.
  const before=t.requests.length;
  t.responses.push({messages:[peer(462)],has_more:false});
  await c.loadNewer();
  const forward=t.requests.slice(before).find(path=>path.startsWith("/api/v1/messages?"));
  expect(forward).toContain("after_sequence=461");
  expect(c.current().messages.at(-1)?.accepted_sequence).toBe(462);expect(c.current().messages[0].accepted_sequence).toBe(312);
  stalePage.resolve(raceRange(303,402,true));await retry;
  const state=c.current();c.stop();
  expect(state.loadingNewer??false).toBe(false);
 });
 it("a second Jump superseding a Retry takes over its read: Load newer is not answered by the stale Retry",async()=>{
  const {t,c,reading,second,arrive}=await followUp();
  await arrive(402);
  second.reject(new HTTPError(503,"unavailable"));await reading;
  const stalePage=deferred<MessagePage>();t.responses.push(stalePage.promise);
  const retry=c.loadNewer();expect(c.current().loadingNewer).toBe(true);
  const secondPage=deferred<MessagePage>();t.responses.push(secondPage.promise,raceRange(363,402,true));
  const jump=c.jumpToLatest();
  expect(c.current()).toMatchObject({loadingNewer:false,loadingOlder:true});
  expect(c.loadNewer()).not.toBe(retry);
  secondPage.resolve(raceRange(363,402,true));await jump;
  stalePage.resolve(raceRange(303,402,true));await retry;
  expect(c.current()).toMatchObject({loadingNewer:false,loadingOlder:false});c.stop();
 });
 it("a Jump that fails after a superseded Retry leaves Load newer working: it issues a read at once",async()=>{
  const t=new FakeTransport();t.responses=[snapshot(400),raceRange(101,400,true),raceRange(61,100,true)];
  const c=new RoomController(t);await c.start();await c.loadOlder();
  t.messageReads.set("msg_10",[page(10).messages[0]]);t.responses.push(raceRange(1,10),raceRange(11,60,true));
  expect(await c.openAround("msg_10")).toBe(true);
  t.responses.push(new HTTPError(503,"unavailable"));await c.jumpToLatest();
  expect(c.newerError).toBeTruthy();
  const held=deferred<MessagePage>();t.responses.push(held.promise);
  const retry=c.loadNewer();
  t.responses.push(new HTTPError(503,"unavailable"));await c.jumpToLatest();
  const before=t.requests.length;t.responses.push(raceRange(341,400,true));
  await c.loadNewer();
  expect(t.requests.length).toBeGreaterThan(before);
  held.resolve(raceRange(1,2));await retry;c.stop();
 });
 it("a channel change superseding a Retry releases the newer pager and its read",async()=>{
  const {t,c,reading,second,arrive}=await followUp();
  await arrive(402);
  second.reject(new HTTPError(503,"unavailable"));await reading;
  const stale=deferred<MessagePage>();t.responses.push(stale.promise);
  const retry=c.loadNewer();expect(c.current().loadingNewer).toBe(true);
  t.responses.push({...page(11),messages:[]});
  await c.selectChannel("chn_build");
  expect(c.current()).toMatchObject({selectedChannelID:"chn_build",loadingNewer:false});
  stale.resolve(raceRange(303,402,true));await retry;
  expect(c.current()).toMatchObject({selectedChannelID:"chn_build",loadingNewer:false,loadingOlder:false});c.stop();
 });
 it("an older page asked for while Jump reads its follow-up belongs to the window the follow-up replaces: it is dropped, and older paging continues from the new window",async()=>{
  const t=new FakeTransport();t.responses=[snapshot(400),raceRange(101,400,true),raceRange(61,100,true)];
  const c=new RoomController(t);await c.start();await c.loadOlder();
  const first=deferred<MessagePage>(),second=deferred<MessagePage>(),oldPage=deferred<MessagePage>();
  t.responses.push(first.promise,second.promise);
  const jump=c.jumpToLatest();
  const source=t.sources[0];source.emit("live.snapshot",live());
  t.messageReads.set("msg_401",[peer(401)]);
  source.emit("durable.event",{sequence:401,event_type:"message.accepted",resource_type:"message",resource_id:"msg_401"});
  t.runTimer(t.timers.length-1);await settle();
  first.resolve(raceRange(301,400,true));await settle();
  t.responses.length=0;t.responses.push(oldPage.promise);
  const earlier=c.loadOlder();
  expect(c.current().loadingOlder).toBe(true);
  second.resolve(raceRange(302,401,true));await jump;
  expect(c.current().loadingOlder).toBe(false);
  oldPage.resolve(raceRange(201,300,true));await earlier;
  const list=c.current().messages.map(m=>m.accepted_sequence);
  expect(list.slice(0,3)).toEqual([302,303,304]);
  for(let i=1;i<list.length;i++)expect(list[i]-list[i-1]).toBe(1);
  expect(c.current().loadingOlder).toBe(false);
  t.responses.push(raceRange(202,301,true));await c.loadOlder();
  expect(c.current().messages[0].accepted_sequence).toBe(202);c.stop();
 });
 it("pages are read one end at a time: while a forward read is out Load older is disabled, and once it lands it is enabled and reads from the updated cursor",async()=>{
  const {t,c,reading,second}=await followUp(true);
  second.reject(new HTTPError(503,"unavailable"));await reading;
  const latest=deferred<MessagePage>();t.responses.push(latest.promise);
  const retry=c.loadNewer();
  // The page disables both pagers while either end reads: loadingOlder || loadingNewer.
  expect(c.current().loadingNewer||c.current().loadingOlder).toBe(true);
  const before=t.requests.length;await c.loadOlder();expect(t.requests.length).toBe(before);
  latest.resolve(raceRange(362,401,true));await retry;
  expect(c.current().loadingNewer||c.current().loadingOlder).toBe(false);
  const older=deferred<MessagePage>();t.responses.push(older.promise);
  const earlier=c.loadOlder();
  expect(t.requests.slice(before).some(path=>path.includes("at_or_before_sequence=361"))).toBe(true);
  older.resolve(raceRange(262,361,true));await earlier;
  expect(c.current().messages[0].accepted_sequence).toBe(262);c.stop();
 });
 it("and the other way: while an older page is out Load newer is disabled, and once it lands it is enabled and issues its read",async()=>{
  const {t,c,reading,second}=await followUp(true);
  second.reject(new HTTPError(503,"unavailable"));await reading;
  const older=deferred<MessagePage>();t.responses.push(older.promise);
  const earlier=c.loadOlder();
  expect(c.current().loadingNewer||c.current().loadingOlder).toBe(true);
  const mark=t.requests.length;await c.loadNewer();expect(t.requests.length).toBe(mark);
  older.resolve(raceRange(261,360,true));await earlier;
  expect(c.current().loadingNewer||c.current().loadingOlder).toBe(false);
  const latest=deferred<MessagePage>();t.responses.push(latest.promise);
  const forward=c.loadNewer();
  expect(t.requests.slice(mark).some(path=>path.includes("at_or_before_sequence=401"))).toBe(true);
  latest.resolve(raceRange(362,401,true));await forward;c.stop();
 });
 it("positive control: keeps the live head when the forward response includes the announcement",async()=>{
  const t=new FakeTransport();t.responses=[snapshot(400),raceRange(101,400,true),raceRange(61,100,true)];
  const c=new RoomController(t);await c.start();await c.loadOlder();
  const pending=deferred<MessagePage>();t.responses.push(pending.promise);const reading=c.loadNewer();
  const source=t.sources[0];source.emit("live.snapshot",live());t.messageReads.set("msg_401",[{...page(401).messages[0],sender_member_id:"peer"}]);
  source.emit("durable.event",{sequence:401,event_type:"message.accepted",resource_type:"message",resource_id:"msg_401"});t.runTimer(t.timers.length-1);await settle();
  pending.resolve({...raceRange(361,401),messages:[...raceRange(361,400).messages,{...page(401).messages[0],sender_member_id:"peer"}]});await reading;
  expect(c.current().messages.some(m=>m.id==="msg_401")).toBe(true);expect(c.current().hasNewer).toBe(false);c.stop();
 });

 it("does not read the summary twice when initial presentation waits for it",async()=>{
  const t=new FakeTransport();const unread={...page(1).messages[0],recipient_member_ids:["mem_human"],read_state:[{member_id:"mem_human",owes_reply: true, seen_at:null,reply_state:null,replied_at:null}]};
  t.responses=[snapshot(1),{messages:[unread],has_more:false}];const initial=deferred<UnreadSummary>();t.inboxResponses=[initial.promise,inbox({messages:[unread]})];
  const c=new RoomController(t);await c.start();c.enterUnreadChannel("chn_global");
  const marking=c.markPresentedSeen([unread.id]);initial.resolve(inbox({messages:[unread]}));await marking;await settle();
  expect(t.requests.filter(p=>p.endsWith("/unread"))).toHaveLength(1);c.stop();
 });

 it("keeps arrivals already shown during Jump from a window following latest",async()=>{
  const t=new FakeTransport();t.responses=[snapshot(400),raceRange(361,400,true)];const c=new RoomController(t);await c.start();
  const pending=deferred<MessagePage>();t.responses.push(pending.promise);const reading=c.jumpToLatest();
  const source=t.sources[0];source.emit("live.snapshot",live());t.messageReads.set("msg_401",[{...page(401).messages[0],sender_member_id:"peer"}]);
  source.emit("durable.event",{sequence:401,event_type:"message.accepted",resource_type:"message",resource_id:"msg_401"});t.runTimer(t.timers.length-1);await settle();
  pending.resolve(raceRange(361,400));await reading;
  expect(c.current().messages.at(-1)?.id).toBe("msg_401");expect(c.current()).toMatchObject({hasNewer:false,newerCount:0});c.stop();
 });
 it("keeps forward paging available when the response knows about a not-yet-announced page",async()=>{
  const t=new FakeTransport();t.responses=[snapshot(400),raceRange(101,400,true),raceRange(61,100,true),raceRange(361,400,true),raceRange(401,440)];
  const c=new RoomController(t);await c.start();await c.loadOlder();await c.loadNewer();
  expect(c.current().hasNewer).toBe(true);await c.loadNewer();
  expect(c.current().messages.at(-1)?.id).toBe("msg_440");expect(c.current().hasNewer).toBe(false);c.stop();
 });
 it("keeps an arrival shown while the selected channel's initial page is pending",async()=>{
  const t=new FakeTransport();t.responses=[snapshot(10),raceRange(1,10)];const c=new RoomController(t);await c.start();
  const pending=deferred<MessagePage>();t.responses.push(pending.promise);const reading=c.selectChannel("chn_build");
  const incoming={...page(11).messages[0],channel_id:"chn_build",sender_member_id:"peer"};const source=t.sources[0];source.emit("live.snapshot",live());t.messageReads.set(incoming.id,[incoming]);
  source.emit("durable.event",{sequence:11,event_type:"message.accepted",resource_type:"message",resource_id:incoming.id});t.runTimer(t.timers.length-1);await settle();
  pending.resolve({messages:[{...page(5).messages[0],channel_id:"chn_build"}],has_more:false});await reading;
  expect(c.current().messages.at(-1)?.id).toBe(incoming.id);expect(c.current().hasNewer).toBe(false);c.stop();
 });
 it("keeps the latest head independent of descending page order",async()=>{
  const descending=(first:number,last:number)=>({...raceRange(first,last,true),messages:raceRange(first,last).messages.reverse()});
  const t=new FakeTransport();t.responses=[snapshot(400),descending(361,400),descending(361,400)];
  const c=new RoomController(t);await c.start();await c.jumpToLatest();
  for(let last=360;last>=120;last-=40){t.responses.push(descending(last-39,last));await c.loadOlder();}
  expect(c.current().messages.at(-1)?.accepted_sequence).toBe(380);expect(c.current().hasNewer).toBe(true);c.stop();
 });
 it("lets a newer page retire a deleted head when no announcement advanced it",async()=>{
  const t=new FakeTransport();t.responses=[snapshot(400),raceRange(101,400,true),raceRange(61,100,true),raceRange(361,399)];
  const c=new RoomController(t);await c.start();await c.loadOlder();await c.loadNewer();
  expect(c.current().messages.at(-1)?.id).toBe("msg_399");expect(c.current().hasNewer).toBe(false);c.stop();
 });
 it("does not restore Seen from a delayed announcement read outside the channel window",async()=>{
  const t=new FakeTransport();t.responses=[snapshot(10),raceRange(1,10)];const c=new RoomController(t);await c.start();await settle();
  const unread={...page(50).messages[0],channel_id:"chn_build",sender_member_id:"peer",recipient_member_ids:["mem_human"],read_state:[{member_id:"mem_human",owes_reply: true, seen_at:null,reply_state:null,replied_at:null}]};
  const source=t.sources[0];source.emit("live.snapshot",live());const stale=deferred<Message>();
  t.messageReads.set(unread.id,[stale.promise,{...unread,read_state:[{...unread.read_state[0],seen_at:"2026-01-01T00:01:00Z"}]}]);
  source.emit("durable.event",{sequence:50,event_type:"message.accepted",resource_type:"message",resource_id:unread.id});t.runTimer(t.timers.length-1);
  source.emit("durable.event",{sequence:51,event_type:"message.read_state.updated",resource_type:"message",resource_id:unread.id});t.runTimer(t.timers.length-1);await settle();
  stale.resolve(unread);await settle();expect(c.current().inbox?.byChannel.chn_build).toBeUndefined();expect(c.current().inbox?.firstUnread?.chn_build).toBeUndefined();
  expect(c.knownMessage(unread.id)).toBeUndefined();c.stop();
 });

});

function deferred<T>() {
  let resolve!: (value: T) => void;
  let reject!: (reason: unknown) => void;
  const promise = new Promise<T>((accept, decline) => { resolve = accept; reject = decline; });
  return {promise, resolve, reject};
}

describe("RoomController synchronization", () => {
  it.each([[null,true],[{used_tokens:0,window_tokens:null},true],[{used_tokens:80000,window_tokens:200000},true],[undefined,false],[{used_tokens:-1,window_tokens:2},false],[{used_tokens:1.5,window_tokens:2},false],[{used_tokens:1,window_tokens:0},false]] as const)("validates required worker context %j",async(context,accepted)=>{
    const transport=new FakeTransport(),value=snapshot(3);
    value.members=[{...value.members[0],kind:"agent",mail_paused:false,control_mode:"managed",worker:{activity:null,adapter:"claude-stream-json",state:"running",sub_state:"idle",reason:null,reason_detail:null,host_id:"svc_h",model:null,effort:null,context,resumes_at:null,limits:[],reported_at:"2026-10-30T00:24:00Z"}} as unknown as Member];
    value.live.members=value.members;transport.responses=[value,page(2)];
    const controller=new RoomController(transport);await controller.start();
    expect(Boolean(controller.current().snapshot)).toBe(accepted);
    controller.stop();
  });

  it.each([
    ["human", "absent", true], ["human", false, false], ["human", true, false], ["human", null, false],
    ["agent", "absent", false], ["agent", false, true], ["agent", true, true], ["agent", null, false], ["agent", "false", false]
  ] as const)("Member schema: %s mail_paused=%s accepted=%s", async(kind, paused, accepted)=>{
    const transport=new FakeTransport(), value=snapshot(3);
    const member={...value.members[0],kind,control_mode:kind === "agent" ? "byoc" : null} as Record<string,unknown>;
    if(paused==="absent") delete member.mail_paused; else member.mail_paused=paused;
    value.members=[member as unknown as Member];
    value.live.members=value.members;
    transport.responses=[value,page(2)];
    const controller=new RoomController(transport);
    await controller.start();
    if(accepted) expect(controller.current().snapshot?.members[0]).toEqual(member);
    else { expect(controller.current().snapshot).toBeUndefined(); expect(transport.sources).toHaveLength(0); }
    controller.stop();
  });

  it.each([["agent", "byoc", true], ["agent", "managed", true], ["agent", null, false], ["agent", "other", false], ["agent", undefined, false], ["human", null, true], ["human", "byoc", false], ["human", "managed", false], ["human", undefined, false]] as const)("seam Member control_mode %s/%s accepted=%s", async (kind, mode, accepted) => {
    const transport = new FakeTransport(), value = snapshot(3);
    const member = {...value.members[0], kind, control_mode: mode, ...(kind === "agent" ? {mail_paused: false} : {})} as unknown as Member;
    value.members = [member]; value.live.members = value.members;
    transport.responses = [value, page(2)];
    const controller = new RoomController(transport); await controller.start();
    expect(Boolean(controller.current().snapshot)).toBe(accepted); controller.stop();
  });

  it("keeps an open channel visible when it becomes archived", () => {
    const value = snapshot(9);
    value.channels[0] = {...value.channels[0], status: "archived", archived_at: "2026-10-15T01:00:00Z"};
    expect(initialChannel(value, "chn_global")).toBe("chn_global");
    expect(initialChannel(value)).toBe("chn_build");
  });

  it("loads global history at the snapshot watermark and is connected once the stream opens", async () => {
    const transport = new FakeTransport();
    transport.responses = [snapshot(9), page(8, true, 7)];
    const controller = new RoomController(transport);
    await controller.start();
    expect(transport.requests).toEqual([
      "/api/v1/config",
      "/api/v1/snapshot",
      "/api/v1/messages?channel_id=chn_global&at_or_before_sequence=9&limit=100",
      "/api/v1/events?after_sequence=9",
      "/api/v1/workers/open-commands",
      "/api/v1/members/mem_human/unread"
    ]);
    expect(controller.current().connection).toBe("connecting");
    transport.sources[0].onopen?.();
    expect(controller.current().connection).toBe("connected");
    transport.sources[0].emit("live.snapshot", live("working"));
    expect(controller.current().connection).toBe("connected");
    expect(controller.current().live?.runtime.state).toBe("working");
    expect(controller.current().hasMore).toBe(true);
  });

  it("reopens from the cursor on an EventSource error, keeps the view, and fences the old stream", async () => {
    const transport = new FakeTransport();
    transport.responses = [snapshot(2, "old"), page(1)];
    const controller = new RoomController(transport);
    await controller.start();
    const old = transport.sources[0];
    old.emit("live.snapshot", live("live-old"));
    old.onerror?.();
    // Every loss is shown immediately while reconnecting from the cursor.
    expect(controller.current().connection).toBe("lost");
    expect(controller.current().error).toBeUndefined();
    expect(transport.timers[0].delay).toBe(250);
    transport.runTimer(0);
    await settle();
    expect(old.closed).toBe(true);
    expect(transport.requests).toContain("/api/v1/events?after_sequence=2");
    expect(transport.requests.filter((request) => request === "/api/v1/snapshot")).toHaveLength(1);
    const current = transport.sources[1];
    old.emit("live.snapshot", live("stale-callback"));
    expect(controller.current().live?.runtime.state).toBe("live-old");
    current.emit("live.snapshot", live("fresh-stream"));
    expect(controller.current().live?.runtime.state).toBe("fresh-stream");
  });

  it("advances cursor-only events and coalesces durable invalidations into an authoritative refetch", async () => {
    const transport = new FakeTransport();
    transport.responses = [snapshot(3), page(2), snapshot(8), page(7)];
    const controller = new RoomController(transport);
    await controller.start();
    const source = transport.sources[0];
    source.emit("live.snapshot", live());
    source.emit("durable.cursor", {through_sequence: 6});
    expect(transport.timers).toHaveLength(0);
    source.emit("durable.event", {sequence: 6, event_type: "duplicate"});
    expect(transport.timers).toHaveLength(0);
    source.emit("durable.event", {sequence: 7, event_type: "message.accepted"});
    source.emit("durable.event", {sequence: 8, event_type: "message.accepted"});
    expect(transport.timers).toHaveLength(1);
    transport.runTimer(0);
    await settle();
    expect(transport.requests.filter((request) => request === "/api/v1/snapshot")).toHaveLength(2);
    expect(controller.current().messages[0].id).toBe("msg_7");
    expect(controller.current().messageChange?.reason).toBe("live");
  });

  it.each(["service.resource.updated", "service.resources.reset", "service.runtime.updated"])("%s is a no-op: it advances the cursor and schedules no refetch", async (type) => {
    const transport = new FakeTransport();
    transport.responses = [snapshot(3), page(2)];
    const controller = new RoomController(transport);
    await controller.start();
    const source = transport.sources[0];
    source.emit("live.snapshot", live());
    source.emit("durable.event", {sequence: 7, event_type: type, resource_type: "service", resource_id: "svc_x", resource_revision: 1});
    expect(transport.timers).toHaveLength(0);
    // The cursor moved to 7, so the same sequence again is a duplicate and a real invalidation at it has nothing new to apply.
    source.emit("durable.event", {sequence: 7, event_type: "message.accepted"});
    expect(transport.timers).toHaveLength(0);
    expect(transport.requests.filter((request) => request === "/api/v1/snapshot")).toHaveLength(1);
    // A room event after it still refetches, so the no-op did not disable invalidation.
    source.emit("durable.event", {sequence: 8, event_type: "message.accepted"});
    expect(transport.timers).toHaveLength(1);
  });

  it("coalesces worker.state member reads and keeps a newer live report over a late read", async () => {
    const transport=new FakeTransport(),room=snapshot(3);
    const worker={activity:null,adapter:"claude-stream-json" as const,state:"running" as const,sub_state:"busy" as const,reason:null,reason_detail:null,host_id:"svc_host",model:"m",effort:null,autocompact:null,context:null,resumes_at:null,limits:[],reported_at:"2026-10-29T14:00:00Z"};
    const member={...room.members[0],id:"mem_worker",kind:"agent" as const,mail_paused:false,control_mode:"managed" as const,worker};room.members.unshift(member);
    const first=deferred<Member>(),second=deferred<Member>();transport.memberReads.set("/api/v1/members/mem_worker",[first.promise,second.promise]);transport.responses=[room,page(2)];
    const controller=new RoomController(transport);await controller.start();const source=transport.sources[0];source.emit("live.snapshot",{...live(),members:room.members});
    source.emit("durable.event",{sequence:7,event_type:"worker.state",resource_type:"member",resource_id:"mem_worker"});
    source.emit("durable.event",{sequence:8,event_type:"worker.state",resource_type:"member",resource_id:"mem_worker"});
    expect(transport.requests.filter(path=>path==="/api/v1/members/mem_worker")).toHaveLength(1);
    const stopped={...member,worker:{...worker,state:"stopped" as const,sub_state:null,reported_at:"2026-10-29T14:01:00Z"}};
    source.emit("live.member",stopped);first.resolve(member);await settle();
    expect(controller.current().live?.members.find(member=>member.id==="mem_worker")?.worker?.state).toBe("stopped");
    expect(transport.requests.filter(path=>path==="/api/v1/members/mem_worker")).toHaveLength(2);
    second.resolve(stopped);await settle();expect(transport.requests.filter(path=>path==="/api/v1/snapshot")).toHaveLength(1);expect(controller.current().snapshot?.members.map(member=>member.id)).toEqual(room.members.map(member=>member.id));controller.stop();
  });
  it("a new stream's worker hint does not join an obsolete in-flight member read",async()=>{
    const transport=new FakeTransport(),room=snapshot(3),member=room.members[0];
    const first=deferred<Member>(),second=deferred<Member>();transport.memberReads.set(`/api/v1/members/${member.id}`,[first.promise,second.promise]);
    transport.responses=[room,page(2),room,page(2)];const controller=new RoomController(transport);await controller.start();
    const old=transport.sources[0];old.emit("live.snapshot",live());old.emit("durable.event",{sequence:7,event_type:"worker.state",resource_type:"member",resource_id:member.id});
    await controller.start();const fresh=transport.sources.at(-1)!;fresh.emit("live.snapshot",live());fresh.emit("durable.event",{sequence:8,event_type:"worker.state",resource_type:"member",resource_id:member.id});
    expect(transport.requests.filter(path=>path===`/api/v1/members/${member.id}`)).toHaveLength(2);
    second.resolve({...member,display_name:"Fresh"});await settle();first.resolve(member);await settle();
    expect(controller.current().live?.members.find(item=>item.id===member.id)?.display_name).toBe("Fresh");controller.stop();
  });
  it("host.updated refreshes connected hosts without a room read", async () => {
    const transport=new FakeTransport();transport.responses=[snapshot(3),page(2)];const controller=new RoomController(transport);await controller.start();const source=transport.sources[0];source.emit("live.snapshot",live());await settle();const before=transport.requests.length;
    source.emit("durable.event",{sequence:7,event_type:"host.updated",resource_type:"host",resource_id:"svc_host"});await settle();expect(transport.requests.slice(before)).toEqual(["/api/v1/hosts"]);controller.stop();
  });

  it("reloads open commands on page load and reconnect without a room mutation",async()=>{
    const transport=new FakeTransport();transport.responses=[snapshot(3),page(2),snapshot(3),page(2)];
    const controller=new RoomController(transport);
    const refresh=vi.spyOn(controller.workers,"refreshOpen").mockResolvedValue();
    await controller.start();expect(refresh).toHaveBeenCalledTimes(1);
    await controller.start();expect(refresh).toHaveBeenCalledTimes(2);
    expect(transport.calls.every(call=>!call.init?.method||call.init.method==="GET")).toBe(true);
    controller.stop();
  });

  it("waits for a resumed stream to open before reading commands",async()=>{
    const transport=new FakeTransport();transport.responses=[snapshot(3),page(2)];
    const controller=new RoomController(transport), refresh=vi.spyOn(controller.workers,"refreshOpen").mockResolvedValue();
    await controller.start();const source=transport.sources[0];source.onopen?.();source.emit("live.snapshot",live());
    expect(refresh).toHaveBeenCalledTimes(1);
    source.onerror?.();transport.runTimer(transport.timers.length-1);await settle();
    expect(transport.sources).toHaveLength(2);expect(refresh).toHaveBeenCalledTimes(1);
    transport.sources[1].onopen?.();expect(refresh).toHaveBeenCalledTimes(2);
    transport.sources[1].onopen?.();expect(refresh).toHaveBeenCalledTimes(2);
    controller.stop();
  });

  it("routes worker command hints to the member command owner without a room read", async () => {
    const transport = new FakeTransport(); transport.responses = [snapshot(3), page(2)];
    const controller = new RoomController(transport);
    const told = vi.spyOn(controller.workers, "commandEvent").mockImplementation(() => undefined);
    await controller.start(); const source = transport.sources[0]; source.emit("live.snapshot", live());
    source.emit("durable.event", {sequence:7,event_type:"worker.command",resource_type:"member",resource_id:"mem_a",correlation_id:"wcmd_1"});
    expect(told).toHaveBeenCalledWith("mem_a","wcmd_1");
    expect(transport.requests.filter(path=>path==="/api/v1/snapshot")).toHaveLength(1);
    controller.stop();
  });
  it.each([{resource_id:"mem_a",correlation_id:"wcmd_1"},{resource_type:"host",resource_id:"mem_a",correlation_id:"wcmd_1"},{resource_type:"member",resource_id:"mem_a"},{resource_type:"member",resource_id:123,correlation_id:"wcmd_1"},{resource_type:"member",resource_id:"mem_a",correlation_id:123}])("invalid worker hint recovers the stream", async envelope => {
    const transport = new FakeTransport(); transport.responses = [snapshot(3),page(2)];
    const controller = new RoomController(transport); await controller.start(); const source=transport.sources[0]; source.emit("live.snapshot",live());
    source.emit("durable.event",{sequence:7,event_type:"worker.command",...envelope});
    expect(source.closed).toBe(true); expect(transport.timers).toHaveLength(1); controller.stop();
  });

  it("marks an activation refresh as a resync, never as a live arrival", async () => {
    const transport = new FakeTransport();
    transport.responses = [snapshot(2), page(1), snapshot(5), page(4)];
    const controller = new RoomController(transport);
    await controller.start();
    expect(controller.current().messageChange?.reason).toBe("resync");
    const first = controller.current().messageChange!.serial;
    const refresh = controller.refreshAfterActivation();
    await settle();
    transport.sources.at(-1)!.onopen?.();
    await refresh;
    expect(controller.current().messages[0].id).toBe("msg_4");
    expect(controller.current().messageChange?.reason).toBe("resync");
    expect(controller.current().messageChange!.serial).toBeGreaterThan(first);
  });

  it("a refresh whose latest page overlaps the window joins it, with one history read", async () => {
    const transport = new FakeTransport();
    // Start (newest page, more below), Load older, then a refresh: the latest page starts inside the window and replaces its tail.
    transport.responses = [snapshot(10), page(9, true, 5), page(4, false), snapshot(12), page(10, true, 5)];
    const controller = new RoomController(transport);
    await controller.start();
    await controller.loadOlder();
    expect(controller.current().messages.map((message) => message.id)).toEqual(["msg_4", "msg_9"]);
    const history = () => transport.requests.filter(path => path.startsWith("/api/v1/messages?")).length;
    const before = history();
    await controller.refreshAfterActivation();
    expect(history() - before).toBe(1);
    expect(controller.current().messages.map((message) => message.id)).toEqual(["msg_4", "msg_9", "msg_10"]);
    expect(controller.current().messageChange?.reason).toBe("resync");
    expect(controller.current().hasMore).toBe(false);
  });

  it("a refresh whose latest page does not reach the window replaces it, with one history read", async () => {
    const transport = new FakeTransport();
    transport.responses = [snapshot(10), page(9, true, 5), page(4, false), snapshot(12), page(11, true, 5)];
    const controller = new RoomController(transport);
    await controller.start();
    await controller.loadOlder();
    const history = () => transport.requests.filter(path => path.startsWith("/api/v1/messages?")).length;
    const before = history();
    await controller.refreshAfterActivation();
    expect(history() - before).toBe(1);
    expect(controller.current().messages.map((message) => message.id)).toEqual(["msg_11"]);
    expect(controller.current().hasMore).toBe(true);
    expect(controller.current().olderCursor).toBe(5);
  });

  it("a live refresh never grows the loaded history beyond what the reader had", async () => {
    const transport = new FakeTransport();
    transport.responses = [snapshot(10), page(9, true, 5), snapshot(12), page(11, true, 8), page(6, false)];
    const controller = new RoomController(transport);
    await controller.start();
    const source = transport.sources[0];
    source.emit("live.snapshot", live());
    source.emit("durable.event", {sequence: 11, event_type: "message.accepted"});
    transport.runTimer(0);
    await settle();
    expect(controller.current().messages.map((message) => message.id)).toEqual(["msg_11"]);
    expect(controller.current().hasMore).toBe(true);
    expect(controller.current().olderCursor).toBe(8);
  });

  it("uses channel-scoped cursors for navigation and bounded older history", async () => {
    const transport = new FakeTransport();
    transport.responses = [snapshot(12), page(10), {...page(11, true, 6), messages: []}, page(4, false)];
    const controller = new RoomController(transport);
    await controller.start();
    await controller.selectChannel("chn_build");
    expect(transport.requests).toContain("/api/v1/messages?channel_id=chn_build&at_or_before_sequence=12&limit=100");
    await controller.loadOlder();
    expect(transport.requests).toContain("/api/v1/messages?channel_id=chn_build&at_or_before_sequence=6&limit=100");
    expect(controller.current().hasMore).toBe(false);
  });

  it("blocks automatic paging after failure until an explicit retry succeeds", async () => {
    const transport = new FakeTransport();
    transport.responses = [snapshot(12), page(10, true, 6), new TransportResponseLostError(new TypeError("page unavailable"), true), page(4, true, 2), page(1)];
    const controller = new RoomController(transport);
    await controller.start();
    await controller.loadOlder(true);
    expect(say(controller.olderError)).toBe(unreachableTextFn());
    expect(say(controller.olderError)).not.toContain("page unavailable");
    const count = transport.requests.length;
    await controller.loadOlder(true);
    await controller.loadOlder(true);
    expect(transport.requests).toHaveLength(count);
    expect(controller.current().olderCursor).toBe(6);
    await controller.loadOlder();
    expect(controller.olderError).toBeUndefined();
    await controller.loadOlder(true);
    expect(controller.current().hasMore).toBe(false);
  });

  it("serializes automatic and manual older requests and retires old-channel results", async () => {
    const older = deferred<MessagePage>();
    const transport = new FakeTransport();
    transport.responses = [snapshot(12), page(10, true, 6), older.promise, page(11)];
    const controller = new RoomController(transport);
    await controller.start();
    const loading = controller.loadOlder(true);
    const count = transport.requests.length;
    await controller.loadOlder(true);
    await controller.loadOlder();
    expect(transport.requests).toHaveLength(count);
    await controller.selectChannel("chn_build");
    older.resolve(page(4));
    await loading;
    expect(controller.current().messages.map(message => message.id)).toEqual(["msg_11"]);
    expect(controller.olderError).toBeUndefined();
  });

  it("dismisses only paging error presentation and restores it on a failed explicit retry", async () => {
    const transport = new FakeTransport();
    transport.responses = [snapshot(12), page(10, true, 6), new HTTPError(500), new HTTPError(404), page(4)];
    const controller = new RoomController(transport);
    await controller.start();
    await controller.loadOlder(true);
    const before = transport.requests.length;
    controller.dismissOlderError();
    expect(controller.olderErrorHidden).toBe(true);
    expect(say(controller.olderError)).toBe(serverTextFn());
    await controller.loadOlder(true);
    expect(transport.requests).toHaveLength(before);
    await controller.loadOlder();
    expect(controller.olderErrorHidden).toBe(false);
    expect(say(controller.olderError)).toBe(goneTextFn());
    controller.dismissOlderError();
    await controller.loadOlder();
    expect(controller.olderError).toBeUndefined();
    expect(controller.olderErrorHidden).toBe(false);
  });

  it("resets the old channel's dismissed paging failure on channel change", async () => {
    const transport = new FakeTransport();
    transport.responses = [snapshot(12), page(10, true, 6), new Error("page failed"), page(11)];
    const controller = new RoomController(transport);
    await controller.start();
    await controller.loadOlder(true);
    controller.dismissOlderError();
    await controller.selectChannel("chn_build");
    expect(controller.olderError).toBeUndefined();
    expect(controller.olderErrorHidden).toBe(false);
  });

  it("keeps showing connected while a durable event refreshes the room", async () => {
    const transport = new FakeTransport();
    transport.responses = [snapshot(3), page(2), snapshot(4), page(3)];
    const controller = new RoomController(transport);
    await controller.start();
    transport.sources[0].emit("live.snapshot", live());
    const seen: string[] = [];
    controller.subscribe((view) => seen.push(view.connection));
    transport.sources[0].emit("durable.event", {sequence: 4, event_type: "message.accepted"});
    transport.runTimer(0);
    await settle();
    // The room is re-read beside the open stream, which stays open.
    expect(transport.requests.filter((path) => path === "/api/v1/snapshot")).toHaveLength(2);
    expect(transport.sources).toHaveLength(1);
    expect(transport.sources[0].closed).toBe(false);
    expect(new Set(seen)).toEqual(new Set(["connected"]));
    // Events keep arriving on it; an already-seen sequence is not an error.
    transport.sources[0].emit("durable.event", {sequence: 4, event_type: "message.accepted"});
    expect(controller.current().connection).toBe("connected");
  });

  it("keeps the loss state through backoff attempts until a stream opens", async () => {
    const transport = new FakeTransport();
    transport.responses = [snapshot(3), page(2)];
    const controller = new RoomController(transport);
    await controller.start();
    transport.sources[0].emit("live.snapshot", live());
    // The room is unreachable: the read before each reopen fails the way fetch does with no server, twice, and
    // is answered the third time.
    transport.responses = [new TypeError("Failed to fetch"), new TypeError("Failed to fetch"), {}];
    transport.sources[0].onerror?.();
    expect(controller.current().connection).toBe("lost");
    for (const index of [0, 1]) {
      transport.runTimer(index); await settle();
      transport.sources.at(-1)!.onerror?.();
      expect(controller.current().connection).toBe("lost");
    }
    transport.runTimer(2); await settle();
    transport.sources.at(-1)!.onerror?.();
    expect(controller.current().connection).toBe("lost");
    transport.runTimer(3); await settle();
    // The next attempt does not flip back to reconnecting while it runs.
    expect(controller.current().connection).toBe("lost");
    transport.sources.at(-1)!.onopen?.();
    expect(controller.current().connection).toBe("connected");
  });

  it("keeps one automatic reconnect attempt when the closed stream reports another error", async () => {
    const transport = new FakeTransport(); transport.responses = [snapshot(3), page(2)];
    const controller = new RoomController(transport); await controller.start();
    const source = transport.sources[0]; source.onopen?.();
    source.onerror?.(); source.onerror?.();
    expect(transport.timers.filter(timer => !timer.cancelled)).toHaveLength(1);
    transport.runTimer(0); await settle();
    expect(transport.sources).toHaveLength(2);
    expect(controller.current().connection).toBe("lost");
    transport.sources[1].onopen?.();
    expect(controller.current().connection).toBe("connected");
    controller.stop();
  });

  it("accepts any event as the first frame of a resumed stream", async () => {
    const transport = new FakeTransport();
    transport.responses = [snapshot(1), page(1)];
    const controller = new RoomController(transport);
    await controller.start();
    transport.sources[0].emit("live.member", snapshot(1).members[0]);
    expect(controller.current().connection).not.toBe("lost");
    expect(controller.current().error).toBeUndefined();
    expect(transport.timers).toHaveLength(0);
  });

  it("cancels a stale stream retry when an invalidation resync starts", async () => {
    const transport = new FakeTransport();
    transport.responses = [snapshot(3), page(2), new TransportResponseLostError(new TypeError("room down"), true)];
    const controller = new RoomController(transport);
    await controller.start();
    const source = transport.sources[0];
    source.emit("live.snapshot", live());
    source.emit("durable.event", {sequence: 4, event_type: "message.accepted"});
    source.onerror?.();
    expect(transport.timers).toHaveLength(2);

    transport.runTimer(0);
    await settle();
    expect(transport.timers[1].cancelled).toBe(true);
    expect(transport.timers).toHaveLength(3);
    expect(controller.current().connection).toBe("lost");

    transport.runTimer(2);
    await settle();
    expect(transport.requests).toContain("/api/v1/events?after_sequence=4");
    expect(controller.current().messages[0].id).toBe("msg_2");
  });

  it("ignores a failed older-page request after channel navigation", async () => {
    const older = deferred<MessagePage>();
    const transport = new FakeTransport();
    transport.responses = [snapshot(12), page(10, true, 6), older.promise, {...page(11), messages: []}];
    const controller = new RoomController(transport);
    await controller.start();
    const loading = controller.loadOlder();
    await controller.selectChannel("chn_build");
    older.reject(new Error("stale page failed"));
    await loading;
    expect(controller.current().selectedChannelID).toBe("chn_build");
    expect(controller.current().error).toBeUndefined();
    expect(controller.current().loadingOlder).toBe(false);
  });

  it("does not let resync history overwrite a newer channel selection", async () => {
    const resyncHistory = deferred<MessagePage>();
    const transport = new FakeTransport();
    transport.responses = [
      snapshot(1), page(1),
      snapshot(2), resyncHistory.promise,
      {...page(1), messages: []},
      snapshot(3), {...page(3), messages: []}
    ];
    const controller = new RoomController(transport);
    await controller.start();
    transport.sources[0].emit("live.snapshot", live());
    void controller.refreshAfterActivation();
    await settle();

    await controller.selectChannel("chn_build");
    expect(controller.current().selectedChannelID).toBe("chn_build");
    resyncHistory.resolve(page(2));
    await settle();
    await settle();

    expect(controller.current().selectedChannelID).toBe("chn_build");
    expect(transport.requests).toContain("/api/v1/messages?channel_id=chn_build&at_or_before_sequence=3&limit=100");
    expect(transport.sources).toHaveLength(1);
    expect(transport.requests).toContain("/api/v1/events?after_sequence=1");
  });
});

describe("message admission", () => {
  const request: MessageCreateRequest = {
    channel_id: "chn_global",
    recipient_member_ids: ["mem_human", "mem_agent"],
    priority: "urgent",
    content: {format: "text/plain", text: "mixed recipients"},
    reply_to_message_id:null, selector_provenance:null
  };
  const admitted = (): MessageAdmissionResponse => ({
    message: {id: "msg_new", accepted_sequence: 3, sender_member_id: "mem_human", channel_id: "chn_global", recipient_member_ids: ["mem_human", "mem_agent"], content: {format: "text/plain", text: "mixed recipients"}, priority: "urgent", created_at: "2026-01-01T00:00:00Z"},
    idempotency_replayed: false
  });

  it.each(["chn_global", "chn_build"])("a message admitted to %s raises the first-page bound for search", async (channelID) => {
    const transport = new FakeTransport();
    transport.responses = [snapshot(10), page(9), {messages: [], has_more: false, next_at_or_before_sequence: 0}];
    const sent = admitted();
    transport.messageResponses = [{...sent, message: {...sent.message, channel_id: channelID, accepted_sequence: 13}}];
    const controller = new RoomController(transport);
    await controller.start();
    await controller.submitMessage({...request, channel_id: channelID});
    await controller.searchMessages({q: "word"});
    expect(transport.requests).toContain("/api/v1/messages?q=word&at_or_before_sequence=13&limit=20");
    expect(controller.current().messageFeedRevision ?? 0).toBe(0);
  });

  it("posts one mixed-recipient body with a fresh idempotency key", async () => {
    const transport = new FakeTransport();
    transport.messageResponses = [admitted()];
    const controller = new RoomController(transport);
    await controller.submitMessage(request);
    const call = transport.calls.find((item) => item.path === "/api/v1/messages" && item.init?.method === "POST");
    expect(JSON.parse(String(call?.init?.body))).toEqual(request);
    expect(new Headers(call?.init?.headers).get("Idempotency-Key")).toMatch(/^[0-9a-f-]{36}$/);
  });

  it("reuses the exact body and key only after transport response loss", async () => {
    const transport = new FakeTransport();
    transport.messageResponses = [new TransportResponseLostError(), admitted()];
    transport.responses = [snapshot(2),page(1)];
    const controller = new RoomController(transport);
    await controller.start();
    await expect(controller.submitMessage(request)).rejects.toBeInstanceOf(TransportResponseLostError);
    expect(controller.current().submission?.state).toBe("uncertain");
    expect(say(controller.current().submission?.message)).toBe("It may have been sent. Retry won't send it twice.");
    await expect(controller.submitMessage({...request, content: {format: "text/plain", text: "different"}})).rejects.toThrow("Resolve the previous exact message");
    expect(transport.calls.filter((item) => item.path === "/api/v1/messages" && item.init?.method === "POST")).toHaveLength(1);
    await controller.retryUncertainMessage();
    const posts = transport.calls.filter((item) => item.path === "/api/v1/messages" && item.init?.method === "POST");
    expect(posts).toHaveLength(2);
    expect(posts[1].init?.body).toBe(posts[0].init?.body);
    expect(new Headers(posts[1].init?.headers).get("Idempotency-Key")).toBe(new Headers(posts[0].init?.headers).get("Idempotency-Key"));
    expect(controller.current().submission).toBeUndefined();
  });

  it("does not retain a retry token after a definite server rejection", async () => {
    const transport = new FakeTransport();
    transport.messageResponses = [new HTTPError(400, {error: {code: "invalid_request", message: "bad", details: {}}})];
    const controller = new RoomController(transport);
    await expect(controller.submitMessage(request)).rejects.toMatchObject({status: 400});
    expect(controller.current().submission).toBeUndefined();
    await expect(controller.retryUncertainMessage()).rejects.toThrow("no uncertain");
    expect(transport.calls.filter((item) => item.path === "/api/v1/messages")).toHaveLength(1);
  });
});

describe("room administration synchronization", () => {
  it("retains exact channel creation through refresh/navigation and refuses a changed draft", async () => {
    const transport = new FakeTransport();
    transport.responses = [snapshot(1), page(1), snapshot(2), page(1), {messages: [], has_more: false}, snapshot(3), {messages: [], has_more: false}];
    transport.channelResponses = [new TransportResponseLostError(), {id: "chn_created"}];
    const controller = new RoomController(transport);
    await controller.start();
    const draft = {name: "original", description: "Original description"};
    await expect(controller.createChannel(draft)).rejects.toBeInstanceOf(TransportResponseLostError);
    await settle();
    expect(controller.current().snapshot?.through_sequence).toBe(2);
    await controller.selectChannel("chn_build");
    draft.name = "edited";
    expect(controller.current().channelCreation).toMatchObject({state: "uncertain", name: "original", description: "Original description"});
    await expect(controller.createChannel(draft)).rejects.toThrow("previous exact channel creation");
    const posts = () => transport.calls.filter((call) => call.path === "/api/v1/channels" && call.init?.method === "POST");
    expect(posts()).toHaveLength(1);
    await controller.retryChannelCreation();
    expect(posts()).toHaveLength(2);
    expect(posts()[1].init).toEqual(posts()[0].init);
    expect(JSON.parse(posts()[1].init!.body as string)).toEqual({name: "original", description: "Original description"});
    expect(new Headers(posts()[0].init?.headers).get("Idempotency-Key")).toMatch(/^[0-9a-f-]{36}$/);
    expect(controller.current().channelCreation).toBeUndefined();
    expect(controller.current().selectedChannelID).toBe("chn_build");
    await expect(controller.retryChannelCreation()).rejects.toThrow("no uncertain channel creation");
  });

  it("retains a lost retry and clears a definite rejection so a fresh draft gets a new key", async () => {
    const transport = new FakeTransport();
    transport.responses = [snapshot(1), page(1), snapshot(2), page(1), snapshot(3), page(1), snapshot(4), page(1), snapshot(5), page(1)];
    transport.channelResponses = [new TransportResponseLostError(), new TransportResponseLostError(), new HTTPError(400, {error: {code: "invalid_request"}}), {id: "chn_new"}];
    const controller = new RoomController(transport);
    await controller.start();
    await expect(controller.createChannel({name: "old"})).rejects.toBeInstanceOf(TransportResponseLostError);
    await settle();
    await expect(controller.retryChannelCreation()).rejects.toBeInstanceOf(TransportResponseLostError);
    await settle();
    expect(controller.current().channelCreation?.state).toBe("uncertain");
    await expect(controller.retryChannelCreation()).rejects.toBeInstanceOf(HTTPError);
    await settle();
    expect(controller.current().channelCreation).toBeUndefined();
    await controller.createChannel({name: "new"});
    const posts = transport.calls.filter((call) => call.path === "/api/v1/channels" && call.init?.method === "POST");
    expect(posts).toHaveLength(4);
    expect(posts[1].init).toEqual(posts[0].init);
    expect(posts[2].init).toEqual(posts[0].init);
    expect(new Headers(posts[3].init?.headers).get("Idempotency-Key")).not.toBe(new Headers(posts[0].init?.headers).get("Idempotency-Key"));
  });

  it("uses only the frozen public routes with exact revision-bearing bodies", async () => {
    const transport = new FakeTransport();
    transport.responses = [snapshot(2), page(1)];
    const controller = new RoomController(transport);
    await controller.start();
    const invoke = async (action: () => Promise<unknown>) => {
      transport.responses.push({}, snapshot(3), page(2));
      await action();
    };
    await invoke(() => controller.createChannel({name: "design", description: "Design work"}));
    await invoke(() => controller.updateChannel("chn_build", {expected_revision: 3, name: "engineering", description: "Build work"}));
    await invoke(() => controller.archiveChannel("chn_build", {expected_revision: 4}));
    await invoke(() => controller.deleteChannel("chn_build", {expected_revision: 4}));
    await invoke(() => controller.updateCohort("chn_build", {expected_revision: 5, member_ids: ["mem_agent"]}));
    await invoke(() => controller.updateInstruction("chn_build", {expected_revision: 6, text: "Review first"}));
    await invoke(() => controller.updateInstruction("chn_build", {expected_revision: 7, text: ""}));
    await invoke(() => controller.updateMember("mem_agent", {expected_revision: 7, display_name: "Builder", description: "Implementation"}));
    await invoke(() => controller.dismissMember("mem_agent", {expected_revision: 8, confirm: true, options: {delete_native_session: false}, idempotency_key: "webui-dismiss-1"}));
    await invoke(() => controller.updateMemberProfile("mem_agent", {expected_revision: 8, profile: "coordinator"}));

    const mutations = transport.calls.filter((call) => call.init?.method).map((call) => ({
      path: call.path,
      method: call.init!.method,
      body: call.init!.body ? JSON.parse(String(call.init!.body)) : undefined
    }));
    expect(mutations).toEqual([
      {path: "/api/v1/channels", method: "POST", body: {name: "design", description: "Design work"}},
      {path: "/api/v1/channels/chn_build", method: "PATCH", body: {expected_revision: 3, name: "engineering", description: "Build work"}},
      {path: "/api/v1/channels/chn_build:archive", method: "POST", body: {expected_revision: 4}},
      {path: "/api/v1/channels/chn_build:delete", method: "POST", body: {expected_revision: 4}},
      {path: "/api/v1/channels/chn_build/cohort", method: "PUT", body: {expected_revision: 5, member_ids: ["mem_agent"]}},
      {path: "/api/v1/channels/chn_build/instructions", method: "PUT", body: {expected_revision: 6, text: "Review first"}},
      {path: "/api/v1/channels/chn_build/instructions", method: "PUT", body: {expected_revision: 7, text: ""}},
      {path: "/api/v1/members/mem_agent", method: "PATCH", body: {expected_revision: 7, display_name: "Builder", description: "Implementation"}},
      {path: "/api/v1/members/mem_agent:dismiss", method: "POST", body: {expected_revision: 8, confirm: true, options: {delete_native_session: false}, idempotency_key: "webui-dismiss-1"}},
      {path: "/api/v1/members/mem_agent/profile", method: "PUT", body: {expected_revision: 8, profile: "coordinator"}}
    ]);
    const create = transport.calls.find((call) => call.path === "/api/v1/channels" && call.init?.method === "POST");
    expect(new Headers(create?.init?.headers).get("Idempotency-Key")).toMatch(/^[0-9a-f-]{36}$/);
  });

  it("refreshes authoritative revisions after a definitive conflict while preserving the original error", async () => {
    const transport = new FakeTransport();
    const newer = snapshot(6);
    newer.members[0] = {...newer.members[0], revision: 4, display_name: "Already changed"};
    transport.responses = [snapshot(2), page(1), new HTTPError(409, {error: {code: "revision_conflict", message: "stale revision", details: {}}}), newer, page(5)];
    const controller = new RoomController(transport);
    await controller.start();
    await expect(controller.updateMember("mem_human", {expected_revision: 1, display_name: "Mine", description: ""})).rejects.toMatchObject({status: 409});
    expect(controller.current().snapshot?.members[0]).toMatchObject({revision: 4, display_name: "Already changed"});
    expect(transport.requests.filter((path) => path === "/api/v1/snapshot")).toHaveLength(2);
  });
});

describe("browser transport", () => {
  const activatedSession = () => ({tabID:"0123456789abcdef0123456789abcdef",loadID:"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",csrfToken: "memory-only-token", state:"ready", wait:async()=>()=>{}, refused:()=>{}, checkStream:async()=>{}, track:()=>()=>{}});
  it("retains CSRF only in memory and injects it only for mutations", async () => {
    const fetchMock = vi.fn(async (_input: RequestInfo | URL, _init?: RequestInit) => new Response(`{"ok":true}`, {
      status: 200, headers: {"Content-Type": "application/json"}
    }));
    vi.stubGlobal("fetch", fetchMock);
    const transport = createBrowserTransport(activatedSession(), `/test/c/${"n".repeat(43)}/`);
    await transport.fetchJSON("/api/v1/snapshot");
    await transport.fetchJSON("/api/v1/messages", {method: "POST", headers: {"Content-Type": "application/json"}});

    const getHeaders = new Headers((fetchMock.mock.calls[0][1] as RequestInit).headers);
    const postHeaders = new Headers((fetchMock.mock.calls[1][1] as RequestInit).headers);
    expect(getHeaders.has("X-Teamup-CSRF")).toBe(false);
    expect(postHeaders.get("X-Teamup-CSRF")).toBe("memory-only-token");
    vi.unstubAllGlobals();
  });

  it("distinguishes transport response loss from a definite HTTP rejection", async () => {
    vi.stubGlobal("fetch", vi.fn(async () => { throw new TypeError("network lost"); }));
    const transport = createBrowserTransport(activatedSession(), `/test/c/${"n".repeat(43)}/`);
    await expect(transport.fetchJSON("/api/v1/messages", {method: "POST"})).rejects.toBeInstanceOf(TransportResponseLostError);
    vi.stubGlobal("fetch", vi.fn(async () => new Response(`{"error":{"code":"invalid_request","message":"bad","details":{}}}`, {
      status: 400, headers: {"Content-Type": "application/json"}
    })));
    await expect(transport.fetchJSON("/api/v1/messages", {method: "POST"})).rejects.toMatchObject({status: 400});
    vi.unstubAllGlobals();
  });

  it("keeps mutation identity on ambiguous 5xx but accepts an explicit pre-send proof", async () => {
    const transport = createBrowserTransport(activatedSession(), `/test/c/${"n".repeat(43)}/`);
    vi.stubGlobal("fetch", vi.fn(async () => new Response(`{"error":{"code":"upstream_unavailable"}}`, {
      status: 502, headers: {"X-Teamup-Proxy-Admission": "unknown"}
    })));
    await expect(transport.fetchJSON("/api/v1/messages", {method: "POST"})).rejects.toBeInstanceOf(TransportResponseLostError);
    vi.stubGlobal("fetch", vi.fn(async () => new Response(`{"error":{"code":"upstream_unavailable"}}`, {
      status: 502, headers: {"X-Teamup-Proxy-Admission": "not-sent"}
    })));
    await expect(transport.fetchJSON("/api/v1/messages", {method: "POST"})).rejects.toMatchObject({status: 502});
    vi.stubGlobal("fetch", vi.fn(async () => new Response(`{"error":{"code":"core_failure"}}`, {status: 503})));
    await expect(transport.fetchJSON("/api/v1/messages", {method: "POST"})).rejects.toBeInstanceOf(TransportResponseLostError);
    await expect(transport.fetchJSON("/api/v1/snapshot", {method: "GET"})).rejects.toMatchObject({status: 503});
    vi.unstubAllGlobals();
  });
});

describe("canonical member updates and view-scoped submission",()=>{
  it("replaces the full canonical live member and rejects the removed live encoding",async()=>{
    const transport=new FakeTransport();transport.responses=[snapshot(2),page(1)];
    const controller=new RoomController(transport);await controller.start();
    transport.sources[0].emit("live.snapshot",live());
    const member={...snapshot(2).members[0],id:"mem_agent",kind:"agent",activity:{status:"busy" as const,reason:null,observed_at:"2026-01-01T00:00:00Z",historical:false},mail_paused:true,worker:null,control_mode:"byoc" as const};
    transport.sources[0].emit("live.member",member);
    expect(controller.current().live?.members).toEqual([member]);
    const changed={...member,presence:"offline" as const,runtime: null, activity:{status:"unavailable" as const,reason:{code:"quota",summary:"Quota exhausted",retry_at:null},observed_at:"2026-01-01T00:00:01Z",historical:true}};
    transport.sources[0].emit("live.member",changed);
    expect(controller.current().live?.members).toEqual([changed]);
    // The removed flat status shape is refused like the older live encoding.
    transport.sources[0].emit("live.member",{...member,activity:undefined,status:"busy"});
    expect(controller.current().connection).toBe("lost");
  });
  it("rejects the removed live member encoding",async()=>{
    const transport=new FakeTransport();transport.responses=[snapshot(2),page(1)];
    const controller=new RoomController(transport);await controller.start();
    transport.sources[0].emit("live.snapshot",live());
    transport.sources[0].emit("live.member",{member_id:"mem_agent",online:true});
    expect(controller.current().connection).toBe("lost");
  });
  it("lets a new view send and never appends a late result into that channel",async()=>{
    const transport=new FakeTransport();transport.responses=[snapshot(2),page(1),{messages:[],has_more:false}];
    const pending=deferred<MessageAdmissionResponse>();
    const request:MessageCreateRequest={channel_id:"chn_global",recipient_member_ids:["mem_agent"],priority:"normal",content:{format:"text/plain",text:"old view"},reply_to_message_id:null,selector_provenance:null};
    const response:MessageAdmissionResponse={message:{id:"msg_oldview",accepted_sequence:3,sender_member_id:"mem_human",channel_id:"chn_global",recipient_member_ids:["mem_agent"],priority:"normal",content:request.content,created_at:"2026-01-01T00:00:00Z"},idempotency_replayed:false};
    transport.messageResponses=[pending.promise,{...response,message:{...response.message,id:"msg_newview",channel_id:"chn_build"}}];
    const controller=new RoomController(transport);await controller.start();
    const original=controller.submitMessage(request);
    expect(controller.current().submission?.state).toBe("sending");
    await controller.selectChannel("chn_build");
    expect(controller.current().submission).toBeUndefined();
    await controller.submitMessage({...request,channel_id:"chn_build"});
    pending.resolve(response);await original;
    expect(controller.current().selectedChannelID).toBe("chn_build");
    expect(controller.current().messages.map(m=>m.id)).toEqual(["msg_newview"]);
    transport.responses.push({messages:[],has_more:false});
    await controller.selectChannel("chn_global");
    expect(controller.current().submission).toBeUndefined();
  });
  it("retains an uncertain original key/body across navigation and reconnect",async()=>{
    const transport=new FakeTransport();transport.responses=[snapshot(2),page(1),{messages:[],has_more:false},{messages:[],has_more:false}];
    const request:MessageCreateRequest={channel_id:"chn_global",recipient_member_ids:["mem_agent"],priority:"urgent",content:{format:"text/plain",text:"retained"},reply_to_message_id:null,selector_provenance:null};
    transport.messageResponses=[new TransportResponseLostError(),{message:{id:"msg_exact",accepted_sequence:3,sender_member_id:"mem_human",channel_id:"chn_global",recipient_member_ids:["mem_agent"],priority:"urgent",content:request.content,created_at:"2026-01-01T00:00:00Z"},idempotency_replayed:true}];
    const controller=new RoomController(transport);await controller.start();
    await expect(controller.submitMessage(request)).rejects.toBeInstanceOf(TransportResponseLostError);
    await controller.selectChannel("chn_build");
    expect(controller.current().submission).toBeUndefined();
    await controller.selectChannel("chn_global");
    expect(controller.current().submission?.state).toBe("uncertain");
    await controller.retryUncertainMessage();
    const posts=transport.calls.filter(c=>c.init?.method==="POST");
    expect(posts).toHaveLength(2);expect(posts[1].init?.body).toBe(posts[0].init?.body);
    expect(new Headers(posts[1].init?.headers).get("Idempotency-Key")).toBe(new Headers(posts[0].init?.headers).get("Idempotency-Key"));
  });
  it("shows late response loss in its original view and can retry it while another channel is open",async()=>{
    const transport=new FakeTransport();transport.responses=[snapshot(2),page(1),{messages:[],has_more:false}];
    const pending=deferred<MessageAdmissionResponse>();
    const request:MessageCreateRequest={channel_id:"chn_global",recipient_member_ids:["mem_agent"],priority:"normal",content:{format:"text/plain",text:"late loss"},reply_to_message_id:null,selector_provenance:null};
    const response:MessageAdmissionResponse={message:{id:"msg_lateloss",accepted_sequence:3,sender_member_id:"mem_human",channel_id:"chn_global",recipient_member_ids:["mem_agent"],priority:"normal",content:request.content,created_at:"2026-01-01T00:00:00Z"},idempotency_replayed:true};
    transport.messageResponses=[pending.promise,response];
    const controller=new RoomController(transport);await controller.start();
    const original=controller.submitMessage(request);
    await controller.selectChannel("chn_build");
    pending.reject(new TransportResponseLostError());
    await expect(original).rejects.toBeInstanceOf(TransportResponseLostError);
    expect(controller.current().submission).toBeUndefined();
    expect(controller.current().messageSubmissions?.chn_global?.state).toBe("uncertain");
    await controller.retryUncertainMessage("chn_global");
    expect(controller.current().selectedChannelID).toBe("chn_build");
    expect(controller.current().messages).toEqual([]);
    expect(controller.current().messageSubmissions).toEqual({});
    const posts=transport.calls.filter(c=>c.init?.method==="POST");
    expect(posts[1].init?.body).toBe(posts[0].init?.body);
    expect(new Headers(posts[1].init?.headers).get("Idempotency-Key")).toBe(new Headers(posts[0].init?.headers).get("Idempotency-Key"));
  });
});

describe("seen read state",()=>{
  const at="2026-01-01T00:00:00Z";
  it("keeps the first seen time when a later read lacks it, and never lets unread replace a final state",()=>{
    const merged=mergeReadState([{member_id:"a", owes_reply: true, seen_at: at, reply_state: null, replied_at: null},{member_id:"b", owes_reply: true, seen_at: at, reply_state: null, replied_at: null}],
      [{member_id:"a", owes_reply: true, seen_at: null, reply_state: null, replied_at: null},{member_id:"b", owes_reply: true, seen_at: null, reply_state: null, replied_at: null}]);
    expect(merged).toEqual([{member_id:"a", owes_reply: true, seen_at: at, reply_state: null, replied_at: null},{member_id:"b", owes_reply: true, seen_at: at, reply_state: null, replied_at: null}]);
  });
  it("takes a newly reported seen time and keeps it through Seen write",()=>{
    const seen=mergeReadState([{member_id:"a", owes_reply: true, seen_at: null, reply_state: null, replied_at: null}],[{member_id:"a", owes_reply: true, seen_at: at, reply_state: null, replied_at: null}]);
    expect(seen).toEqual([{member_id:"a", owes_reply: true, seen_at: at, reply_state: null, replied_at: null}]);
    expect(mergeReadState(seen,[{member_id:"a", owes_reply: true, seen_at: "2026-01-01T00:01:00Z", reply_state: null, replied_at: null}]))
      .toEqual([{member_id:"a", owes_reply: true, seen_at: at, reply_state: null, replied_at: null}]);
  });
});

describe("finding a replied-to message",()=>{
  it("stops looking when the reader switches channel while an older page loads",async()=>{
    const transport=new FakeTransport();
    // global opens with more history below sequence 8.
    transport.responses=[snapshot(9),page(8,true,7)];
    const controller=new RoomController(transport);await controller.start();
    transport.sources[0].emit("live.snapshot",live());
    const held=deferred<MessagePage>();
    transport.responses=[held.promise];
    const search=controller.loadThrough("msg_missing");
    await settle();
    // The reader opens build (which also has older history) meanwhile.
    transport.responses=[page(20,true,19)];
    await controller.selectChannel("chn_build");
    held.resolve(page(7));
    expect(await search).toBe(false);
    // No page of build was read for the old search.
    expect(transport.requests.filter((path)=>path.includes("chn_build")&&path.includes("at_or_before_sequence=19"))).toHaveLength(0);
  });
});

describe("mailbox read state, badges and presentation Seen write",()=>{
  const at="2026-01-01T00:00:00Z";
  it("a refresh's late history never turns an Seen write from the open stream back to unread",async()=>{
    const transport=new FakeTransport();
    transport.responses=[snapshot(3),history(tracked("msg_2",2,[["mem_agent","unseen"]]))];
    const controller=new RoomController(transport);await controller.start();
    const source=transport.sources[0];source.emit("live.snapshot",live());
    // A new message starts a refresh; its history response is held back.
    const held=deferred<MessagePage>();
    transport.responses=[snapshot(4),held.promise];
    source.emit("durable.event",{sequence:4,event_type:"message.accepted"});
    transport.runTimer(0);await settle();
    // Meanwhile the open stream reports the Seen write, and it is read.
    transport.messageReads.set("msg_2",[tracked("msg_2",2,[["mem_agent","seen"]])]);
    source.emit("durable.event",readUpdate(5,"msg_2"));
    await settle();
    // no read starts while the refresh is out.
    expect(transport.requests.filter((path)=>/batch-get/.test(path))).toHaveLength(0);
    // The stale history arrives last; the stream will not repeat event 5, so the change is read once its collection time passes after the refresh answers.
    held.resolve(history(tracked("msg_2",2,[["mem_agent","unseen"]])));await settle();
    {const index=transport.timers.map((timer,at)=>({timer,at})).filter(({timer})=>!timer.cancelled&&timer.delay>=50&&timer.delay<=100).at(-1)!.at;transport.runTimer(index);}await settle();
    expect(readers(controller,"msg_2")).toEqual(["mem_agent"]);
    expect(transport.sources).toHaveLength(1);
    expect(controller.current().connection).toBe("connected");
  });

  const tracked=(id:string,sequence:number,states:Array<[string,"unseen"|"seen"]>,channel="chn_global"):Message=>({id,accepted_sequence:sequence,sender_member_id:"mem_agent",channel_id:channel,
    recipient_member_ids:states.map(([member])=>member),content:{format:"text/plain",text:id},priority:"normal",created_at:at,
    read_state:states.map(([member_id,state])=>({member_id,owes_reply:false,seen_at:state==="seen"?at:null,reply_state:null,replied_at:null}))});
  const history=(...messages:Message[]):MessagePage=>({messages,has_more:false});
  const readUpdate=(sequence:number,id:string)=>({sequence,event_type:"message.read_state.updated",committed_at:at,actor_role:"agent",resource_type:"message",resource_id:id});
  const readers=(controller:RoomController,id:string)=>readReceipts(controller.current().messages.find(m=>m.id===id)!).seen.map(item=>item.member_id);
  const posts=(transport:FakeTransport,suffix:string)=>transport.calls.filter(c=>c.init?.method==="POST"&&c.path.endsWith(suffix));

  describe("a new message is applied where it belongs, without reading the room",()=>{
    const accepted=(sequence:number,id:string)=>({sequence,event_type:"message.accepted",committed_at:at,actor_role:"agent",resource_type:"message",resource_id:id});
    const fire=async(transport:FakeTransport)=>{transport.runTimer(transport.timers.length-1);await settle();};
    const started=async(...shown:Message[])=>{
      const transport=new FakeTransport();
      transport.responses=[snapshot(2),history(...shown)];
      const controller=new RoomController(transport);await controller.start();
      transport.sources[0].emit("live.snapshot",live());
      return {transport,controller,source:transport.sources[0]};
    };
    const idsOf=(controller:RoomController)=>controller.current().messages.map((message)=>message.id);
    const since=(transport:FakeTransport,from:number)=>transport.requests.slice(from);

    it("reads that one message and nothing else for the open channel, and shows it at its sequence",async()=>{
      const {transport,controller,source}=await started(tracked("msg_1",1,[["mem_agent","unseen"]]),tracked("msg_9",9,[["mem_agent","unseen"]]));
      transport.messageReads.set("msg_5",[tracked("msg_5",5,[["mem_agent","unseen"]])]);
      const before=transport.requests.length;
      source.emit("durable.event",accepted(3,"msg_5"));await fire(transport);
      expect(since(transport,before)).toEqual(["/api/v1/messages:batch-get?message_ids=msg_5"]);
      expect(idsOf(controller)).toEqual(["msg_1","msg_5","msg_9"]);
      expect(controller.current().messageChange?.reason).toBe("live");
      expect(controller.current().messageFeedRevision).toBe(1);
    });

    it("refreshes a shown bookmark by batch read and tells the open list about unshown changes", async () => {
      const original = tracked("msg_1",1,[["mem_human","unseen"]]);
      const {transport,controller,source} = await started({...original, bookmarked: false});
      const changed = vi.fn();
      controller.subscribeBookmarkEvents(changed);
      transport.messageReads.set(original.id,[{...original, bookmarked: true}]);
      const before = transport.requests.length;
      source.emit("durable.event", {...accepted(3,original.id), event_type: "message.bookmark.updated"});
      await fire(transport);
      expect(since(transport,before)).toEqual(["/api/v1/messages:batch-get?message_ids=msg_1"]);
      expect(controller.current().messages[0].bookmarked).toBe(true);
      source.emit("durable.event", {...accepted(4,"msg_unshown"), event_type: "message.bookmark.updated"});
      expect(changed).toHaveBeenCalledTimes(2);
      expect(since(transport,before)).toHaveLength(1);
    });

    it("a message in another channel renders nothing, reads only itself, and still moves the feed",async()=>{
      const {transport,controller,source}=await started(tracked("msg_1",1,[["mem_agent","unseen"]]));
      transport.messageReads.set("msg_b",[tracked("msg_b",5,[["mem_agent","unseen"]],"chn_build")]);
      const before=transport.requests.length;
      source.emit("durable.event",accepted(3,"msg_b"));await fire(transport);
      expect(since(transport,before)).toEqual(["/api/v1/messages:batch-get?message_ids=msg_b"]);
      expect(idsOf(controller)).toEqual(["msg_1"]);
      expect(controller.current().messageFeedRevision).toBe(1);
    });

    it("the caller as a recipient reads the unread summary, not the inbox",async()=>{
      const {transport,controller,source}=await started();
      const mine=tracked("msg_m",5,[["mem_human","unseen"]]);
      transport.messageReads.set("msg_m",[mine]);
      transport.inboxResponses=[inbox({messages:[mine]})];
      const before=transport.requests.length;
      source.emit("durable.event",accepted(3,"msg_m"));await fire(transport);transport.runPending();await settle();
      expect(since(transport,before).map((path)=>path.replace(/\?.*/,""))).toEqual(["/api/v1/messages:batch-get","/api/v1/members/mem_human/unread"]);
      expect(controller.current().inbox?.byChannel).toEqual({chn_global:1});
      expect(controller.current().inbox?.unreadTotal).toBe(1);
    });

    it("the sender's own copy is shown once, with the newer read state",async()=>{
      const own=tracked("msg_own",5,[["mem_agent","unseen"]]);
      const {transport,controller,source}=await started(own);
      expect(readers(controller,"msg_own")).toEqual([]);
      transport.messageReads.set("msg_own",[tracked("msg_own",5,[["mem_agent","seen"]])]);
      source.emit("durable.event",accepted(3,"msg_own"));await fire(transport);
      expect(idsOf(controller)).toEqual(["msg_own"]);
      expect(readers(controller,"msg_own")).toEqual(["mem_agent"]);
    });

    it("failed reads resync; successful bursts and gone messages update only their messages",async()=>{
      const spy=vi.spyOn(console,"warn").mockImplementation(()=>undefined);
      const {transport,controller,source}=await started(tracked("msg_1",1,[["mem_agent","unseen"]]));
      const snapshots=()=>transport.requests.filter((path)=>path==="/api/v1/snapshot").length;
      // A 500: the old data stays, the notice says so, and one authoritative read follows.
      transport.messageReads.set("msg_5",[new HTTPError(500)]);
      source.emit("durable.event",accepted(3,"msg_5"));await fire(transport);
      expect(controller.current().outOfDate).toBe(true);
      transport.responses=[snapshot(3),history(tracked("msg_1",1,[["mem_agent","unseen"]]),tracked("msg_5",5,[["mem_agent","unseen"]]))];
      await fire(transport);
      expect(snapshots()).toBe(2);
      expect(controller.current().outOfDate).toBe(false);
      // A different message than the one asked for.
      transport.messageReads.set("msg_6",[tracked("msg_other",6,[["mem_agent","unseen"]])]);
      source.emit("durable.event",accepted(4,"msg_6"));await fire(transport);
      expect(controller.current().outOfDate).toBe(true);
      transport.responses=[snapshot(4),history(tracked("msg_1",1,[["mem_agent","unseen"]]),tracked("msg_6",6,[["mem_agent","unseen"]]))];
      await fire(transport);
      expect(snapshots()).toBe(3);
      expect(controller.current().outOfDate).toBe(false);
      // a burst of up to 40 announcements is applied message by message, with no room scan.
      const messageReads=()=>transport.requests.filter((path)=>/^\/api\/v1\/messages:batch-get\?message_ids=msg_bulk/.test(path)).length;
      for(let index=0;index<40;index++){
        transport.messageReads.set(`msg_bulk_${index}`,[tracked(`msg_bulk_${index}`,10+index,[["mem_agent","unseen"]])]);
        source.emit("durable.event",accepted(10+index,`msg_bulk_${index}`));
      }
      await fire(transport);await fire(transport);
      // the 40 announced together are read in one request.
      expect(messageReads()).toBe(1);
      expect(snapshots()).toBe(3);
      // A deleted message: dropped with its copy, no read of the room, and the views move.
      transport.messageReads.set("msg_1",[new HTTPError(404)]);
      const feed=controller.current().messageFeedRevision??0;
      source.emit("durable.event",accepted(70,"msg_1"));await fire(transport);
      expect(idsOf(controller)).not.toContain("msg_1");
      expect(idsOf(controller).filter(id=>id.startsWith("msg_bulk_"))).toHaveLength(40);
      expect(snapshots()).toBe(3);
      expect(controller.current().messageFeedRevision).toBe(feed+1);
      spy.mockRestore();
    });

    it("a re-read whose snapshot is older than a message applied from the stream keeps that message",async()=>{
      const {transport,controller,source}=await started(tracked("msg_1",1,[["mem_agent","unseen"]]));
      transport.messageReads.set("msg_5",[tracked("msg_5",5,[["mem_agent","unseen"]])]);
      source.emit("durable.event",accepted(3,"msg_5"));await fire(transport);
      expect(idsOf(controller)).toEqual(["msg_1","msg_5"]);
      transport.responses=[snapshot(3),history(tracked("msg_1",1,[["mem_agent","unseen"]]))];
      source.emit("durable.event",{sequence:4,event_type:"message.accepted"});await fire(transport);
      expect(transport.requests.filter((path)=>path==="/api/v1/snapshot")).toHaveLength(2);
      expect(idsOf(controller)).toEqual(["msg_1","msg_5"]);
    });

    it("a burst of 40 announcements updates only their messages; a larger one reads the window once",async()=>{
      const {transport,controller,source}=await started();
      const reads=()=>transport.requests.filter((path)=>/^\/api\/v1\/messages:batch-get\?message_ids=msg_page_/.test(path)).length;
      const snapshots=()=>transport.requests.filter((path)=>path==="/api/v1/snapshot").length;
      for(let index=0;index<40;index++){
        transport.messageReads.set(`msg_page_${index}`,[tracked(`msg_page_${index}`,10+index,[["mem_agent","unseen"]])]);
        source.emit("durable.event",accepted(3+index,`msg_page_${index}`));
      }
      await fire(transport);
      expect(reads()).toBe(1);
      expect(snapshots()).toBe(1);
      expect(idsOf(controller)).toHaveLength(40);
      // more than 40 announced together (the replay after a dropped stream) is one window read, not one read each.
      transport.responses=[snapshot(101),history(...Array.from({length:40},(_,index)=>tracked(`msg_latest_${index}`,62+index,[["mem_agent","unseen"]])))];
      for(let index=0;index<41;index++) source.emit("durable.event",accepted(60+index,`msg_page_extra_${index}`));
      for(let index=0;index<41;index++) transport.messageReads.set(`msg_page_extra_${index}`,[new HTTPError(404)]);
      await fire(transport);await fire(transport);
      // the refresh read the window once; the announced messages it didn't read are read once after it (they are gone here).
      expect(reads()).toBe(2);
      expect(snapshots()).toBe(2);
      expect(idsOf(controller)).toHaveLength(40);
    });

    it("a message already shown keeps its mentions and its newer reactions when the new read lacks them",async()=>{
      const mention={start:0,length:6,kind:"member" as const,id:"mem_human",name:"Boss",state:"active",source:"@Boss"};
      const reactions={sequence:5,items:[{emoji:"👍",count:1,reacted_by_caller:false,member_ids:["mem_agent"],more_members:0}],more_emoji:0,next_cursor:null};
      const shown={...tracked("msg_kept",4,[["mem_agent","unseen"]]),mentions:[mention],reactions};
      const {transport,controller,source}=await started(shown);
      transport.messageReads.set("msg_kept",[{...tracked("msg_kept",4,[["mem_agent","unseen"]]),mentions:[],reactions:{sequence:3,items:[],more_emoji:0,next_cursor:null}}]);
      source.emit("durable.event",accepted(3,"msg_kept"));await fire(transport);
      const now=controller.current().messages.find((message)=>message.id==="msg_kept")!;
      expect(controller.current().messages).toHaveLength(1);
      expect(now.mentions).toEqual([mention]);
      expect(now.reactions).toEqual(reactions);
    });

    it("the feed head follows the newest message read, so a list that reads again reads up to it",async()=>{
      const {transport,controller,source}=await started();
      expect(readBound(snapshot(2),controller.current().messageFeedHead)).toBe(2);
      transport.messageReads.set("msg_a",[tracked("msg_a",6,[["mem_agent","unseen"]],"chn_build")]);
      source.emit("durable.event",accepted(3,"msg_a"));await fire(transport);
      expect(controller.current().messageFeedHead).toBe(6);
      expect(readBound(snapshot(2),controller.current().messageFeedHead)).toBe(6);
      // An older message never moves it back, and a later snapshot that is newer wins.
      transport.messageReads.set("msg_b",[tracked("msg_b",4,[["mem_agent","unseen"]],"chn_build")]);
      source.emit("durable.event",accepted(4,"msg_b"));await fire(transport);
      expect(controller.current().messageFeedHead).toBe(6);
      expect(readBound(snapshot(9),controller.current().messageFeedHead)).toBe(9);
    });

    it("the first page of search, For you and Mentions defaults to the feed head",async()=>{
      const {transport,controller,source}=await started();
      transport.messageReads.set("msg_a",[tracked("msg_a",12,[["mem_agent","unseen"]],"chn_build")]);
      source.emit("durable.event",accepted(3,"msg_a"));await fire(transport);
      expect(controller.current().messageFeedHead).toBe(12);
      const empty={messages:[],has_more:false,next_at_or_before_sequence:0};
      transport.responses=[empty,empty,empty,empty];
      await controller.searchMessages({q:"word"});
      await controller.involvingMessages("mem_human");
      await controller.mentionedMessages("mem_human");
      await controller.searchMessages({q:"word",before:7});
      expect(transport.requests).toContain("/api/v1/messages?q=word&at_or_before_sequence=12&limit=20");
      expect(transport.requests).toContain("/api/v1/messages?involving_member_id=mem_human&at_or_before_sequence=12&limit=20");
      expect(transport.requests).toContain("/api/v1/messages?mentions_member_id=mem_human&at_or_before_sequence=12&limit=20");
      expect(transport.requests).toContain("/api/v1/messages?q=word&at_or_before_sequence=7&limit=20");
    });

    it("a malformed announcement is not trusted: it takes the room-read path like any event the page cannot interpret",async()=>{
      const {transport,source}=await started();
      transport.responses=[snapshot(3),history()];
      source.emit("durable.event",{sequence:3,event_type:"message.accepted"});await fire(transport);
      expect(transport.requests.filter((path)=>path==="/api/v1/snapshot")).toHaveLength(2);
      expect(transport.requests.some((path)=>/^\/api\/v1\/messages\//.test(path))).toBe(false);
    });
  });

  describe("background failures are said, not swallowed",()=>{
    const reactionsUpdate=(sequence:number,id:string)=>({...readUpdate(sequence,id),event_type:"message.reactions.updated"});
    const questionPage=(total:number)=>({items:[],next_after_sequence:0,has_more:false,total});
    const started=async(...rest:unknown[])=>{
      const transport=new FakeTransport();
      transport.responses=[snapshot(2),history(tracked("msg_1",1,[["mem_human","unseen"]]),tracked("msg_2",2,[["mem_human","unseen"]])),...rest];
      const controller=new RoomController(transport);await controller.start();
      transport.sources[0].emit("live.snapshot",live());
      return {transport,controller,source:transport.sources[0]};
    };
    const warn=()=>vi.spyOn(console,"warn").mockImplementation(()=>undefined);

    it("#1 says the read marks did not save, and Try again sends the same ones until they do",async()=>{
      const spy=warn();
      const {transport,controller}=await started();
      transport.seenResponses=[new HTTPError(500),new HTTPError(500)];
      await controller.markPresentedSeen(["msg_1","msg_2"]);
      expect(controller.current().readMarks).toEqual({reason:words("failure.server"),retrying:false});
      await controller.retryReadMarks();
      expect(controller.current().readMarks).toEqual({reason:words("failure.server"),retrying:false});
      await controller.retryReadMarks();
      expect(posts(transport,"/inbox:seen").map(c=>(JSON.parse(String(c.init?.body)) as {ids:string[]}).ids)).toEqual([["msg_1","msg_2"],["msg_1","msg_2"],["msg_1","msg_2"]]);
      expect(controller.current().readMarks).toBeUndefined();
      spy.mockRestore();
    });

    it("#1 the retry runs once at a time and shows that it is running",async()=>{
      const spy=warn();
      const {transport,controller}=await started();
      transport.seenResponses=[new HTTPError(500)];
      await controller.markPresentedSeen(["msg_1"]);
      const held=deferred<SeenResponse>();
      transport.fetchJSON=(async(path:string,init?:RequestInit)=>path.endsWith("/inbox:seen")?held.promise:FakeTransport.prototype.fetchJSON.call(transport,path,init)) as typeof transport.fetchJSON;
      const first=controller.retryReadMarks();
      expect(controller.current().readMarks?.retrying).toBe(true);
      await controller.retryReadMarks();
      held.resolve({items:[{id:"msg_1",state:"seen",seen_at:at}]} as SeenResponse);await first;
      expect(controller.current().readMarks).toBeUndefined();
      spy.mockRestore();
    });

    describe("read marks after a lost connection",()=>{
      const unreachable=()=>new TypeError("fetch failed");
      const sent=(transport:FakeTransport)=>posts(transport,"/inbox:seen").map(c=>(JSON.parse(String(c.init?.body)) as {ids:string[]}).ids);
      it("keeps the IDs and says nothing when the room is unreachable, then sends them once it is connected again, never showing Trying again",async()=>{
        const spy=warn();
        const {transport,controller,source}=await started();
        const states:Array<ReturnType<RoomController["current"]>["readMarks"]>=[];controller.subscribe(view=>states.push(view.readMarks));
        transport.seenResponses=[unreachable()];
        await controller.markPresentedSeen(["msg_1","msg_2"]);
        expect(controller.current().readMarks).toBeUndefined();
        source.emit("live.snapshot",live());await settle();
        expect(sent(transport)).toEqual([["msg_1","msg_2"],["msg_1","msg_2"]]);
        expect(controller.current().readMarks).toBeUndefined();
        expect(states.some(mark=>mark?.retrying===true)).toBe(false);
        source.emit("live.snapshot",live());await settle();
        expect(sent(transport)).toHaveLength(2);
        spy.mockRestore();
      });
      it("counts a refusal wrapped in a lost-response error as refused, and the proxy's stopped-room answer as unreachable",async()=>{
        const spy=warn();
        const outage={error:{code:"upstream_unavailable",message:"The room is not running."}};
        const wrapped500=new TransportResponseLostError(new HTTPError(500,{error:{code:"internal",message:"x"}}));
        const refused=await started();
        refused.transport.seenResponses=[wrapped500];
        await refused.controller.markPresentedSeen(["msg_1"]);
        expect(refused.controller.current().readMarks).toEqual({reason:expect.anything(),retrying:false});
        for (const answer of [new HTTPError(502,outage),new TransportResponseLostError(new HTTPError(502,outage))]) {
          const down=await started();
          down.transport.seenResponses=[answer];
          await down.controller.markPresentedSeen(["msg_1"]);
          expect(down.controller.current().readMarks).toBeUndefined();
          down.source.emit("live.snapshot",live());await settle();
          expect(sent(down.transport)).toEqual([["msg_1"],["msg_1"]]);
          expect(down.controller.current().readMarks).toBeUndefined();
        }
        spy.mockRestore();
      });
      it("still says so at once when the room answers with a refusal",async()=>{
        const spy=warn();
        const {transport,controller}=await started();
        transport.seenResponses=[new HTTPError(500)];
        await controller.markPresentedSeen(["msg_1"]);
        expect(controller.current().readMarks).toEqual({reason:words("failure.server"),retrying:false});
        spy.mockRestore();
      });
      it("clears an earlier notice when the automatic resend saves everything",async()=>{
        const spy=warn();
        const {transport,controller,source}=await started();
        transport.seenResponses=[new HTTPError(500)];
        await controller.markPresentedSeen(["msg_1"]);
        expect(controller.current().readMarks?.retrying).toBe(false);
        source.emit("live.snapshot",live());await settle();
        expect(controller.current().readMarks).toBeUndefined();
        spy.mockRestore();
      });
      it("shows the notice when the resend is refused, and stays silent when the room is unreachable again",async()=>{
        const spy=warn();
        const {transport,controller,source}=await started();
        transport.seenResponses=[unreachable(),new HTTPError(500)];
        await controller.markPresentedSeen(["msg_1"]);
        source.emit("live.snapshot",live());await settle();
        expect(controller.current().readMarks).toEqual({reason:words("failure.server"),retrying:false});
        const quiet=await started();
        quiet.transport.seenResponses=[unreachable(),unreachable()];
        await quiet.controller.markPresentedSeen(["msg_1"]);
        quiet.source.emit("live.snapshot",live());await settle();
        expect(quiet.controller.current().readMarks).toBeUndefined();
        quiet.source.emit("live.snapshot",live());await settle();
        expect(sent(quiet.transport)).toEqual([["msg_1"],["msg_1"],["msg_1"]]);
        spy.mockRestore();
      });
    });

    it("#2 says the inbox and the question count may be old, each cleared only by its own later read",async()=>{
      const spy=warn();
      const {transport,controller}=await started();
      expect(controller.current().outOfDate).toBeFalsy();
      transport.inboxResponses=[new HTTPError(503)];
      await controller.refreshInbox();
      expect(controller.current().outOfDate).toBe(true);
      transport.responses=[new TypeError("Failed to fetch")];
      await controller.refreshQuestionCount();
      await controller.refreshInbox();
      expect(controller.current().outOfDate).toBe(true);
      transport.responses=[questionPage(0)];
      await controller.refreshQuestionCount();
      expect(controller.current().outOfDate).toBe(false);
      spy.mockRestore();
    });

    it("#3 says a message's ticks may be old when its read fails; a later read of it clears; a deleted message says nothing",async()=>{
      const spy=warn();
      const {transport,controller,source}=await started(tracked("msg_1",1,[["mem_agent","unseen"]]),tracked("msg_2",2,[["mem_agent","unseen"]]));
      transport.messageReads.set("msg_1",[new HTTPError(500),tracked("msg_1",1,[["mem_human","seen"]])]);
      source.emit("durable.event",readUpdate(3,"msg_1"));transport.runDelay(100);await settle();
      expect(controller.current().outOfDate).toBe(true);
      source.emit("durable.event",readUpdate(4,"msg_1"));transport.runDelay(100);await settle();
      expect(controller.current().outOfDate).toBe(false);
      transport.messageReads.set("msg_2",[new HTTPError(404)]);
      source.emit("durable.event",reactionsUpdate(5,"msg_2"));transport.runDelay(100);await settle();
      expect(controller.current().outOfDate).toBe(false);
      transport.messageReads.set("msg_1",[new HTTPError(500)]);
      source.emit("durable.event",reactionsUpdate(6,"msg_1"));transport.runDelay(100);await settle();
      expect(controller.current().outOfDate).toBe(true);
      spy.mockRestore();
    });

    it("#4 says the saved sidebar order may be old, until a later read of it succeeds",async()=>{
      const spy=warn();
      const {transport,controller}=await started();
      transport.responses=[new HTTPError(500)];
      await controller.sidebarOrder.load();
      expect(controller.current().outOfDate).toBe(true);
      transport.responses=[{revision:1,channels:[],members:[]}];
      await controller.sidebarOrder.load();
      expect(controller.current().outOfDate).toBe(false);
      spy.mockRestore();
    });

    it("#7 says a question card may be old when its re-read fails; a gone message says nothing",async()=>{
      const spy=warn();
      const {transport,controller}=await started();
      transport.messageReads.set("msg_q",[new HTTPError(500),new HTTPError(404)]);
      await expect(controller.refreshQuestionMessage("msg_q")).rejects.toBeInstanceOf(HTTPError);
      expect(controller.current().outOfDate).toBe(true);
      expect(await controller.refreshQuestionMessage("msg_q")).toBeUndefined();
      expect(controller.current().outOfDate).toBe(false);
      spy.mockRestore();
    });

    it("a full re-read clears the mark of a message it holds, and keeps the mark of one it does not",async()=>{
      const spy=warn();
      const {transport,controller,source}=await started();
      transport.messageReads.set("msg_1",[new HTTPError(500)]);
      transport.messageReads.set("msg_elsewhere",[new HTTPError(500)]);
      source.emit("durable.event",readUpdate(3,"msg_1"));transport.runDelay(100);await settle();
      await expect(controller.refreshQuestionMessage("msg_elsewhere")).rejects.toBeInstanceOf(HTTPError);
      expect(controller.current().outOfDate).toBe(true);
      transport.responses=[snapshot(4),history(tracked("msg_1",1,[["mem_human","unseen"]]))];
      source.emit("durable.event",{sequence:4,event_type:"message.accepted"});transport.runDelay(50);await settle();
      expect(transport.requests.filter(r=>r==="/api/v1/snapshot")).toHaveLength(2);
      expect(controller.current().outOfDate).toBe(true);
      transport.messageReads.set("msg_elsewhere",[new HTTPError(404)]);
      await controller.refreshQuestionMessage("msg_elsewhere");
      expect(controller.current().outOfDate).toBe(false);
      spy.mockRestore();
    });

    it("a successful Refresh clears every kind, including a message and a question card the re-read does not hold",async()=>{
      const spy=warn();
      const {transport,controller,source}=await started();
      transport.inboxResponses=[new HTTPError(503)];
      await controller.refreshInbox();
      transport.messageReads.set("msg_gone_from_view",[new HTTPError(500)]);
      await expect(controller.refreshQuestionMessage("msg_gone_from_view")).rejects.toBeInstanceOf(HTTPError);
      transport.messageReads.set("msg_other",[new HTTPError(500)]);
      source.emit("durable.event",reactionsUpdate(3,"msg_other"));await settle();
      expect(controller.current().outOfDate).toBe(true);
      transport.responses=[snapshot(2),questionPage(0),{revision:1,channels:[],members:[]},history(tracked("msg_1",1,[["mem_human","unseen"]]))];
      await controller.refreshOutOfDate();await settle();
      expect(controller.current().outOfDate).toBe(false);
      spy.mockRestore();
    });

    it("a re-read that answers with a different message marks the screen out of date and removes nothing",async()=>{
      const spy=warn();
      const {transport,controller,source}=await started();
      // The ticks of msg_1: the room answers with msg_2.
      transport.messageReads.set("msg_1",[tracked("msg_2",2,[["mem_human","seen"]])]);
      source.emit("durable.event",readUpdate(3,"msg_1"));transport.runDelay(100);await settle();
      expect(controller.current().outOfDate).toBe(true);
      expect(controller.current().messages.map((message)=>message.id)).toEqual(["msg_1","msg_2"]);
      await controller.refreshOutOfDate();await settle();
      // The reactions of msg_2: the room answers with msg_1.
      transport.messageReads.set("msg_2",[tracked("msg_1",1,[["mem_human","unseen"]])]);
      source.emit("durable.event",reactionsUpdate(4,"msg_2"));await settle();
      expect(controller.current().outOfDate).toBe(true);
      // A question card: the room answers with another message, which is not "gone".
      transport.responses=[snapshot(2),questionPage(0),{revision:1,channels:[],members:[]},history(tracked("msg_1",1,[["mem_human","unseen"]]))];
      await controller.refreshOutOfDate();await settle();
      transport.messageReads.set("msg_q",[tracked("msg_1",1,[["mem_human","unseen"]])]);
      await expect(controller.refreshQuestionMessage("msg_q")).rejects.toThrow();
      expect(controller.questionGone("msg_q")).toBe(false);
      expect(controller.current().outOfDate).toBe(true);
      spy.mockRestore();
    });

    it.each([false, true])("Refresh retries the failed host read once and preserves a repeated failure: %s",async(stillFails)=>{
      const spy=warn();
      const {transport,controller}=await started();
      const fetch=transport.fetchJSON.bind(transport);
      const hosts=vi.fn().mockRejectedValueOnce(new HTTPError(503));
      if(stillFails) hosts.mockRejectedValue(new HTTPError(503));
      else hosts.mockResolvedValue({hosts:[]});
      transport.fetchJSON=(async(path:string,init?:RequestInit)=>path==="/api/v1/hosts"?hosts():fetch(path,init)) as typeof transport.fetchJSON;
      await controller.workers.refreshHosts();
      expect(controller.current().outOfDate).toBe(true);
      transport.responses=[questionPage(0),{revision:1,channels:[],members:[]}]; // no refresh, so no snapshot or history read
      await controller.refreshOutOfDate();
      expect(hosts).toHaveBeenCalledTimes(2);
      expect(controller.current().outOfDate).toBe(stillFails);
      controller.stop();spy.mockRestore();
    });

    it("Refresh forgets what failed and reads again without a refresh; what fails again is reported again",async()=>{
      const spy=warn();
      const {transport,controller}=await started();
      transport.inboxResponses=[new HTTPError(503)];
      await controller.refreshInbox();
      expect(controller.current().outOfDate).toBe(true);
      transport.responses=[questionPage(0),{revision:1,channels:[],members:[]}]; // the two reads a Retry starts
      await controller.refreshOutOfDate();await settle();
      expect(transport.requests.filter(r=>r==="/api/v1/snapshot")).toHaveLength(1);
      expect(controller.current().outOfDate).toBe(false);
      transport.inboxResponses=[new HTTPError(503)];
      transport.responses=[questionPage(0),{revision:1,channels:[],members:[]}]; // the two reads a Retry starts
      await controller.refreshOutOfDate();await settle();
      expect(controller.current().outOfDate).toBe(true);
      spy.mockRestore();
    });

    it("first stream open does not retry an ordinary read without a prior loss",async()=>{
      const spy=warn();const transport=new FakeTransport();
      transport.responses=[snapshot(2),history(tracked("msg_1",1,[["mem_human","unseen"]]))];
      const controller=new RoomController(transport);await controller.start();await settle();const source=transport.sources[0];
      transport.inboxResponses=[new HTTPError(503)];await controller.refreshInbox();
      expect(controller.current().outOfDate).toBe(true);
      const before=transport.requests.length;source.onopen?.();await settle();
      expect(transport.requests.slice(before).filter(path=>path.endsWith("/unread"))).toHaveLength(0);
      expect(controller.current().outOfDate).toBe(true);
      controller.stop();spy.mockRestore();
    });

    it.each([false,true])("retries failed ordinary reads once on stream open, preserving a repeated failure: %s",async(stillFails)=>{
      const spy=warn();const {transport,controller,source}=await started();
      transport.inboxResponses=[new HTTPError(503)];await controller.refreshInbox();
      source.onerror?.();const before=transport.requests.length;
      transport.inboxResponses=stillFails?[new HTTPError(503)]:[];
      transport.runTimer(transport.timers.length-1);await settle();
      transport.responses=[snapshot(2),history(tracked("msg_1",1,[["mem_human","unseen"]]))]; // the reconnect's refresh
      const resumed=transport.sources.at(-1)!;resumed.onopen?.();await settle();
      expect(transport.requests.slice(before).filter(path=>path.endsWith("/unread"))).toHaveLength(1);
      // Every reconnect is one window refresh (snapshot, window, one unread read).
      expect(transport.requests.slice(before).filter(path=>path==="/api/v1/snapshot")).toHaveLength(1);
      expect(controller.current().outOfDate).toBe(stillFails);
      const calls=transport.requests.length;resumed.onopen?.();await settle();expect(transport.requests).toHaveLength(calls);
      controller.stop();spy.mockRestore();
    });

    it("a failure that happens while the connection is down is kept, not erased; the connection notice speaks alone until it reopens",async()=>{
      const spy=warn();
      const {transport,controller,source}=await started();
      transport.inboxResponses=[new HTTPError(503)];
      await controller.refreshInbox();
      expect(controller.current().outOfDate).toBe(true);
      source.onerror?.();
      expect(controller.current().connection).not.toBe("connected");
      expect(controller.current().outOfDate).toBe(false);
      transport.inboxResponses=[new HTTPError(503)];
      transport.runTimer(transport.timers.length-1);await settle();
      transport.responses=[snapshot(2),history(tracked("msg_1",1,[["mem_human","unseen"]]))];
      transport.sources.at(-1)!.onopen?.();await settle();
      expect(controller.current().outOfDate).toBe(true);
      spy.mockRestore();
    });
  });

  it("updates the displayed readers after re-fetching the message an Seen write event names, coalescing a burst",async()=>{
    const transport=new FakeTransport();
    transport.responses=[snapshot(2),history(tracked("msg_1",2,[["mem_agent","unseen"],["mem_peer","unseen"]]))];
    transport.messageReads.set("msg_1",[tracked("msg_1",2,[["mem_agent","seen"],["mem_peer","seen"]])]);
    const controller=new RoomController(transport);await controller.start();
    const source=transport.sources[0];source.emit("live.snapshot",live());
    expect(readers(controller,"msg_1")).toEqual([]);
    source.emit("durable.event",readUpdate(3,"msg_1"));
    source.emit("durable.event",readUpdate(4,"msg_1"));
    expect(transport.timers.filter(timer=>timer.delay===100)).toHaveLength(1);
    transport.runDelay(100);await settle();
    expect(transport.requests.filter(r=>r==="/api/v1/messages:batch-get?message_ids=msg_1")).toHaveLength(1);
    expect(transport.requests.filter(r=>r==="/api/v1/snapshot")).toHaveLength(1);
    expect(readers(controller,"msg_1")).toEqual(["mem_agent","mem_peer"]);
  });

  it("shows the current read state after an activation refresh",async()=>{
    const transport=new FakeTransport();
    transport.responses=[snapshot(2),history(tracked("msg_1",2,[["mem_agent","unseen"],["mem_peer","unseen"]])),
      snapshot(5),history(tracked("msg_1",2,[["mem_agent","seen"],["mem_peer","unseen"]]))];
    const controller=new RoomController(transport);await controller.start();
    transport.sources[0].emit("live.snapshot",live());
    void controller.refreshAfterActivation();await settle();
    expect(transport.sources).toHaveLength(1);
    expect(readers(controller,"msg_1")).toEqual(["mem_agent"]);
    expect(unreadFor(controller.current().messages[0], "mem_peer")).toBe(true);
  });

  it("treats a message purged before its re-fetch as gone and never retries it",async()=>{
    const transport=new FakeTransport();
    transport.responses=[snapshot(2),history(tracked("msg_gone",1,[["mem_agent","unseen"]]),tracked("msg_kept",2,[["mem_agent","unseen"]]))];
    transport.messageReads.set("msg_gone",[new HTTPError(404,{error:{code:"not_found",message:"resource was not found",details:{}}})]);
    const controller=new RoomController(transport);await controller.start();
    transport.sources[0].emit("live.snapshot",live());
    transport.sources[0].emit("durable.event",readUpdate(3,"msg_gone"));
    transport.runDelay(100);await settle();await settle();
    expect(controller.current().messages.map(m=>m.id)).toEqual(["msg_kept"]);
    expect(controller.current().connection).toBe("connected");
    expect(transport.requests.filter(r=>r==="/api/v1/messages:batch-get?message_ids=msg_gone")).toHaveLength(1);
    expect(transport.timers.filter(timer=>timer.delay===100)).toHaveLength(1);
    expect(transport.requests.filter(r=>r==="/api/v1/snapshot")).toHaveLength(1);
  });

  it("mark-as-read sends the summary's through_sequence with or without a channel", async () => {
    const transport=new FakeTransport();
    transport.responses=[snapshot(5),history()];
    transport.inboxResponses=[{through_sequence:7,total:1,urgent:0,channels:[{channel_id:"chn_global",unread:1,first_unread_message_id:"msg_2",first_unread_sequence:2}]}];
    const controller=new RoomController(transport);await controller.start();await settle();
    await controller.sendMarkRequest(controller.captureMarkRequest("chn_global"));
    await controller.sendMarkRequest(controller.captureMarkRequest());
    const sent=transport.calls.filter(c=>c.path.endsWith("/inbox:seen-through"));
    expect(sent.map(c=>[c.init?.method,JSON.parse(String(c.init?.body))])).toEqual([["POST",{through_sequence:7,channel_id:"chn_global"}],["POST",{through_sequence:7}]]);
  });

  it("a captured request keeps its cutoff for Try again; a new action captures the current summary", async () => {
    const transport=new FakeTransport();
    transport.responses=[snapshot(5),history()];
    const summary=(through:number)=>({through_sequence:through,total:1,urgent:0,channels:[{channel_id:"chn_global",unread:1,first_unread_message_id:"msg_2",first_unread_sequence:2}]});
    transport.inboxResponses=[summary(7)];
    transport.seenThroughResponses=[new Error("refused")];
    const controller=new RoomController(transport);await controller.start();await settle();
    const first=controller.captureMarkRequest("chn_global");
    await expect(controller.sendMarkRequest(first)).rejects.toThrow("refused");
    transport.inboxResponses=[summary(8)];
    await controller.refreshInbox();
    await controller.sendMarkRequest(first);
    await controller.sendMarkRequest(controller.captureMarkRequest("chn_global"));
    const through=transport.calls.filter(c=>c.path.endsWith("/inbox:seen-through")).map(c=>(JSON.parse(String(c.init?.body)) as {through_sequence:number}).through_sequence);
    expect(through).toEqual([7,7,8]);
  });

  it("shows the unread badges and first-unread targets from the unread summary, in one read", async () => {
    const transport=new FakeTransport();
    transport.responses=[snapshot(5),history()];
    transport.inboxResponses=[inbox({messages:[tracked("msg_2",2,[["mem_human","unseen"]]),tracked("msg_3",3,[["mem_human","unseen"]],"chn_build"),tracked("msg_5",5,[["mem_human","unseen"]],"chn_build")]})];
    const controller=new RoomController(transport);await controller.start();await settle();
    expect(transport.requests.filter(r=>r.includes("/unread")||r.includes("/inbox"))).toEqual(["/api/v1/members/mem_human/unread"]);
    expect(controller.current().inbox).toEqual({throughSequence:0,unreadTotal:3,unreadPriority:0,byChannel:{chn_global:1,chn_build:2},
      firstUnread:{chn_global:{id:"msg_2",sequence:2},chn_build:{id:"msg_3",sequence:3}}});
  });

  it("captures the unread entry when the inbox arrives after the channel was entered, with no Seen write", async () => {
    const transport = new FakeTransport(), pending = deferred<UnreadSummary>();
    const oldest = tracked("msg_2", 2, [["mem_human", "unseen"]]);
    const projection = inbox({messages: [oldest], unseen_total: 1});
    transport.responses = [snapshot(2), history(oldest)];
    transport.inboxResponses = [pending.promise];
    const controller = new RoomController(transport);
    await controller.start();
    await settle();
    expect(controller.current().unreadEntry).toBeUndefined();
    pending.resolve(projection);
    await settle();
    expect(controller.current().unreadEntry).toEqual({channelID: "chn_global", id: "msg_2", sequence: 2, count: 1, reached: false});
    expect(posts(transport, "/inbox:seen")).toHaveLength(0);
  });

  it("does not capture again after the person left the channel or the entry was cleared", async () => {
    const transport = new FakeTransport();
    const oldest = tracked("msg_2", 2, [["mem_human", "unseen"]]);
    transport.responses = [snapshot(2), history(oldest)];
    transport.inboxResponses = [inbox({messages: [oldest], unseen_total: 1})];
    const controller = new RoomController(transport);
    await controller.start();
    await settle();
    expect(controller.current().unreadEntry?.id).toBe("msg_2");
    controller.clearUnreadEntry();
    transport.inboxResponses = [inbox({messages: [oldest, tracked("msg_3", 3, [["mem_human", "unseen"]])], unseen_total: 2})];
    await controller.refreshInbox();
    expect(controller.current().unreadEntry).toBeUndefined();
  });

  it("captures an older exact unread boundary before asynchronous presentation ack and never retargets it", async () => {
    const transport = new FakeTransport(), pending = deferred<UnreadSummary>();
    const oldest = tracked("msg_2", 2, [["mem_human", "unseen"]]);
    const loaded = tracked("msg_20", 20, [["mem_human", "unseen"]]);
    const projection = inbox({messages: [loaded, oldest], unseen_total: 2});
    transport.responses = [snapshot(20), {...history(loaded), has_more: true, next_at_or_before_sequence: 10}];
    transport.inboxResponses = [pending.promise, projection];
    const controller = new RoomController(transport);
    await controller.start();
    const acknowledging = controller.markPresentedSeen(["msg_20"]);
    await settle();
    expect(posts(transport, "/inbox:seen")).toHaveLength(0);
    pending.resolve(projection);
    await acknowledging;
    expect(controller.current().unreadEntry).toEqual({channelID: "chn_global", id: "msg_2", sequence: 2, count: 2, reached: false});
    const post = posts(transport, "/inbox:seen")[0];
    expect(JSON.parse(String(post.init?.body)).ids).toEqual(["msg_20"]);
    expect(transport.requests.filter(path => path.includes("at_or_before_sequence=10"))).toHaveLength(0);
    transport.inboxResponses = [inbox({messages: [tracked("msg_21", 21, [["mem_human", "unseen"]])], unseen_total: 1})];
    await controller.refreshInbox();
    expect(controller.current().unreadEntry?.id).toBe("msg_2");
    expect(controller.current().unreadEntry?.count).toBe(2);
    controller.reachUnreadEntry("msg_2");
    expect(controller.current().unreadEntry?.reached).toBe(true);
    expect(controller.current().unreadEntry?.id).toBe("msg_2");
    controller.clearUnreadEntry();
    expect(controller.current().unreadEntry).toBeUndefined();
  });

  it("does not create an old-channel episode from a late inbox read after leaving", async () => {
    const transport = new FakeTransport(), pending = deferred<UnreadSummary>();
    transport.responses = [snapshot(20), history()];
    transport.inboxResponses = [pending.promise];
    const controller = new RoomController(transport);
    await controller.start();
    controller.clearUnreadEntry(true);
    pending.resolve(inbox({messages: [tracked("msg_old", 2, [["mem_human", "unseen"]])], unseen_total: 1}));
    await settle();
    expect(controller.current().unreadEntry).toBeUndefined();
  });

  it("fences retired paging and shares the current read after a successful refresh", async () => {
    const transport = new FakeTransport(), retired = deferred<MessagePage>(), current = deferred<MessagePage>();
    transport.responses = [snapshot(20), page(20, true, 10), retired.promise,
      snapshot(21), page(21, true, 20), current.promise];
    const controller = new RoomController(transport);
    await controller.start();
    const reveal = controller.loadThrough("msg_2", () => true);
    await settle();
    const source = transport.sources[0];
    source.emit("live.snapshot", live());
    source.emit("durable.event", {sequence: 21, event_type: "message.accepted"});
    transport.runTimer(0);
    await settle();
    const reads = () => transport.requests.filter(path => /at_or_before_sequence=10&/.test(path));
    expect(controller.current().messages.map(message => message.id)).toEqual(["msg_20", "msg_21"]);
    expect(controller.current().olderCursor).toBe(10);
    expect(reads()).toHaveLength(1);
    retired.resolve(page(2));
    await settle();
    expect(controller.current().messages.map(message => message.id)).toEqual(["msg_20", "msg_21"]);
    expect(controller.current().olderCursor).toBe(10);
    expect(controller.current().loadingOlder).toBe(true);
    expect(reads()).toHaveLength(2);
    const duplicate = controller.loadThrough("msg_2", () => true);
    await settle();
    expect(reads()).toHaveLength(2);
    current.resolve(page(2));
    expect(await reveal).toBe(true);
    expect(await duplicate).toBe(true);
    expect(controller.current().messages.map(message => message.id)).toEqual(["msg_2", "msg_20", "msg_21"]);
    expect(reads()).toHaveLength(2);
  });

  it("retires superseded bounded revelation without changing the cursor or applying its page", async () => {
    const transport = new FakeTransport(), pending = deferred<MessagePage>();
    transport.responses = [snapshot(20), {...history(tracked("msg_20", 20, [])), has_more: true, next_at_or_before_sequence: 10}, pending.promise];
    const controller = new RoomController(transport);
    await controller.start();
    let current = true;
    const reveal = controller.loadThrough("msg_2", () => current);
    await settle();
    current = false;
    pending.resolve(history(tracked("msg_2", 2, [])));
    expect(await reveal).toBe(false);
    expect(controller.current().messages.map(message => message.id)).toEqual(["msg_20"]);
    expect(controller.current().olderCursor).toBe(10);
    expect(controller.current().loadingOlder).toBe(false);
  });

  it("an Seen write keeps an earlier seen time and takes one the core reports",async()=>{
    const transport=new FakeTransport();
    const seenBefore={...tracked("msg_a",1,[["mem_human","unseen"]])};
    seenBefore.read_state=[{member_id:"mem_human", owes_reply: true, seen_at: "2026-01-01T00:00:01Z", reply_state: null, replied_at: null}];
    transport.responses=[snapshot(5),history(seenBefore,tracked("msg_b",2,[["mem_human","unseen"]]))];
    // The real core also returns msg_a's earlier seen time; leaving it out of
    // this answer checks the merge keeps the time the view already had. For
    // msg_b it returns the time it set with the Seen write.
    transport.seenResponses=[{items:[{id:"msg_a",state:"seen",seen_at:"2026-01-01T00:00:01Z"},{id:"msg_b",state:"seen",seen_at:"2026-01-01T00:00:09Z"}]}];
    const controller=new RoomController(transport);await controller.start();
    await controller.markPresentedSeen(["msg_a","msg_b"]);
    const entry=(id:string)=>controller.current().messages.find(m=>m.id===id)!.read_state![0];
    expect(entry("msg_a")).toEqual({member_id:"mem_human", owes_reply: true, seen_at: "2026-01-01T00:00:01Z", reply_state: null, replied_at: null});
    expect(entry("msg_b")).toEqual({member_id:"mem_human", owes_reply: false, seen_at: "2026-01-01T00:00:09Z", reply_state: null, replied_at: null});
  });

  it("marks Seen only for presented unread entries of the open channel, in batches of at most 100, without recording a use",async()=>{
    const transport=new FakeTransport();
    const loaded=Array.from({length:150},(_,index)=>tracked(`msg_${index+10}`,index+10,[["mem_human","unseen"],["mem_agent","unseen"]]));
    transport.responses=[snapshot(200),{messages:[tracked("msg_read",1,[["mem_human","seen"]]),tracked("msg_other",2,[["mem_agent","unseen"]]),{...tracked("msg_old",3,[["mem_human","unseen"]]),read_state:null},...loaded],has_more:true,next_at_or_before_sequence:0}];
    const controller=new RoomController(transport);await controller.start();
    await controller.markPresentedSeen(["msg_10","msg_paged_out","msg_read","msg_other","msg_old"]);
    expect(posts(transport,"/inbox:seen").map(c=>JSON.parse(String(c.init?.body)))).toEqual([{ids:["msg_10"]}]);
    expect(posts(transport,"/inbox:seen")[0].path).toBe("/api/v1/members/mem_human/inbox:seen");
    expect(readers(controller,"msg_10")).toEqual(["mem_human"]);
    await controller.markPresentedSeen(controller.current().messages.map(m=>m.id));
    const batches=posts(transport,"/inbox:seen").slice(1).map(c=>(JSON.parse(String(c.init?.body)) as {ids:string[]}).ids);
    expect(batches.map(ids=>ids.length)).toEqual([100,49]);
    expect(batches.flat()).toEqual(loaded.slice(1).map(m=>m.id));
    await controller.markPresentedSeen(controller.current().messages.map(m=>m.id));
    expect(posts(transport,"/inbox:seen")).toHaveLength(3);
    expect(posts(transport,"/activity")).toHaveLength(0);
  });

  it("never marks Seen for a message of another channel or one that was not loaded",async()=>{
    const transport=new FakeTransport();
    transport.responses=[snapshot(3),history(tracked("msg_1",1,[["mem_human","unseen"]]))];
    transport.inboxResponses=[inbox({messages:[tracked("msg_1",1,[["mem_human","unseen"]]),tracked("msg_2",2,[["mem_human","unseen"]],"chn_build")],unseen_total:2})];
    const controller=new RoomController(transport);await controller.start();await settle();
    await controller.markPresentedSeen(["msg_2"]);
    expect(posts(transport,"/inbox:seen")).toHaveLength(0);
  });


});

describe("room instruction snapshot and envelope synchronization", () => {
  it("keeps snapshot policy, passively refetches envelope-only updates and retains newer policy over stale reconnect snapshots", async () => {
    const transport = new FakeTransport();
    const initial = {...snapshot(1), room_instructions:{room_id:"room_test",text:"Initial",revision:1,author_role:"operator",author_member_id:null,updated_at:"2026-10-16T07:30:00Z"}};
    transport.responses.push(initial, page(1));
    const controller = new RoomController(transport);await controller.start();
    expect(controller.roomInstructions.current().value?.text).toBe("Initial");
    transport.sources[0].emit("live.snapshot",live());
    transport.responses.push({...initial.room_instructions,text:"Remote",revision:2});
    transport.sources[0].emit("durable.event",{sequence:2,event_type:"room.instructions.updated"});await settle();
    expect(transport.calls.at(-1)?.path).toBe("/api/v1/room/instructions");expect(transport.calls.at(-1)?.init).toBeUndefined();
    expect(controller.roomInstructions.current().value?.text).toBe("Remote");
    transport.responses.push(initial,page(1));await controller.refreshAfterActivation();
    expect(controller.roomInstructions.current().value?.text).toBe("Remote");expect(controller.current().snapshot?.room_instructions.text).toBe("Remote");controller.stop();
  });
});

// Q&A batches: every copy of a batch, from any source, moves forward
// only by its sequence, and the wire shapes are exact.
describe("RoomController question batches", () => {
  const question = (id: string, sequence: number, patch: Partial<QuestionBatch> = {}): Message => ({id, accepted_sequence: sequence, sender_member_id: "mem_codex", channel_id: "chn_global",
    recipient_member_ids: ["mem_human"], content: {format: "text/plain", text: "Please decide"}, priority: "normal", created_at: "2026-01-01T00:00:00Z", question_batch: batch(patch)});
  const queue = (items: Message[], total: number | null = items.length, hasMore = false): QuestionBatchPage => ({items, next_after_sequence: items.at(-1)?.accepted_sequence ?? 0, has_more: hasMore, total});
  const answered = {state: "answered" as const, sequence: 20, answers: [], closed_by_member_id: "mem_human", closed_at: "2026-01-01T00:01:00Z", reply_status: "sent" as const, reply_message_id: "msg_reply"};
  async function started(extra: unknown[] = []) {
    const transport = new FakeTransport();
    transport.responses = [snapshot(9), page(8), ...extra];
    const controller = new RoomController(transport);
    await controller.start();
    // Model the personal view retaining its visible question row.
    controller.retainMessageWindow(Symbol("questions"),[question("msg_q",5)]);
    transport.sources[0].emit("live.snapshot", live());
    return {transport, controller};
  }

  it("an older open copy from any read never replaces a newer answered one", async () => {
    const {controller} = await started([queue([question("msg_q", 5, answered)]), queue([question("msg_q", 5, {sequence: 10})])]);
    const first = await controller.questionBatches({state: "answered"});
    expect(first.items[0].question_batch?.state).toBe("answered");
    const second = await controller.questionBatches({state: "open"});
    expect(second.items[0].question_batch).toMatchObject({state: "answered", sequence: 20});
    expect(controller.currentQuestion(question("msg_q", 5, {sequence: 10})).question_batch?.state).toBe("answered");
  });

  it("explicit single-message reads and a late older refetch also move forward only", async () => {
    const {transport, controller} = await started([queue([question("msg_q", 5, answered)])]);
    await controller.questionBatches({state: "answered"});
    transport.messageReads.set("msg_q", [question("msg_q", 5, {sequence: 10})]);
    const read = await controller.message("msg_q");
    expect(read?.question_batch).toMatchObject({state: "answered", sequence: 20});
  });

  it("a mutation result takes the answers and terminal fields, and an older read cannot undo it", async () => {
    const {transport, controller} = await started([queue([question("msg_q", 5)])]);
    await controller.questionBatches({state: "open"});
    const result: QuestionBatchResult = {message_id: "msg_q", state: "answered", sequence: 30, reply_status: "sent", reply_message_id: "msg_reply"};
    transport.messageReads.set("msg_q", [question("msg_q", 5, {sequence: 10})]);
    controller.recordQuestionResult("msg_q", result, [{question_id: "q1", choice_ids: ["a"], text: ""}]);
    await settle();
    const current = controller.currentQuestion(question("msg_q", 5));
    expect(current.question_batch).toMatchObject({state: "answered", sequence: 30, reply_message_id: "msg_reply", answers: [{question_id: "q1", choice_ids: ["a"], text: ""}]});
  });

  it("a revision that changes a copy is announced to views, and a repeat of it is not", async () => {
    const {controller} = await started([queue([question("msg_q", 5)]), queue([question("msg_q", 5)]), queue([question("msg_q", 5, {sequence: 40, state: "withdrawn"})])]);
    const seen: Array<number | undefined> = [];
    controller.subscribe((state) => seen.push(state.questionRevision));
    await controller.questionBatches({state: "open"});
    const first = seen.at(-1);
    await controller.questionBatches({state: "open"});
    expect(seen.at(-1)).toBe(first);
    await controller.questionBatches({state: "open"});
    expect(seen.at(-1)).toBeGreaterThan(first ?? 0);
  });

  it("the queue is asked with its state, cursor and limit, and its shape is checked", async () => {
    const {transport, controller} = await started([queue([question("msg_q", 5)], 1), {items: "nope"}]);
    await controller.questionBatches({state: "open", after: 7, limit: 25});
    expect(transport.requests.at(-1)).toBe("/api/v1/members/mem_human/question-batches?state=open&after_sequence=7&limit=25");
    await expect(controller.questionBatches({state: "open"})).rejects.toThrow("invalid question list");
  });

  // Only the open set is counted; answered pages carry total null.
  it("an answered page with a null total is accepted, an open page without a count is not", async () => {
    const {controller} = await started([queue([question("msg_q", 5, answered)], null), queue([question("msg_q", 5)], null), queue([question("msg_q", 5)], 3)]);
    const answeredPage = await controller.questionBatches({state: "answered"});
    expect(answeredPage.total).toBeNull();
    await expect(controller.questionBatches({state: "open"})).rejects.toThrow("invalid question list");
    expect((await controller.questionBatches({state: "open"})).total).toBe(3);
  });

  it("the open count is the queue's total read with limit 1, coalescing overlapping reads", async () => {
    const {transport, controller} = await started([queue([question("msg_q", 5)], 7), queue([], 3)]);
    const first = controller.refreshQuestionCount();
    const second = controller.refreshQuestionCount();
    await Promise.all([first, second]);
    expect(controller.current().questionCount).toBe(3);
    expect(transport.requests.filter((path) => path.includes("question-batches?state=open&after_sequence=0&limit=1"))).toHaveLength(2);
  });

  it("submit and withdraw send the exact body and key, and an unreadable answer is uncertain", async () => {
    const {transport, controller} = await started([
      {message_id: "msg_q", state: "answered", sequence: 30, reply_status: "sent", reply_message_id: "msg_reply"},
      {message_id: "msg_q", state: "withdrawn", sequence: 31}, {nonsense: true}]);
    const payload = {answers: [{question_id: "q1", choice_ids: ["a"], text: "because"}]};
    await controller.submitQuestionBatch("msg_q", "key-1", payload);
    const submit = transport.calls.at(-1)!;
    expect(submit.path).toBe("/api/v1/messages/msg_q/question-batch:submit");
    expect(submit.init).toMatchObject({method: "POST", body: JSON.stringify(payload)});
    expect((submit.init?.headers as Record<string, string>)["Idempotency-Key"]).toBe("key-1");
    await controller.withdrawQuestionBatch("msg_q", "key-2");
    const withdraw = transport.calls.at(-1)!;
    expect(withdraw.path).toBe("/api/v1/messages/msg_q/question-batch:withdraw");
    expect(withdraw.init?.body).toBe("{}");
    await expect(controller.submitQuestionBatch("msg_q", "key-3", payload)).rejects.toBeInstanceOf(TransportResponseLostError);
  });

  it("dismiss sends an empty body with its exact key and accepts a result without reply fields", async () => {
    const result = {message_id: "msg_q", state: "dismissed", sequence: 32};
    const {transport, controller} = await started([result, {nonsense: true}]);
    await expect(controller.dismissQuestionBatch("msg_q", "dismiss-key")).resolves.toEqual(result);
    expect(transport.calls.at(-1)).toMatchObject({path: "/api/v1/messages/msg_q/question-batch:dismiss",
      init: {method: "POST", body: "{}", headers: {"Content-Type": "application/json", "Idempotency-Key": "dismiss-key"}}});
    await expect(controller.dismissQuestionBatch("msg_q", "dismiss-key")).rejects.toBeInstanceOf(TransportResponseLostError);
  });

  // negative fixture: this unsupported result used to be accepted.
  it.each([undefined, null, "unsupported", "asker_unavailable"])("an answered result with status %s is uncertain", async (replyStatus) => {
    const {controller} = await started([{message_id: "msg_q", state: "answered", sequence: 30, reply_status: replyStatus, reply_message_id: "msg_reply"}]);
    const result = controller.submitQuestionBatch("msg_q", "invalid-result", {answers: []});
    await expect(result).rejects.toBeInstanceOf(TransportResponseLostError);
    await expect(result).rejects.toMatchObject({cause: {message: "The room returned an invalid question result."}});
  });

  it("a source message found gone is dropped, remembered gone, and announced", async () => {
    const {transport, controller} = await started([queue([question("msg_q", 5)])]);
    await controller.questionBatches({state: "open"});
    transport.messageReads.set("msg_q", [new HTTPError(404, {error: {code: "not_found"}})]);
    expect(await controller.refreshQuestionMessage("msg_q")).toBeUndefined();
    expect(controller.questionGone("msg_q")).toBe(true);
    expect(controller.current().messages.some((message) => message.id === "msg_q")).toBe(false);
  });
});

// the connection states, loss, reset and terminal refusals.
// `blocked` is the RoomView field the page reads to show the Reload banner;
// the tests name it so the page and the controller agree on one signal.
describe("connection behavior", () => {
  const started = async (responses: unknown[]) => {
    const transport = new FakeTransport();
    transport.responses = responses;
    const controller = new RoomController(transport);
    await controller.start();
    return {transport, controller};
  };
  const blocked = (controller: RoomController) => (controller.current() as {blocked?: string}).blocked;

  it("is connected when the stream opens, before any frame (quiet room, valid cursor)", async () => {
    const {transport, controller} = await started([snapshot(4), page(3)]);
    expect(controller.current().connection).toBe("connecting");
    transport.sources[0].onopen?.();
    expect(controller.current().connection).toBe("connected");
    expect(controller.current().error).toBeUndefined();
  });

  it("keeps the view and cursor on loss, reconnects with the cursor without re-reading the room, and clears the loss on open", async () => {
    const {transport, controller} = await started([snapshot(4), page(3)]);
    const first = transport.sources[0];
    first.onopen?.();
    first.emit("live.snapshot", live("working"));
    first.emit("durable.cursor", {through_sequence: 6});
    first.onerror?.();
    expect(controller.current().live?.runtime.state).toBe("working");
    expect(controller.current().messages.length).toBeGreaterThan(0);
    transport.runTimer(0);
    await settle();
    expect(transport.requests).toContain("/api/v1/events?after_sequence=6");
    expect(transport.requests.filter((request) => request === "/api/v1/snapshot")).toHaveLength(1);
    expect(controller.current().live?.runtime.state).toBe("working");
    transport.sources[1].onopen?.();
    expect(controller.current().connection).toBe("connected");
    expect(controller.current().error).toBeUndefined();
  });

  it("replaces the view only on a cursor_reset snapshot, in one render with no empty state in between", async () => {
    const {transport, controller} = await started([snapshot(4), page(3), snapshot(12), page(11)]);
    const source = transport.sources[0];
    source.onopen?.();
    source.emit("live.snapshot", live("old"));
    const seen: Array<{messages: number; live?: string}> = [];
    controller.subscribe((view) => seen.push({messages: view.messages.length, live: view.live?.runtime.state}));
    source.emit("live.snapshot", {...live("fresh"), cursor_reset: true, cursor: 12});
    await settle();
    expect(controller.current().messages[0].id).toBe("msg_11");
    expect(controller.current().live?.runtime.state).toBe("fresh");
    expect(seen.length).toBeGreaterThan(0);
    for (const view of seen) {
      expect(view.messages).toBeGreaterThan(0);
      expect(view.live).toBeDefined();
    }
    expect(seen.filter((view) => view.messages > 0 && view.live === "fresh" && view.messages === controller.current().messages.length).length).toBeGreaterThan(0);
  });

  it("a cursor_reset keeps a message the tab holds above the snapshot's bound, in order, in one render", async () => {
    const {transport, controller} = await started([snapshot(4), page(20), snapshot(12), page(11)]);
    const source = transport.sources[0];
    source.onopen?.();
    source.emit("live.snapshot", live("old"));
    expect(controller.current().messages.map(m => m.id)).toEqual(["msg_20"]);
    const seen: string[][] = [];
    controller.subscribe((view) => seen.push(view.messages.map(m => m.id)));
    source.emit("live.snapshot", {...live("fresh"), cursor_reset: true, cursor: 12});
    await settle();
    expect(controller.current().messages.map(m => m.id)).toEqual(["msg_11", "msg_20"]);
    for (const frame of seen) expect(frame).toContain("msg_20");
  });

  it("a live.snapshot without cursor_reset does not replace the messages", async () => {
    const {transport, controller} = await started([snapshot(4), page(3)]);
    const source = transport.sources[0];
    source.emit("live.snapshot", live("a"));
    const before = controller.current().messages;
    source.emit("live.snapshot", live("b"));
    expect(controller.current().messages).toBe(before);
    expect(transport.requests.filter((request) => request === "/api/v1/snapshot")).toHaveLength(1);
  });

  it("the room's teamup_updated refusal stops the page at the Reload banner state with no retry", async () => {
    const transport = new FakeTransport();
    transport.responses = [new HTTPError(409, {error: {code: "teamup_updated", message: "Teamup was updated. Restart this app to reconnect."}})];
    const controller = new RoomController(transport);
    await controller.start();
    expect(blocked(controller)).toBe("teamup_updated");
    expect(transport.timers.filter((timer) => !timer.cancelled)).toHaveLength(0);
    expect(transport.sources).toHaveLength(0);
  });

  it("a stream's last connection.closed replaced event ends the tab: banner state, stream closed, no reconnect, no more requests", async () => {
    const {transport, controller} = await started([snapshot(4), page(3)]);
    const source = transport.sources[0];
    source.onopen?.();
    source.emit("live.snapshot", live());
    const requests = transport.requests.length;
    source.emit("connection.closed", {type: "connection.closed", reason: "replaced"});
    source.onerror?.();
    expect(blocked(controller)).toBe("replaced");
    expect(source.closed).toBe(true);
    expect(transport.timers.filter((timer) => !timer.cancelled)).toHaveLength(0);
    expect(transport.requests).toHaveLength(requests);
  });

  it("a 401 replaced answer to a room request ends the tab the same way", async () => {
    const {transport, controller} = await started([snapshot(4), page(3), new HTTPError(401, {error: {code: "replaced"}})]);
    const source = transport.sources[0];
    source.onopen?.();
    source.emit("live.snapshot", live());
    source.emit("durable.event", {sequence: 5, event_type: "channel.updated"});
    transport.runTimer(0);
    await settle();
    expect(blocked(controller)).toBe("replaced");
    const requests = transport.requests.length;
    expect(transport.timers.slice(1).filter((timer) => !timer.cancelled)).toHaveLength(0);
    expect(transport.requests).toHaveLength(requests);
    expect(source.closed).toBe(true);
  });

  // An open page meets a room that restarted as a build refusing this protocol. A refused
  // EventSource shows only an error before it opens, so the attempt after a resumed stream fails that way is one guarded
  // read, and its refusal reaches the page within 1 s of the first refused reopen.
  it("an open page whose room comes back refusing the protocol reaches the Reload banner within 1 s of the first refused reopen", async () => {
    const {transport, controller} = await started([snapshot(4), page(3)]);
    const first = transport.sources[0];
    first.onopen?.();
    first.emit("live.snapshot", live());
    first.emit("durable.cursor", {through_sequence: 6});
    transport.responses = Array.from({length: 20}, () => new HTTPError(409, {error: {code: "teamup_updated", message: "Teamup was updated. Restart this app to reconnect."}}));
    const before = transport.requests.length;
    first.onerror?.();
    const ran = new Set<number>();
    let sinceRefusedReopen: number | undefined;
    for (let cycle = 0; cycle < 8 && !blocked(controller); cycle++) {
      let index = transport.timers.length - 1;
      while (index >= 0 && (transport.timers[index].cancelled || ran.has(index))) index--;
      if (index < 0) break;
      ran.add(index);
      if (sinceRefusedReopen !== undefined) sinceRefusedReopen += transport.timers[index].delay;
      const streams = transport.sources.length;
      transport.runTimer(index);
      await settle();
      if (transport.sources.length > streams) {
        transport.sources[transport.sources.length - 1].onerror?.();
        sinceRefusedReopen ??= 0;
      }
    }
    expect(blocked(controller)).toBe("teamup_updated");
    expect(sinceRefusedReopen ?? 0).toBeLessThanOrEqual(1000);
    expect(transport.requests.slice(before)).toEqual(["/api/v1/events?after_sequence=6", "/api/v1/room/instructions"]);
    const streams = transport.sources.length;
    expect(transport.timers.filter((timer, at) => !timer.cancelled && !ran.has(at))).toHaveLength(0);
    expect(transport.sources).toHaveLength(streams);
  });

  it("a resumed stream failing before it opens makes exactly one guarded read, then reopens from the same cursor", async () => {
    const {transport, controller} = await started([snapshot(4), page(3), {}]);
    const first = transport.sources[0];
    first.onopen?.();
    first.emit("live.snapshot", live("working"));
    first.emit("durable.cursor", {through_sequence: 6});
    const before = transport.requests.length;
    first.onerror?.();
    transport.runTimer(transport.timers.length - 1);
    await settle();
    expect(transport.requests.slice(before)).toEqual(["/api/v1/events?after_sequence=6"]);
    transport.sources[1].onerror?.();
    transport.runTimer(transport.timers.length - 1);
    await settle();
    expect(transport.requests.slice(before)).toEqual(["/api/v1/events?after_sequence=6", "/api/v1/room/instructions", "/api/v1/events?after_sequence=6"]);
    expect(controller.current().live?.runtime.state).toBe("working");
    transport.sources[2].onopen?.();
    expect(controller.current().connection).toBe("connected");
    expect(blocked(controller)).toBeUndefined();
  });
  // only a refusal stops the tab. Any other probe result (another status, or no answer at all) still reopens from
  // the same cursor, so a route problem can never stall reconnection.
  it("a probe answered with anything but a refusal still reopens from the same cursor", async () => {
    for (const answer of [new HTTPError(404, {error: {code: "not_found"}}), new HTTPError(502, {error: {code: "upstream_unavailable"}}), new TypeError("Failed to fetch")]) {
      const {transport, controller} = await started([snapshot(4), page(3), answer]);
      const first = transport.sources[0];
      first.onopen?.();
      first.emit("live.snapshot", live("working"));
      first.emit("durable.cursor", {through_sequence: 6});
      const before = transport.requests.length;
      first.onerror?.();
      transport.runTimer(transport.timers.length - 1);
      await settle();
      transport.sources[1].onerror?.();
      transport.runTimer(transport.timers.length - 1);
      await settle();
      expect(transport.requests.slice(before)).toEqual(["/api/v1/events?after_sequence=6", "/api/v1/room/instructions", "/api/v1/events?after_sequence=6"]);
      transport.sources[2].onopen?.();
      expect(controller.current().connection).toBe("connected");
      expect(blocked(controller)).toBeUndefined();
    }
  });
  // the launcher's 409 room_too_old is a refusal too. Answered to the reconnect probe, it stops the tab: no reopen,
  // no timer and no further request.
  it("a probe answered 409 room_too_old stops the tab with no reopen and no further request", async () => {
    const tooOld = new HTTPError(409, {error: {code: "room_too_old", message: "This app needs a newer Teamup room. Update Teamup in this project to continue.", details: {room_protocol: 1, min_room_protocol: 2}}});
    const {transport, controller} = await started([snapshot(4), page(3), tooOld]);
    const first = transport.sources[0];
    first.onopen?.();
    first.emit("live.snapshot", live());
    first.emit("durable.cursor", {through_sequence: 6});
    const before = transport.requests.length;
    first.onerror?.();
    transport.runTimer(transport.timers.length - 1);
    await settle();
    transport.sources[1].onerror?.();
    transport.runTimer(transport.timers.length - 1);
    await settle();
    expect(blocked(controller)).toBe("room_too_old");
    expect(transport.requests.slice(before)).toEqual(["/api/v1/events?after_sequence=6", "/api/v1/room/instructions"]);
    expect(transport.sources).toHaveLength(2);
    // Every timer the page ever set, fired again, asks nothing more of the room.
    const requests = transport.requests.length;
    for (let index = 0; index < transport.timers.length; index++) transport.runTimer(index);
    await settle();
    expect(transport.requests).toHaveLength(requests);
    expect(transport.sources).toHaveLength(2);
  });
});


describe("UIFIX automatic loss recovery", () => {
  it.each([
    ["live.snapshot", {invalid: true}],
    ["durable.cursor", {through_sequence: "invalid"}],
    ["durable.event", {sequence: 7, event_type: "worker.state", resource_type: "host"}],
    ["connection.closed", null]
  ])("keeps the view and cursor after invalid %s and resumes without a snapshot reread", async (kind, frame) => {
    const transport = new FakeTransport(); transport.responses = [snapshot(4), page(3)];
    const controller = new RoomController(transport); await controller.start();
    const source = transport.sources[0]; source.onopen?.();
    source.emit("durable.cursor", {through_sequence: 6});
    const messages = controller.current().messages;
    source.emit(kind, frame);
    expect(controller.current().connection).toBe("lost");
    expect(controller.current().error).toBeUndefined();
    expect(controller.current().messages).toBe(messages);
    transport.runTimer(0); await settle();
    expect(transport.requests.at(-1)).toBe("/api/v1/events?after_sequence=6");
    expect(transport.requests.filter(path => path === "/api/v1/snapshot")).toHaveLength(1);
    transport.sources.at(-1)!.onopen?.();
    expect(controller.current().connection).toBe("connected");
    controller.stop();
  });
  it("keeps one loss state through failed synchronization reads, then opens automatically", async () => {
    const transport = new FakeTransport();
    transport.responses = [new HTTPError(500, {error:{code:"internal"}}), new HTTPError(500, {error:{code:"internal"}}), snapshot(4), page(3)];
    const controller = new RoomController(transport); await controller.start();
    expect(controller.current().connection).toBe("lost");
    expect(controller.current().error).toBeUndefined();
    expect(transport.timers[0].delay).toBe(250);
    transport.runTimer(0); await settle();
    expect(controller.current().connection).toBe("lost");
    expect(transport.timers[1].delay).toBe(500);
    transport.runTimer(1); await settle();
    expect(controller.current().connection).toBe("lost");
    expect(transport.sources).toHaveLength(1);
    transport.sources[0].onopen?.();
    expect(controller.current().connection).toBe("connected");
    controller.stop();
  });
});


it("distinguishes ordinary snapshots from stream reconnect and room resync",async()=>{
  const t=new FakeTransport();t.responses=[snapshot(1),page(1)];
  const c=new RoomController(t);await c.start();await settle();
  t.sources[0].onopen?.();
  const revision=()=>c.current().personalRefreshRevision;
  expect(revision()).toBe(1);
  t.responses=[snapshot(2),page(1)];await c.refreshAfterActivation();await settle();
  expect(revision()).toBe(1);
  const old=t.sources[0];old.onerror?.();
  const retry=t.timers.findIndex(timer=>!timer.cancelled&&timer.delay===250);expect(retry).toBeGreaterThanOrEqual(0);
  t.runTimer(retry);const resumed=t.sources.at(-1)!;t.responses=[snapshot(2),page(1)];resumed.onopen?.();await settle();expect(revision()).toBe(2);resumed.onopen?.();expect(revision()).toBe(2);
  t.responses=[snapshot(3),page(3)];resumed.emit("live.snapshot",{...live(),cursor_reset:true,cursor:3});await settle();
  expect(revision()).toBe(3);c.stop();
});

it("WORKERVIEW applies activity-only live.member updates without changing the worker report timestamp", async () => {
  const transport=new FakeTransport();transport.responses=[snapshot(2),page(1)];
  const controller=new RoomController(transport);await controller.start();const source=transport.sources[0];source.emit("live.snapshot",live());
  const worker={activity:null,adapter:"claude-stream-json" as const,state:"running" as const,sub_state:"busy" as const,reason:null,reason_detail:null,host_id:"svc_host",model:"m",effort:null,autocompact:null,context:null,resumes_at:null,limits:[],reported_at:"2026-11-18T00:00:00Z"};
  const member={...snapshot(2).members[0],id:"mem_worker",kind:"agent",mail_paused:false,control_mode:"managed",worker};
  source.emit("live.member",member);
  source.emit("live.member",{...member,worker:{...worker,activity:{text:"Running go test ./...",since:"2026-11-18T00:01:00Z"}}});
  expect(controller.current().live?.members.find(item=>item.id==="mem_worker")?.worker?.activity?.text).toBe("Running go test ./...");
  expect(controller.current().connection).toBe("connected");
  source.emit("live.member",member);expect(controller.current().live?.members.find(item=>item.id==="mem_worker")?.worker?.activity).toBeNull();controller.stop();
});

it("keeps a live member whose worker app is antigravity-acp", async () => {
  const transport=new FakeTransport();transport.responses=[snapshot(2),page(1)];
  const controller=new RoomController(transport);await controller.start();const source=transport.sources[0];source.emit("live.snapshot",live());
  const worker={activity:null,adapter:"antigravity-acp" as const,state:"running" as const,sub_state:"idle" as const,reason:null,reason_detail:null,host_id:"svc_host",model:"gemini-3.8-flash-low",effort:null,autocompact:null,context:null,resumes_at:null,limits:[],reported_at:"2026-11-29T00:00:00Z"};
  source.emit("live.member",{...snapshot(2).members[0],id:"mem_agy",kind:"agent",mail_paused:false,control_mode:"managed",worker});
  expect(controller.current().live?.members.find(item=>item.id==="mem_agy")?.worker?.adapter).toBe("antigravity-acp");
  expect(controller.current().connection).toBe("connected");controller.stop();
});
