import {describe, expect, it} from "vitest";
import {RoomController} from "./state";
import {mergeFirstAttachmentPage} from "./attachments";
import type {AttachmentEntry, AttachmentPage} from "./types";
import {channelA, channelB, me, PathsRoom, range, settle, type UnreadSummary} from "./paths-fixture";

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
    expect(controller.current().inbox).toEqual({unreadTotal: 3, unreadPriority: 1, byChannel: {[channelA]: 1, [channelB]: 2},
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
    const mark = room.requests.length, revision = controller.current().questionRevision ?? 0;
    room.durable(500, "message.question_batch.updated", "message", "msg_chn_b_1");
    room.runTimers();
    await settle(60);
    expect(room.since(mark).filter(path => path.includes("/question-batches?"))).toHaveLength(1);
    expect(controller.current().questionRevision).toBe(revision + 1);
    controller.stop();
  });
});

describe("P-5 the attachment list", () => {
  const entry = (index: number): AttachmentEntry => ({id: `att_${index}`, file_name: `f${index}`, media_type: "text/plain", size_bytes: index, sha256: "x", removed: false, message_id: `msg_${index}`, channel_id: channelA, sender_member_id: "mem_other", created_at: "2026-01-01T00:00:00Z"} as unknown as AttachmentEntry);
  const listing = (from: number, to: number, cursor: string | null): AttachmentPage => ({attachments: Array.from({length: to - from + 1}, (_, index) => entry(from + index)), next_cursor: cursor, total_count: 9000, total_bytes: 9} as unknown as AttachmentPage);
  it("a fresh first page replaces the first page, deeper rows stay, nothing is listed twice, and at most 300 rows are kept", () => {
    const old = listing(1, 400, "deep");
    const merged = mergeFirstAttachmentPage(old, listing(1, 50, "next"));
    expect(merged.attachments).toHaveLength(300);
    expect(new Set(merged.attachments.map(item => item.id)).size).toBe(300);
    expect(merged.attachments.slice(0, 50).map(item => item.id)).toEqual(listing(1, 50, null).attachments.map(item => item.id));
    expect(merged.next_cursor).toBe("deep");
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
  it("an answered page without next_before_sequence is refused", async () => {
    const {room, controller} = await started({[channelA]: range(1, 5)});
    room.extra.set("/api/v1/members/mem_me/question-batches", () => ({items: [], next_after_sequence: 0, has_more: false, total: null}));
    await expect(controller.questionBatches({state: "answered", before: 99})).rejects.toThrow("invalid question list");
    controller.stop();
  });
});
