import {it, expect} from "vitest";
import {answerBatch} from "./batch-fake";
import {RoomController} from "./state";

const tick = async () => {for (let i = 0; i < 30; i++) await Promise.resolve();};
const member = (id: string) => ({id, kind: "human", display_name: id, membership: "active", authority_epoch: 1, presence: "online", runtime: null, activity: null, worker: null, last_online_at: null, control_mode: null, revision: 1, created_at: "2026-01-01T00:00:00Z", updated_at: "2026-01-01T00:00:00Z"});
const ids = Array.from({length: 7}, (_, index) => `msg_${index + 1}`);
const msg = (id: string, seen = false) => ({id, accepted_sequence: Number(id.slice(4)), sender_member_id: "mem_peer", channel_id: "chn_global", recipient_member_ids: ["mem_human", "mem_peer"], content: {format: "text/plain", text: id}, priority: "normal", created_at: "2026-01-01T00:00:00Z",
  read_state: ["mem_human", "mem_peer"].map(member_id => ({member_id, seen_at: member_id === "mem_peer" || seen ? "2026-01-01T00:00:01Z" : null, reply_state: null, replied_at: null}))});

const questionBatch = (id: string, sequence: number) => ({id: `qb_${id}`, sequence, state: "open", answerer_member_id: "mem_human", questions: []});

function fixture() {
  const live = {members: [], runtime: {state: "ready"}};
  const snapshot = {project: {project_id: "prj_x"}, through_sequence: 7, members: [member("mem_human"), member("mem_peer")], channels: [{kind: "room", id: "chn_global", name: "global", global: true, status: "active", revision: 1}, {kind: "room", id: "chn_other", name: "other", global: false, status: "active", revision: 1}], cohorts: [], room_instructions: {room_id: "room_test", text: "", revision: 0, author_role: null, author_member_id: null, updated_at: null}, instructions: [], caller: {role: "operator", member_id: "mem_human"}, live};
  const listeners = new Map<string, Function>(); const timers: Function[] = [], delays: number[] = [], ran = new Set<number>();
  const flags = {failHistory: false, questions: false};
  const answers = new Map<string, (() => Promise<any>)[]>(); const requested: string[] = [];
  const source: any = {onopen: null, onerror: null, onmessage: null, close() {}, addEventListener(k: string, fn: Function) {listeners.set(k, fn);}};
  const transport: any = {fetchJSON: async (path: string) => {
    if (path === "/api/v1/snapshot") return snapshot;
    if (path.startsWith("/api/v1/messages?")) { if (flags.failHistory) throw new Error("history down"); return {messages: ids.map(id => flags.questions ? {...msg(id), question_batch: questionBatch(id, 1)} : msg(id)), has_more: false}; }
    const batch = await answerBatch(path, async (id) => {requested.push(id); const message = await answers.get(id)!.shift()!(); return flags.questions ? {...message, question_batch: questionBatch(id, 2)} : message;});
    if (batch) return batch;
    if (path.endsWith("/inbox:seen")) return {items: []};
    if (path.endsWith("/unread")) return {through_sequence: 0, total: 0, urgent: 0, channels: []};
    throw Error(path);
  }, events: () => source, later: (fn: Function, delay: number) => {timers.push(fn); delays.push(delay); return timers.length - 1;}, cancelLater: () => {}};
  const controller = new RoomController(transport);
  let sequence = 7;
  const event = (id: string) => listeners.get("durable.event")!({data: JSON.stringify({sequence: ++sequence, event_type: "message.read_state.updated", resource_type: "message", resource_id: id})});
  const start = async () => {await controller.start(); listeners.get("live.snapshot")!({data: JSON.stringify(live)});};
  const fireRead = () => {for (let index = timers.length - 1; index >= 0; index--) if (delays[index] === 100 && !ran.has(index)) {ran.add(index); timers[index](); return;}};
  const answer = (id: string, fn: () => Promise<any>) => answers.set(id, [...(answers.get(id) ?? []), fn]);
  const readUpdates = () => {let count = 0; controller.subscribe(state => {if (state.messageChange?.reason === "read-state") count++;}); return () => count;};
  return {controller, flags, event, start, fireRead, answer, requested, readUpdates, ran};
}

// O-1
it("seven read-state events in one window are applied in one update", async () => {
  const f = fixture(); await f.start();
  for (const id of ids) f.answer(id, async () => msg(id, true));
  const serials = new Set<number>(); f.controller.subscribe(state => {if (state.messageChange?.reason === "read-state") serials.add(state.messageChange.serial);});
  const updates = f.readUpdates();
  for (const id of ids) f.event(id);
  f.fireRead(); await tick();
  expect(f.requested.sort()).toEqual(ids);
  expect(updates()).toBe(1); expect(serials.size).toBe(1);
  expect(f.controller.current().messages.every(m => m.read_state?.find(r => r.member_id === "mem_human")?.seen_at)).toBe(true);
  f.controller.stop();
});

// O-2 (AT-469 BF-4): a failed request is a failed read of each of its messages, and they are retried together as one batch.
it("a failed batch request leaves every message of it owed, and they ride the next read as one batch", async () => {
  const f = fixture(); await f.start();
  const five = ids.slice(0, 5), later = ids[5];
  for (const id of five.slice(0, 4)) {f.answer(id, async () => msg(id, true)); f.answer(id, async () => msg(id, true));}
  f.answer(five[4], async () => {throw new Error("down");});
  f.answer(five[4], async () => msg(five[4], true));
  f.answer(later, async () => msg(later, true));
  const updates = f.readUpdates();
  for (const id of five) f.event(id);
  f.fireRead(); await tick();
  const seen = (id: string) => !!f.controller.current().messages.find(m => m.id === id)?.read_state?.find(r => r.member_id === "mem_human")?.seen_at;
  expect(updates()).toBe(0);
  expect(five.map(seen)).toEqual([false, false, false, false, false]);
  expect(f.controller.current().outOfDate).toBe(true);
  expect((f.controller as any).owed.entriesOf().filter((entry: any) => entry.state === "failed").map((entry: any) => entry.id).sort()).toEqual(five);
  const before = f.requested.length;
  f.event(later); f.fireRead(); await tick();
  expect(f.requested.slice(before).sort()).toEqual([...five, later]);
  expect(updates()).toBe(1);
  expect([...five, later].map(seen)).toEqual([true, true, true, true, true, true]);
  expect((f.controller as any).owed.hasFailed()).toBe(false);
  expect((f.controller as any).owed.size()).toBe(0);
  f.controller.stop();
});

// O-3
it("a batch answered after a channel change or a refresh applies nothing", async () => {
  for (const change of ["channel", "refresh"] as const) {
    const f = fixture(); await f.start();
    const gates: (() => void)[] = [];
    const three = ids.slice(0, 3);
    f.answer(three[0], () => new Promise(resolve => gates.push(() => resolve(msg(three[0], true)))));
    for (const id of three.slice(1)) f.answer(id, async () => msg(id, true));
    const updates = f.readUpdates();
    for (const id of three) f.event(id);
    f.fireRead(); await tick();
    expect(gates.length).toBe(1);
    if (change === "channel") await f.controller.selectChannel("chn_other"); else await f.controller.refreshAfterActivation(); // OL-5: the refresh that answered settled the entries; the older read applies nothing
    await tick();
    const before = updates();
    gates.forEach(open => open()); await tick();
    expect(updates()).toBe(before);
    f.controller.stop();
  }
});

// Review finding 1: only a refresh or a channel change makes a batch stale.
it("a failed jump to the latest messages does not drop a read batch in flight", async () => {
  const f = fixture(); await f.start();
  const gates: (() => void)[] = [];
  const three = ids.slice(0, 3);
  f.answer(three[0], () => new Promise(resolve => gates.push(() => resolve(msg(three[0], true)))));
  for (const id of three.slice(1)) f.answer(id, async () => msg(id, true));
  const updates = f.readUpdates();
  for (const id of three) f.event(id);
  f.fireRead(); await tick();
  f.flags.failHistory = true;
  await f.controller.jumpToLatest(); await tick();
  gates.forEach(open => open()); await tick();
  const seen = (id: string) => !!f.controller.current().messages.find(m => m.id === id)?.read_state?.find(r => r.member_id === "mem_human")?.seen_at;
  expect(updates()).toBe(1);
  expect(three.map(seen)).toEqual([true, true, true]);
  f.controller.stop();
});

// Review finding 2: a batch holding question messages notifies once for them.
it("a read batch of question messages notifies the question revision once", async () => {
  const f = fixture(); f.flags.questions = true; await f.start();
  for (const id of ids) f.answer(id, async () => msg(id, true));
  const revisions = new Set<number>(); f.controller.subscribe(state => {revisions.add(state.questionRevision ?? 0);});
  const before = revisions.size;
  for (const id of ids) f.event(id);
  f.fireRead(); await tick();
  expect(revisions.size - before).toBe(1);
  f.controller.stop();
});
