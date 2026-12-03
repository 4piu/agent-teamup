// @vitest-environment jsdom
// AT-469 A-11 at the controller: random sequences of announcements, changes, collection timers, reads held and failed, a refresh held,
// reconnects, hide and show, driven through the real RoomController. Rules checked from what the room saw: one read out at a time, no read
// while a refresh is out, no change read while hidden, at most 100 IDs; and at the end the page equals the server.
import {afterEach, expect, it, vi} from "vitest";
import {RoomController} from "./state";
import {channelA, message, PathsRoom, range, settle} from "./paths-fixture";
import type {Message} from "./types";

let visibility: "visible" | "hidden" = "visible";
Object.defineProperty(document, "visibilityState", {configurable: true, get: () => visibility});
const setVisibility = (state: "visible" | "hidden") => { visibility = state; document.dispatchEvent(new Event("visibilitychange")); };
afterEach(() => { visibility = "visible"; });

const batchPath = /^\/api\/v1\/messages:batch-get\?message_ids=/;
const rows = [1, 2, 3, 4];
const arrivalFirst = 41, arrivalCount = 6;

function random(seed: number): () => number {
  let state = seed >>> 0;
  return () => { state = (state * 1664525 + 1013904223) >>> 0; return state / 2 ** 32; };
}

async function run(seed: number): Promise<void> {
  const next = random(seed);
  const pick = <T>(items: T[]): T => items[Math.floor(next() * items.length)];
  const room = new PathsRoom({[channelA]: range(1, 40)});
  const controller = new RoomController(room);
  vi.spyOn(console, "warn").mockImplementation(() => undefined);
  await controller.start();
  room.emit("live.snapshot", {members: [], runtime: {state: "ready"}});
  await settle();
  while (controller.current().hasMore) await controller.loadOlder();

  const version = new Map<string, number>(rows.map(row => [message(row).id, 0]));
  const withVersion = (row: number): Message => message(row, channelA, version.get(message(row).id)
    ? {reactions: {sequence: version.get(message(row).id)!, items: [{emoji: "👍", count: version.get(message(row).id)!, reacted_by_caller: false, member_ids: ["mem_other"], more_members: 0}], more_emoji: 0, next_cursor: null}} : {});
  const publish = (row: number) => { room.channels.get(channelA)![row - 1] = withVersion(row); };

  // The room's answers, as the room sees them: every read is recorded when it arrives and again when it answers.
  const reads: Array<{ids: string[]; hidden: boolean; refreshOut: boolean; answered: boolean}> = [];
  let refreshOut = false, batchHold = false, snapshotHold = false;
  const batchWaiting: Array<() => void> = [], snapshotWaiting: Array<() => void> = [];
  const answer = (ids: string[]) => ({
    messages: ids.flatMap(id => { const found = room.channels.get(channelA)!.find(item => item.id === id); return found ? [found] : []; }),
    missing_message_ids: ids.filter(id => !room.channels.get(channelA)!.some(item => item.id === id)),
  });
  room.extra.set("/api/v1/messages:batch-get", (path: string) => {
    const ids = decodeURIComponent(path.split("message_ids=")[1]).split(",");
    const read = {ids, hidden: visibility === "hidden", refreshOut, answered: false};
    reads.push(read);
    if (!batchHold) { read.answered = true; return answer(ids); }
    return new Promise(resolve => batchWaiting.push(() => { read.answered = true; resolve(answer(ids)); }));
  });
  room.extra.set("/api/v1/snapshot", () => {
    const snapshot = room.snapshot();
    if (!snapshotHold) return snapshot;
    snapshotHold = false; refreshOut = true;
    return new Promise(resolve => snapshotWaiting.push(() => { refreshOut = false; resolve(room.snapshot()); }));
  });

  let sequence = 5000, arrived = 0;
  const reconnect = async () => {
    room.sources.at(-1)!.onerror?.(); await settle();
    room.runTimers(); await settle();
    room.sources.at(-1)!.onopen?.(); await settle(60);
  };
  const check = () => {
    // One read out at a time.
    expect(reads.filter(read => !read.answered).length).toBeLessThanOrEqual(1);
    for (const read of reads) {
      expect(read.ids.length).toBeLessThanOrEqual(100);
      expect(new Set(read.ids).size).toBe(read.ids.length);
      // No read while a refresh is out (a read already out when the refresh started is not one of these).
      expect(read.refreshOut).toBe(false);
      // A hidden tab reads announced messages only.
      if (read.hidden) for (const id of read.ids) expect(Number(id.split("_").at(-1))).toBeGreaterThanOrEqual(arrivalFirst);
    }
  };

  try {
    for (let step = 0; step < 16; step++) {
      const action = Math.floor(next() * 11);
      if (action <= 2) { const row = pick(rows); version.set(message(row).id, version.get(message(row).id)! + 1); publish(row); room.durable(++sequence, "message.reactions.updated", "message", message(row).id); }
      else if (action === 3 && arrived < arrivalCount) { const item = message(arrivalFirst + arrived++); room.channels.get(channelA)!.push(item); room.durable(++sequence, "message.accepted", "message", item.id); }
      else if (action === 4) room.runTimers();
      else if (action === 5) setVisibility(visibility === "visible" ? "hidden" : "visible");
      else if (action === 6) await reconnect();
      else if (action === 7) { if (!snapshotWaiting.length) { snapshotHold = true; void controller.refreshAfterActivation(); } else snapshotWaiting.shift()!(); }
      else if (action === 8) { batchHold = !batchHold; if (!batchHold) while (batchWaiting.length) batchWaiting.shift()!(); }
      else if (action === 9 && !batchHold) room.failing.set("/api/v1/messages:batch-get", 503);
      else if (batchWaiting.length) batchWaiting.shift()!();
      await settle(12);
      check();
    }
    // Drain: nothing held, nothing failing, tab shown; the owed work is read and the page equals the server.
    room.failing.delete("/api/v1/messages:batch-get");
    snapshotHold = false; batchHold = false;
    while (snapshotWaiting.length) snapshotWaiting.shift()!();
    while (batchWaiting.length) batchWaiting.shift()!();
    setVisibility("visible");
    for (let round = 0; round < 4; round++) { room.runTimers(); await settle(60); while (batchWaiting.length) batchWaiting.shift()!(); await settle(20); }
    // A failed entry waits for its next read; the notice's Retry asks for it (a refresh that reads what it can, then the rest).
    if (controller.current().outOfDate) { await controller.refreshOutOfDate(); for (let round = 0; round < 3; round++) { room.runTimers(); await settle(60); } }
    check();
    const owed = (controller as unknown as {owed: {size(): number}}).owed;
    expect(owed.size()).toBe(0);
    for (const row of rows) {
      const shown = controller.current().messages.find(item => item.id === message(row).id);
      expect(shown?.reactions?.items[0]?.count ?? 0).toBe(version.get(message(row).id));
    }
    for (let index = 0; index < arrived; index++) expect(controller.current().messages.some(item => item.id === message(arrivalFirst + index).id)).toBe(true);
  } finally { controller.stop(); }
}

it("under 24 random sequences the controller reads what it owes, one read at a time, never during a refresh or for a hidden change, and ends equal to the server", async () => {
  for (let seed = 1; seed <= Number(process.env.SEEDS ?? 24); seed++) {
    try { await run(seed); } catch (error) { throw new Error(`seed ${seed}: ${(error as Error).message}`, {cause: error}); }
  }
}, 240000);
