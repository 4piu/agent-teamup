// @vitest-environment jsdom
// AT-469 (page rows): messages named by ID are read together (BF-1 to BF-4), and a hidden tab reads only what it needs to notify (BF-5, BF-6).
import {afterEach, describe, expect, it, vi} from "vitest";
import {RoomController} from "./state";
import {channelA, channelB, message, PathsRoom, range, settle} from "./paths-fixture";

const batchPath = /^\/api\/v1\/messages:batch-get\?message_ids=/;
const singleRead = /^\/api\/v1\/messages\/msg_/;
const idsOf = (path: string) => path.split("message_ids=")[1].split(",");
let visibility: "visible" | "hidden" = "visible";
Object.defineProperty(document, "visibilityState", {configurable: true, get: () => visibility});
const show = (state: "visible" | "hidden") => { visibility = state; document.dispatchEvent(new Event("visibilitychange")); };

async function started(channels: Record<string, ReturnType<typeof range>>) {
  const room = new PathsRoom(channels);
  const controller = new RoomController(room);
  await controller.start();
  room.emit("live.snapshot", {members: [], runtime: {state: "ready"}});
  await settle();
  return {room, controller};
}
afterEach(() => { visibility = "visible"; });

describe("BF-1, BF-4 the messages the page owes are read together", () => {
  it("30 arrivals in one collection are one batch request and no single reads", async () => {
    const {room, controller} = await started({[channelA]: range(1, 40)});
    const mark = room.requests.length;
    for (const item of range(41, 70)) { room.channels.get(channelA)!.push(item); room.durable(item.accepted_sequence + 100, "message.accepted", "message", item.id); }
    room.runTimers(); await settle(60);
    const reads = room.since(mark).filter(path => batchPath.test(path));
    expect(reads).toHaveLength(1);
    expect(idsOf(reads[0])).toHaveLength(30);
    expect(room.since(mark).filter(path => singleRead.test(path))).toHaveLength(0);
    expect(controller.current().messages.at(-1)?.accepted_sequence).toBe(70);
    controller.stop();
  });

  it("more than 100 IDs go in requests of at most 100; a missing ID is gone, a failed request is failed", async () => {
    const {room, controller} = await started({[channelA]: range(1, 5), [channelB]: range(1, 230, channelB)});
    const wanted = range(1, 230, channelB).map(item => item.id);
    const mark = room.requests.length;
    const read = await controller.readOriginals([...wanted, "msg_unknown"]);
    const requests = room.since(mark).filter(path => batchPath.test(path));
    expect(requests.map(path => idsOf(path).length).sort((a, b) => a - b)).toEqual([31, 100, 100]);
    expect(room.since(mark).filter(path => singleRead.test(path))).toHaveLength(0);
    expect(read.found.size).toBe(230);
    expect(read.gone).toEqual(["msg_unknown"]);
    expect(read.failed).toEqual([]);
    room.failing.set("/api/v1/messages:batch-get", 503);
    const failed = await controller.readOriginals(wanted.slice(0, 3));
    expect(failed.found.size).toBe(0);
    expect(failed.failed).toEqual(wanted.slice(0, 3));
    expect((await controller.readOriginals(wanted.slice(0, 3))).found.size).toBe(3);
    controller.stop();
  });
});

describe("BF-5, BF-6 a hidden tab reads what notifies and catches up when shown", () => {
  const change = (room: PathsRoom, from: number, to: number) => {
    for (let index = from; index <= to; index++) room.durable(1000 + index, "message.reactions.updated", "message", `msg_${channelA}_${index}`);
  };

  it("collects changes to shown messages without reading them, but reads an arrival", async () => {
    const {room, controller} = await started({[channelA]: range(1, 40)});
    show("hidden");
    const mark = room.requests.length;
    change(room, 1, 5);
    const arrival = message(41); room.channels.get(channelA)!.push(arrival); room.durable(2000, "message.accepted", "message", arrival.id);
    room.runTimers(); await settle(60);
    const reads = room.since(mark).filter(path => batchPath.test(path));
    expect(reads.map(idsOf)).toEqual([[arrival.id]]);
    expect(controller.current().messages.at(-1)?.id).toBe(arrival.id);
    controller.stop();
  });

  it("reads the collected changes together once when the tab is shown", async () => {
    const {room, controller} = await started({[channelA]: range(1, 40)});
    show("hidden");
    change(room, 1, 5);
    room.runTimers(); await settle(60);
    const mark = room.requests.length;
    expect(room.since(0).filter(path => batchPath.test(path))).toHaveLength(0);
    show("visible"); room.runTimers(); await settle(60);
    const reads = room.since(mark).filter(path => batchPath.test(path));
    expect(reads).toHaveLength(1);
    expect(idsOf(reads[0]).sort()).toEqual([1, 2, 3, 4, 5].map(index => `msg_${channelA}_${index}`).sort());
    expect(room.since(mark).filter(path => singleRead.test(path))).toHaveLength(0);
    expect(room.since(mark).filter(path => /\/unread$/.test(path))).toHaveLength(1);
    controller.stop();
  });

  it("a burst of changes collected while hidden is one window refresh when shown, not a read each", async () => {
    const {room, controller} = await started({[channelA]: range(1, 300)});
    while (controller.current().hasMore) await controller.loadOlder();
    show("hidden");
    change(room, 1, 120);
    room.runTimers(); await settle(60);
    const mark = room.requests.length;
    show("visible"); room.runTimers(); await settle(60);
    expect(room.since(mark).filter(path => path === "/api/v1/snapshot")).toHaveLength(1);
    expect(room.since(mark).filter(path => batchPath.test(path))).toHaveLength(0);
    controller.stop();
  });
});

/** Runs only the newest waiting timer of one delay: the arrival collection (50 ms) or the change collection (100 ms), not the refetches a failure schedules. */
const runOnly = (room: PathsRoom, delay: number) => { const timer = room.timers.filter(item => item.delay === delay && !item.cancelled).at(-1)!; timer.cancelled = true; timer.callback(); };

describe("BF-4 a failed batch has one retry, not one per message", () => {
  it("the IDs of a failed arrival batch and of a failed change batch share one retry each", async () => {
    const {room, controller} = await started({[channelA]: range(1, 40)});
    vi.spyOn(console, "warn").mockImplementation(() => undefined);
    const stale = () => (controller as unknown as {staleReads: Map<string, () => unknown>}).staleReads;
    room.failing.set("/api/v1/messages:batch-get", 503);
    for (const item of range(41, 43)) { room.channels.get(channelA)!.push(item); room.durable(item.accepted_sequence + 100, "message.accepted", "message", item.id); }
    runOnly(room, 50); await settle(60);
    expect([...stale().keys()].filter(key => key.startsWith("accepted:"))).toHaveLength(3);
    expect(new Set(stale().values()).size).toBe(1);
    stale().clear();
    room.failing.set("/api/v1/messages:batch-get", 503);
    for (let index = 1; index <= 3; index++) room.durable(2000 + index, "message.reactions.updated", "message", `msg_${channelA}_${index}`);
    runOnly(room, 100); await settle(60);
    expect([...stale().keys()].filter(key => key.startsWith("message:"))).toHaveLength(3);
    expect(new Set(stale().values()).size).toBe(1);
    controller.stop();
  });
});

describe("BF-4, BF-5 a reconnect's retry of a failed change batch", () => {
  const reconnect = async (room: PathsRoom) => {
    room.sources.at(-1)!.onerror?.(); await settle();
    room.runTimers(); await settle();
    room.sources.at(-1)!.onopen?.(); await settle(60);
  };
  const change = (room: PathsRoom, sequence: number, index: number) => room.durable(sequence, "message.reactions.updated", "message", `msg_${channelA}_${index}`);

  it("does not read a shown-message change while the tab is hidden; the reconnect's window refresh covers it", async () => {
    const {room, controller} = await started({[channelA]: range(1, 40)});
    vi.spyOn(console, "warn").mockImplementation(() => undefined);
    room.failing.set("/api/v1/messages:batch-get", 503);
    for (let index = 1; index <= 3; index++) change(room, 3000 + index, index);
    runOnly(room, 100); await settle(60);
    show("hidden");
    const mark = room.requests.length;
    await reconnect(room);
    expect(room.since(mark).filter(path => batchPath.test(path))).toHaveLength(0);
    expect(room.since(mark).filter(path => path === "/api/v1/snapshot")).toHaveLength(1);
    show("visible"); room.runTimers(); await settle(60);
    expect(room.since(mark).filter(path => batchPath.test(path))).toHaveLength(0);
    expect(controller.current().outOfDate).toBe(false);
    controller.stop();
  });

  it("a change to an older row that stays in the window is read when the tab is shown, not lost by the reconnect's refresh", async () => {
    const {room, controller} = await started({[channelA]: range(1, 300)});
    while (controller.current().hasMore) await controller.loadOlder();
    vi.spyOn(console, "warn").mockImplementation(() => undefined);
    const older = `msg_${channelA}_5`;
    room.failing.set("/api/v1/messages:batch-get", 503);
    change(room, 4000, 5);
    runOnly(room, 100); await settle(60);
    show("hidden");
    await reconnect(room);
    const mark = room.requests.length;
    show("visible"); room.runTimers(); await settle(60);
    const reads = room.since(mark).filter(path => batchPath.test(path));
    expect(reads.map(idsOf)).toEqual([[older]]);
    expect(controller.current().outOfDate).toBe(false);
    controller.stop();
  });

  it("an ID that recovered and failed again is asked by one retry only", async () => {
    const {room, controller} = await started({[channelA]: range(1, 40)});
    vi.spyOn(console, "warn").mockImplementation(() => undefined);
    room.failing.set("/api/v1/messages:batch-get", 503);
    change(room, 4001, 1); change(room, 4002, 2);
    runOnly(room, 100); await settle(60);
    change(room, 4003, 2);
    runOnly(room, 100); await settle(60);
    room.failing.set("/api/v1/messages:batch-get", 503);
    change(room, 4004, 2); change(room, 4005, 3);
    runOnly(room, 100); await settle(60);
    const mark = room.requests.length;
    const stale = () => (controller as unknown as {staleReads: Map<string, () => Promise<unknown>>}).staleReads;
    for (const retry of new Set(stale().values())) await retry();
    await settle(60);
    const asked = room.since(mark).filter(path => batchPath.test(path)).flatMap(idsOf).sort();
    expect(asked).toEqual([1, 2, 3].map(index => `msg_${channelA}_${index}`));
    controller.stop();
  });

  it("a reconnect doesn't retry a failed change by itself: the refresh covers the rows it read", async () => {
    const {room, controller} = await started({[channelA]: range(1, 40)});
    vi.spyOn(console, "warn").mockImplementation(() => undefined);
    room.failing.set("/api/v1/messages:batch-get", 503);
    change(room, 3001, 1); change(room, 3002, 2);
    runOnly(room, 100); await settle(60);
    const mark = room.requests.length;
    await reconnect(room);
    expect(room.since(mark).filter(path => batchPath.test(path))).toHaveLength(0);
    expect(room.since(mark).filter(path => path === "/api/v1/snapshot")).toHaveLength(1);
    expect(controller.current().outOfDate).toBe(false);
    controller.stop();
  });

  it("a visible reconnect reads a failed change to a retained older row once, after the refresh", async () => {
    const {room, controller} = await started({[channelA]: range(1, 300)});
    while (controller.current().hasMore) await controller.loadOlder();
    vi.spyOn(console, "warn").mockImplementation(() => undefined);
    room.failing.set("/api/v1/messages:batch-get", 503);
    change(room, 4000, 5);
    runOnly(room, 100); await settle(60);
    const mark = room.requests.length;
    await reconnect(room);
    room.runTimers(); await settle(60);
    const reads = room.since(mark).filter(path => batchPath.test(path));
    expect(reads.map(idsOf)).toEqual([[`msg_${channelA}_5`]]);
    expect(controller.current().outOfDate).toBe(false);
    controller.stop();
  });

  it("a change whose read is out when the tab is hidden and reconnects stays owed for a retained older row", async () => {
    const {room, controller} = await started({[channelA]: range(1, 300)});
    while (controller.current().hasMore) await controller.loadOlder();
    const older = `msg_${channelA}_5`;
    let release!: (answer: unknown) => void;
    room.extra.set("/api/v1/messages:batch-get", () => new Promise(resolve => { release = resolve; }));
    change(room, 4000, 5);
    runOnly(room, 100); await settle(60);
    show("hidden");
    await reconnect(room);
    room.extra.delete("/api/v1/messages:batch-get");
    release({messages: [], missing_message_ids: []}); await settle(60);
    const mark = room.requests.length;
    show("visible"); room.runTimers(); await settle(60);
    expect(room.since(mark).filter(path => batchPath.test(path)).map(idsOf)).toEqual([[older]]);
    controller.stop();
  });
});
