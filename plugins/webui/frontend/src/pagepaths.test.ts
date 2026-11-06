import {describe, expect, it} from "vitest";
import {RoomController} from "./state";
import {mergeFirstAttachmentPage} from "./attachments";
import type {AttachmentEntry, AttachmentPage, Message} from "./types";
import {channelA, channelB, me, message, PathsRoom, range, settle, type UnreadSummary} from "./paths-fixture";

// PAGEPATHS P-1 to P-6: every page action and live event costs a bounded handful of requests.
const reset = (cursor: number) => ({members: [], runtime: {state: "ready"}, cursor_reset: true, cursor});
async function started(channels: Parameters<typeof range>[0] extends never ? never : Record<string, ReturnType<typeof range>>, unread?: UnreadSummary) {
  const room = new PathsRoom(channels);
  if (unread) room.unread = unread;
  const controller = new RoomController(room);
  await controller.start();
  room.emit("live.snapshot", {members: [], runtime: {state: "ready"}});
  await settle();
  return {room, controller};
}
const history = (room: PathsRoom, mark: number) => room.since(mark).filter(path => path.startsWith("/api/v1/messages?") || /^\/api\/v1\/messages\/msg_/.test(path));
const ids = (controller: RoomController) => controller.current().messages.map(m => m.accepted_sequence);

describe("P-1 a refresh keeps the window, not the history", () => {
  it("A-1 after a deep jump, a cursor_reset reads the snapshot and three history requests and keeps the reader's message", async () => {
    const {room, controller} = await started({[channelA]: range(1, 6500)});
    await controller.openAround("msg_chn_a_3000");
    controller.setViewAnchor(() => "msg_chn_a_3010");
    const mark = room.requests.length;
    room.emit("live.snapshot", reset(room.through()));
    await settle(60);
    expect(room.since(mark).filter(path => path === "/api/v1/snapshot")).toHaveLength(1);
    expect(history(room, mark)).toHaveLength(3);
    expect(ids(controller)).toContain(3010);
    expect(ids(controller).length).toBeLessThanOrEqual(300);
    expect(ids(controller)).toEqual(ids(controller).slice().sort((a, b) => a - b));
    controller.stop();
  });
  it("A-2 a window that follows the latest reads one latest page after a gap, plus the unread summary", async () => {
    const {room, controller} = await started({[channelA]: range(1, 400)});
    room.channels.set(channelA, range(1, 1000));
    const mark = room.requests.length;
    await controller.refreshAfterActivation();
    await settle();
    room.runTimers();
    await settle();
    expect(room.since(mark).filter(path => path === "/api/v1/snapshot")).toHaveLength(1);
    expect(history(room, mark)).toHaveLength(1);
    expect(room.since(mark).filter(path => path.endsWith("/unread"))).toHaveLength(1);
    expect(ids(controller).at(-1)).toBe(1000);
    expect(controller.current().hasNewer).toBe(false);
    controller.stop();
  });
});

describe("P-2 unread counts come from the summary", () => {
  const summary: UnreadSummary = {through_sequence: 9, total: 3, urgent: 1, channels: [
    {channel_id: channelA, unread: 1, first_unread_message_id: "msg_chn_a_2", first_unread_sequence: 2},
    {channel_id: channelB, unread: 2, first_unread_message_id: "msg_chn_b_5", first_unread_sequence: 5}]};
  it("A-3 starting reads the summary once, never the inbox pages", async () => {
    const {room, controller} = await started({[channelA]: range(1, 10), [channelB]: range(1, 10, channelB)}, summary);
    expect(room.count(/\/unread$/)).toBe(1);
    expect(room.count(/\/inbox\?/)).toBe(0);
    expect(controller.current().inbox).toEqual({throughSequence: 9, unreadTotal: 3, unreadPriority: 1, byChannel: {[channelA]: 1, [channelB]: 2},
      firstUnread: {[channelA]: {id: "msg_chn_a_2", sequence: 2}, [channelB]: {id: "msg_chn_b_5", sequence: 5}}});
    controller.stop();
  });
  it("a burst of read-state events reads the summary at most once a second", async () => {
    const {room, controller} = await started({[channelA]: range(1, 10), [channelB]: range(1, 3000, channelB)}, summary);
    const mark = room.requests.length;
    const base = room.through() + 100;
    for (let index = 0; index < 500; index++) room.durable(base + index, "message.read_state.updated", "message", `msg_chn_b_${index + 1}`);
    room.runTimers();
    await settle();
    expect(room.since(mark).filter(path => path.endsWith("/unread")).length).toBeLessThanOrEqual(1);
    controller.stop();
  });
});

describe("P-3 per-message events touch only what is shown", () => {
  it("A-4 Seen marks of messages that are not shown cost no message read; shown ones are read once each", async () => {
    const {room, controller} = await started({[channelA]: range(1, 40), [channelB]: range(1, 3000, channelB)});
    const mark = room.requests.length;
    const base = room.through() + 100;
    for (let index = 0; index < 3000; index++) room.durable(base + index, "message.read_state.updated", "message", `msg_chn_b_${index + 1}`);
    for (let index = 1; index <= 40; index++) room.durable(base + 5000 + index, "message.read_state.updated", "message", `msg_chn_a_${index}`);
    room.runTimers();
    await settle(60);
    const reads = room.since(mark).filter(path => /^\/api\/v1\/messages\/msg_/.test(path));
    expect(reads.length).toBeGreaterThan(0);
    expect(reads.length).toBeLessThanOrEqual(40);
    expect(reads.some(path => path.includes("msg_chn_b_"))).toBe(false);
    controller.stop();
  });
  it("A-5 more than 40 shown messages changing at once reads the window again, not each message", async () => {
    const {room, controller} = await started({[channelA]: range(1, 300)});
    while (controller.current().hasMore) await controller.loadOlder();
    expect(ids(controller)).toHaveLength(300);
    const mark = room.requests.length;
    for (let index = 1; index <= 200; index++) room.durable(1000 + index, "message.reactions.updated", "message", `msg_chn_a_${index}`);
    room.runTimers();
    await settle(60);
    expect(room.since(mark).filter(path => path === "/api/v1/snapshot")).toHaveLength(1);
    expect(room.since(mark).filter(path => /^\/api\/v1\/messages\/msg_/.test(path)).length).toBeLessThanOrEqual(1);
    controller.stop();
  });
});

describe("P-4 member, channel and question events do not refresh the page", () => {
  it("A-6 member events read only that member", async () => {
    const {room, controller} = await started({[channelA]: range(1, 60)});
    const mark = room.requests.length;
    for (let index = 0; index < 30; index++) {
      const member = `mem_agent${String(index).padStart(2, "0")}`;
      room.durable(100 + index * 3, "member.session.detached", "member", member);
      room.durable(101 + index * 3, "member.updated", "member", member);
      room.durable(102 + index * 3, "member.updated", "member", member);
    }
    room.runTimers();
    await settle(60);
    const made = room.since(mark);
    expect(made.every(path => /^\/api\/v1\/members\/mem_agent\d+$/.test(path))).toBe(true);
    expect(made.length).toBeGreaterThan(0);
    controller.stop();
  });
  it("a channel event re-reads the snapshot and nothing else", async () => {
    const {room, controller} = await started({[channelA]: range(1, 60), [channelB]: range(1, 5, channelB)});
    const mark = room.requests.length;
    room.durable(500, "channel.updated", "channel", channelB);
    expect(room.timers.length).toBeGreaterThan(0);
    room.runTimers();
    await settle(60);
    expect(room.since(mark).filter(path => path !== `/api/v1/members/${me}/unread`)).toEqual(["/api/v1/snapshot"]);
    controller.stop();
  });
  it("an event the page does not know changes nothing and reads nothing", async () => {
    const {room, controller} = await started({[channelA]: range(1, 60)});
    const mark = room.requests.length;
    room.durable(500, "room.something.updated", "room", "room_x");
    room.runTimers();
    await settle(60);
    expect(room.since(mark)).toEqual([]);
    controller.stop();
  });
  it("a question event for the person reads the Questions badge and moves the lists' revision", async () => {
    const {room, controller} = await started({[channelA]: range(1, 60)});
    const mark = room.requests.length, revision = controller.current().questionListRevision ?? 0;
    room.durable(500, "message.question_batch.updated", "message", "msg_chn_b_1");
    room.runTimers();
    await settle(60);
    expect(room.since(mark).filter(path => path.includes("/question-batches?"))).toHaveLength(1);
    expect(controller.current().questionListRevision).toBe(revision + 1);
    controller.stop();
  });
});

describe("P-5 the attachment list", () => {
  const entry = (index: number): AttachmentEntry => ({id: `att_${index}`, file_name: `f${index}`, media_type: "text/plain", size_bytes: index, sha256: "x", removed: false, message_id: `msg_${index}`, channel_id: channelA, sender_member_id: "mem_other", created_at: "2026-01-01T00:00:00Z"} as unknown as AttachmentEntry);
  const listing = (from: number, to: number, cursor: string | null): AttachmentPage => ({attachments: Array.from({length: to - from + 1}, (_, index) => entry(from + index)), next_cursor: cursor, total_count: 9000, total_bytes: 9} as unknown as AttachmentPage);
  it("a list scrolled past its start keeps its rows when the first page shares none", () => {
    const old = listing(1000, 1299, "deep");
    const merged = mergeFirstAttachmentPage(old, {...listing(1, 50, "p1"), total_count: 2001}, new Map(), true);
    expect(merged.attachments).toEqual(old.attachments);
    expect(merged.next_cursor).toBe("deep");
    expect(merged.total_count).toBe(2001);
  });
  it("rows that moved past the page boundary stay, nothing is listed twice, and the loaded tail keeps its cursor", () => {
    const merged = mergeFirstAttachmentPage(listing(1, 100, "deep"), {...listing(1, 49, "49"), attachments: [entry(101), ...listing(1, 49, null).attachments]} as AttachmentPage);
    const idsOf = merged.attachments.map(item => item.id);
    expect(idsOf).toContain("att_50");
    expect(new Set(idsOf).size).toBe(idsOf.length);
    expect(idsOf.slice(0, 3)).toEqual(["att_101", "att_1", "att_2"]);
    expect(idsOf.at(-1)).toBe("att_100");
    expect(merged.next_cursor).toBe("deep");
  });
  it("a row deleted inside the fresh page's range disappears", () => {
    const fresh = {...listing(1, 50, "x"), attachments: listing(1, 50, null).attachments.filter(item => item.id !== "att_7")};
    const merged = mergeFirstAttachmentPage(listing(1, 100, "deep"), fresh as AttachmentPage);
    expect(merged.attachments.map(item => item.id)).not.toContain("att_7");
    expect(merged.attachments).toHaveLength(99);
  });
  it("past 300 rows the far end drops back to a row the list can continue after, and the deeper rows stay", () => {
    const resume = new Map<string, string>();
    for (let n = 50; n <= 300; n += 50) resume.set(`att_${n}`, `c${n}`);
    const merged = mergeFirstAttachmentPage(listing(1, 300, "c300"), {...listing(1, 49, "c49"), attachments: [entry(301), ...listing(1, 49, null).attachments]} as AttachmentPage, resume);
    const idsOf = merged.attachments.map(item => item.id);
    expect(idsOf).toContain("att_50");
    expect(idsOf).toContain("att_200");
    expect(new Set(idsOf).size).toBe(idsOf.length);
    expect(idsOf.length).toBeLessThanOrEqual(300);
    expect(idsOf.length).toBeGreaterThanOrEqual(250);
    expect(idsOf.at(-1)).toBe("att_250");
    expect(merged.next_cursor).toBe("c250");
  });
  it("a list that never went deeper takes the fresh page whole, with its totals", () => {
    const merged = mergeFirstAttachmentPage(listing(1, 50, "a"), {...listing(2, 51, "b"), total_count: 9001});
    expect(merged.attachments[0].id).toBe("att_2");
    expect(merged).toMatchObject({next_cursor: "b", total_count: 9001});
  });
});

describe("P-6 questions", () => {
  it("answered is read newest first with before_sequence and continues with next_before_sequence", async () => {
    const {room, controller} = await started({[channelA]: range(1, 5)});
    const page = await controller.questionBatches({state: "answered", before: Number.MAX_SAFE_INTEGER, limit: 50});
    const path = room.requests.filter(item => item.includes("question-batches")).at(-1)!;
    expect(path).toContain(`before_sequence=${Number.MAX_SAFE_INTEGER}`);
    expect(path).not.toContain("after_sequence");
    expect(page.next_before_sequence).toBe(0);
    controller.stop();
  });
  it("an answered page needs no next_after_sequence", async () => {
    const {room, controller} = await started({[channelA]: range(1, 5)});
    room.extra.set("/api/v1/members/mem_me/question-batches", () => ({items: [], next_before_sequence: 7, has_more: false, total: null}));
    expect((await controller.questionBatches({state: "answered", before: 99})).next_before_sequence).toBe(7);
    controller.stop();
  });
  it("an answered page without next_before_sequence is refused", async () => {
    const {room, controller} = await started({[channelA]: range(1, 5)});
    room.extra.set("/api/v1/members/mem_me/question-batches", () => ({items: [], next_after_sequence: 0, has_more: false, total: null}));
    await expect(controller.questionBatches({state: "answered", before: 99})).rejects.toThrow("invalid question list");
    controller.stop();
  });
});

describe("review findings: the real paths", () => {
  const questionFor = (answerer: string, state = "open", sequence = 1) => ({id: "qb_test", state, sequence, asker_member_id: "mem_other", answerer_member_id: answerer, questions: [], answers: null}) as never;
  it("an ordinary stream reconnect after 600 arrivals reads the window once, not each replayed message", async () => {
    const {room, controller} = await started({[channelA]: range(1, 400)});
    const mark = room.requests.length;
    room.sources.at(-1)!.onerror?.();
    room.channels.set(channelA, range(1, 1000));
    room.runTimers();
    await settle();
    room.sources.at(-1)!.onopen?.();
    room.emit("live.snapshot", {members: [], runtime: {state: "ready"}});
    const base = room.through() + 10;
    for (let n = 401; n <= 1000; n++) room.durable(base + n, "message.accepted", "message", `msg_chn_a_${n}`);
    room.runTimers();
    await settle(100);
    const made = room.since(mark);
    expect(made.filter(path => /^\/api\/v1\/messages\/msg_/.test(path))).toHaveLength(0);
    expect(made.filter(path => path === "/api/v1/snapshot")).toHaveLength(1);
    expect(history(room, mark).length).toBeLessThanOrEqual(2);
    expect(ids(controller).at(-1)).toBe(1000);
    controller.stop();
  });
  it("a reconnect with nothing replayed is still one snapshot, one window read, one unread read, and moves both open lists once", async () => {
    const {room, controller} = await started({[channelA]: range(1, 400)});
    const files = controller.current().attachmentRevision ?? 0, lists = controller.current().questionListRevision ?? 0;
    const mark = room.requests.length;
    room.sources.at(-1)!.onerror?.();
    room.channels.set(channelA, range(1, 600));
    room.runTimers();
    await settle();
    room.sources.at(-1)!.onopen?.();
    room.emit("live.snapshot", {members: [], runtime: {state: "ready"}});
    room.runTimers();
    await settle(); room.runTimers();
    await settle(100);
    const made = room.since(mark);
    expect(made.filter(path => path === "/api/v1/snapshot")).toHaveLength(1);
    expect(history(room, mark).length).toBeLessThanOrEqual(2);
    expect(made.filter(path => path.includes("/unread"))).toHaveLength(1);
    expect(ids(controller).at(-1)).toBe(600);
    expect((controller.current().attachmentRevision ?? 0) - files).toBe(1);
    expect((controller.current().questionListRevision ?? 0) - lists).toBe(1);
    controller.stop();
  });
  it("a shown question update moves the Questions lists once", async () => {
    const {room, controller} = await started({[channelA]: [range(1, 1)[0]].map(m => ({...m, question_batch: questionFor(me)}))});
    const before = controller.current().questionListRevision ?? 0;
    room.channels.set(channelA, [{...room.channels.get(channelA)![0], question_batch: questionFor(me, "answered", 2)}]);
    room.durable(room.through() + 5, "message.question_batch.updated", "message", "msg_chn_a_1");
    room.runTimers();
    await settle(80);
    expect((controller.current().questionListRevision ?? 0) - before).toBe(1);
    controller.stop();
  });
  it("a question put to someone else, and ordinary arrivals, leave the Questions lists alone", async () => {
    const {room, controller} = await started({[channelA]: range(1, 5)});
    const before = controller.current().questionListRevision ?? 0;
    room.channels.get(channelA)!.push({...range(6, 6)[0], recipient_member_ids: ["mem_someoneelse"], question_batch: questionFor("mem_someoneelse", "open", 6)});
    room.durable(room.through() + 5, "message.accepted", "message", "msg_chn_a_6");
    for (let n = 7; n <= 30; n++) { room.channels.get(channelA)!.push(range(n, n)[0]); room.durable(room.through() + 10 + n, "message.accepted", "message", `msg_chn_a_${n}`); }
    room.runTimers();
    await settle(80);
    expect(controller.current().questionListRevision ?? 0).toBe(before);
    controller.stop();
  });
  it("a question put to the person arriving as a message moves the badge, not the lists (P-6)", async () => {
    const {room, controller} = await started({[channelA]: range(1, 5)});
    const before = controller.current().questionListRevision ?? 0;
    room.channels.get(channelA)!.push({...range(6, 6)[0], question_batch: questionFor(me, "open", 6)});
    room.durable(room.through() + 5, "message.accepted", "message", "msg_chn_a_6");
    room.runTimers();
    await settle(80);
    expect((controller.current().questionListRevision ?? 0) - before).toBe(0);
    controller.stop();
  });
  it("a successful own channel edit applies the response and reads nothing else", async () => {
    const {room, controller} = await started({[channelA]: range(1, 10)});
    room.extra.set("/api/v1/channels/chn_a", () => ({...room.snapshot().channels[0], name: "Edited", revision: 2}));
    const mark = room.requests.length;
    await controller.updateChannel(channelA, {expected_revision: 1, name: "Edited", description: ""});
    expect(room.since(mark)).toEqual(["/api/v1/channels/chn_a"]);
    expect(controller.current().snapshot?.channels.find(channel => channel.id === channelA)?.name).toBe("Edited");
    controller.stop();
  });
  it("a refused own write reads the snapshot once so the winning revision shows", async () => {
    const {room, controller} = await started({[channelA]: range(1, 10)});
    room.failing.set("/api/v1/channels/chn_a", 409);
    const mark = room.requests.length;
    await expect(controller.updateChannel(channelA, {expected_revision: 1, name: "X", description: ""})).rejects.toBeTruthy();
    expect(room.since(mark)).toEqual(["/api/v1/channels/chn_a", "/api/v1/snapshot"]);
    controller.stop();
  });
});

describe("review delta findings", () => {
  it("a reconnect replay split into small groups still reads the window once, whatever the chunking", async () => {
    const {room, controller} = await started({[channelA]: range(1, 400)});
    const mark = room.requests.length;
    room.sources.at(-1)!.onerror?.();
    room.channels.set(channelA, range(1, 1000));
    room.runTimers();
    await settle();
    room.sources.at(-1)!.onopen?.();
    room.emit("live.snapshot", {members: [], runtime: {state: "ready"}});
    const base = room.through() + 10;
    for (let group = 0; group < 15; group++) {
      for (let n = 401 + group * 40; n < 441 + group * 40; n++) room.durable(base + n, "message.accepted", "message", `msg_chn_a_${n}`);
      await settle(30);
    }
    await settle(100);
    const made = room.since(mark);
    expect(made.filter(path => /^\/api\/v1\/messages\/msg_/.test(path))).toHaveLength(0);
    expect(made.filter(path => path === "/api/v1/snapshot")).toHaveLength(1);
    expect(ids(controller).at(-1)).toBe(1000);
    controller.stop();
  });
  it("events newer than the recovery read are still applied after it", async () => {
    const {room, controller} = await started({[channelA]: range(1, 50)});
    room.sources.at(-1)!.onerror?.();
    room.runTimers();
    await settle();
    room.sources.at(-1)!.onopen?.();
    room.emit("live.snapshot", {members: [], runtime: {state: "ready"}});
    room.channels.get(channelA)!.push(...range(51, 51));
    room.durable(room.through() + 100, "message.accepted", "message", "msg_chn_a_51");
    room.runTimers();
    await settle(100);
    room.runTimers();
    await settle(100);
    expect(ids(controller)).toContain(51);
    controller.stop();
  });
  const burst = async (arrivals: Message[]) => {
    const {room, controller} = await started({[channelA]: range(1, 100)});
    const files = controller.current().attachmentRevision ?? 0, lists = controller.current().questionListRevision ?? 0;
    room.channels.set(channelA, [...range(1, 100), ...arrivals]);
    const base = room.through() + 10;
    for (let n = 101; n <= 160; n++) room.durable(base + n, "message.accepted", "message", `msg_chn_a_${n}`);
    room.runTimers();
    await settle(100);
    const moved = {files: (controller.current().attachmentRevision ?? 0) - files, lists: (controller.current().questionListRevision ?? 0) - lists};
    controller.stop();
    return moved;
  };
  it("a burst of more than 40 live arrivals moves the Attachments list once, whatever the page shows, and never the Questions lists (P-5, P-6)", async () => {
    const arrivals = range(101, 200);
    arrivals[0] = message(101, channelA, {attachments: [{id: "att_old", file_name: "f", media_type: "text/plain", size_bytes: 1, sha256: "x", removed: false}] as Message["attachments"]});
    expect(await burst(arrivals)).toEqual({files: 1, lists: 0});
    expect(await burst(range(101, 200))).toEqual({files: 1, lists: 0});
  });
  it("a question put to the person inside a burst moves the badge, not the Questions lists", async () => {
    const arrivals = range(101, 200);
    arrivals[95] = message(196, channelA, {question_batch: {answerer_member_id: me, state: "open", questions: []} as unknown as Message["question_batch"]});
    const {room, controller} = await started({[channelA]: range(1, 100)});
    const lists = controller.current().questionListRevision ?? 0, mark = room.requests.length;
    room.channels.set(channelA, [...range(1, 100), ...arrivals]);
    const base = room.through() + 10;
    for (let n = 101; n <= 160; n++) room.durable(base + n, "message.accepted", "message", `msg_chn_a_${n}`);
    room.runTimers();
    await settle(100);
    expect((controller.current().questionListRevision ?? 0) - lists).toBe(0);
    expect(room.since(mark).filter(path => path.includes("/question-batches"))).toHaveLength(1);
    controller.stop();
  });
  it("a write response older than the member the page already holds does not roll it back", async () => {
    const {room, controller} = await started({[channelA]: range(1, 10)});
    const newer = {...room.members[0], id: "mem_agent01", revision: 3, display_name: "New"};
    room.extra.set("/api/v1/members/mem_agent01", (path: string, init?: RequestInit) => init?.method === "PATCH" ? {...newer, revision: 2, display_name: "Old"} : newer);
    room.durable(room.through() + 5, "member.updated", "member", "mem_agent01");
    room.runTimers();
    await settle(60);
    expect(controller.current().snapshot?.members.find(member => member.id === "mem_agent01")?.revision).toBe(3);
    await controller.updateMember("mem_agent01", {expected_revision: 1, display_name: "Old"});
    expect(controller.current().snapshot?.members.find(member => member.id === "mem_agent01")?.display_name).toBe("New");
    controller.stop();
  });
});

describe("For you after a reconnect", () => {
  it("re-queries personal lists only once the recovery window has reached the new sequence", async () => {
    const {room, controller} = await started({[channelA]: range(1, 200)});
    const revisions: Array<[number | undefined, number]> = [];
    controller.subscribe(state => revisions.push([state.personalRefreshRevision, state.snapshot?.through_sequence ?? 0]));
    room.sources.at(-1)!.onerror?.();
    room.channels.set(channelA, range(1, 201));
    room.runTimers();
    await settle();
    room.sources.at(-1)!.onopen?.();
    room.emit("live.snapshot", {members: [], runtime: {state: "ready"}});
    room.runTimers();
    await settle(100);
    const before = revisions[0]?.[0] ?? 0;
    const bumps = revisions.filter(([revision]) => (revision ?? 0) > before);
    expect(bumps.length).toBeGreaterThan(0);
    expect(bumps[0][1]).toBe(201);
    controller.stop();
  });
});
