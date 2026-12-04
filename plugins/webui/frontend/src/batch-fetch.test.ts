// @vitest-environment jsdom
// AT-469 (page rows): messages named by ID are read together (BF-1 to BF-4), and a hidden tab reads only what it needs to notify (BF-5, BF-6).
import {afterEach, describe, expect, it, vi} from "vitest";
import {HTTPError, RoomController} from "./state";
import {channelA, channelB, message, PathsRoom, range, settle} from "./paths-fixture";

const batchPath = /^\/api\/v1\/messages:batch-get\?message_ids=/;
const singleRead = /^\/api\/v1\/messages\/msg_/;
const idsOf = (path: string) => path.split("message_ids=")[1].split(",");
let visibility: "visible" | "hidden" = "visible";
Object.defineProperty(document, "visibilityState", {configurable: true, get: () => visibility});
const show = (state: "visible" | "hidden") => { visibility = state; document.dispatchEvent(new Event("visibilitychange")); };

async function started(channels: Record<string, ReturnType<typeof range>>) {
  const room = new PathsRoom(channels);
  room.extra.set("/sidebar-order", () => ({revision: 0, channels: [], members: []}));
  const controller = new RoomController(room);
  await controller.start();
  room.emit("live.snapshot", {members: [], runtime: {state: "ready"}});
  await settle();
  return {room, controller};
}
afterEach(() => { visibility = "visible"; });
/** The notice's Retry: failed entries become queued, the window is read again, and what stayed owed is read (OL-9). */
const retryNotice = async (room: PathsRoom, controller: RoomController) => { await controller.refreshOutOfDate(); room.runTimers(); await settle(60); };
const noBatchSince = (room: PathsRoom, mark: number) => expect(room.since(mark).filter(path => batchPath.test(path))).toHaveLength(0);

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
    // OL-5: the refresh settles the rows it read; a retained older row it didn't read is read afterwards, one read out at a time, at most 100 IDs each.
    const reads = room.since(mark).filter(path => batchPath.test(path)).map(idsOf);
    expect(reads.length).toBeLessThanOrEqual(2);
    for (const ids of reads) expect(ids.length).toBeLessThanOrEqual(100);
    controller.stop();
  });
});

/** Runs only the newest waiting timer of one delay: the collection time of the owed reads (100 ms), not the refetches a failure schedules. */
/** Lets the collection time of the owed reads pass: runs the newest waiting wake-up of the start decision (a read or refresh that is out leaves none: its answer asks again, OL-9). */
const runOnly = (room: PathsRoom, delay: number) => { const timer = room.timers.filter(item => item.delay <= delay && item.delay >= 50 && !item.cancelled).at(-1); if (!timer) return; timer.cancelled = true; timer.callback(); };

describe("BF-4 a failed batch has one retry, not one per message", () => {
  it("the IDs of a failed arrival batch and of a failed change batch are each one request, and stay owed until read", async () => {
    const {room, controller} = await started({[channelA]: range(1, 40)});
    vi.spyOn(console, "warn").mockImplementation(() => undefined);
    const owed = () => (controller as unknown as {owed: {entriesOf(): Array<{id: string; kind: string; state: string}>}}).owed.entriesOf();
    room.failing.set("/api/v1/messages:batch-get", 503);
    const mark = room.requests.length;
    for (const item of range(41, 43)) { room.channels.get(channelA)!.push(item); room.durable(item.accepted_sequence + 100, "message.accepted", "message", item.id); }
    runOnly(room, 100); await settle(60);
    expect(room.since(mark).filter(path => batchPath.test(path)).map(idsOf)).toHaveLength(1);
    expect(owed().filter(entry => entry.kind === "arrival" && entry.state === "failed")).toHaveLength(3);
    expect(controller.current().outOfDate).toBe(true);
    room.failing.set("/api/v1/messages:batch-get", 503);
    for (let index = 1; index <= 3; index++) room.durable(2000 + index, "message.reactions.updated", "message", `msg_${channelA}_${index}`);
    const next = room.requests.length;
    runOnly(room, 100); await settle(60);
    // The change read also carries the failed arrivals (OL-3: every queued or failed entry, up to 100); one request.
    expect(room.since(next).filter(path => batchPath.test(path))).toHaveLength(1);
    expect(owed().filter(entry => entry.state === "failed").length).toBe(6);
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
    const {room, controller} = await started({[channelA]: range(1, 300)});
    while (controller.current().hasMore) await controller.loadOlder();
    vi.spyOn(console, "warn").mockImplementation(() => undefined);
    room.failing.set("/api/v1/messages:batch-get", 503);
    change(room, 4001, 1); change(room, 4002, 2);
    runOnly(room, 100); await settle(60);
    change(room, 4003, 2);
    runOnly(room, 100); await settle(60);
    room.failing.set("/api/v1/messages:batch-get", 503);
    change(room, 4004, 2); change(room, 4005, 3);
    runOnly(room, 100); await settle(60);
    expect(controller.current().outOfDate).toBe(true);
    const mark = room.requests.length;
    await reconnect(room); room.runTimers(); await settle(60);
    const asked = room.since(mark).filter(path => batchPath.test(path)).flatMap(idsOf).sort();
    // Row 1 recovered with the read a later event for row 2 started (it was carried with the failed entries); the reconnect asks again for rows 2 and 3 once (R-34a).
    expect(asked).toEqual([2, 3].map(index => `msg_${channelA}_${index}`));
    expect(controller.current().outOfDate).toBe(false);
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

  it("a change whose read is out when the tab is hidden and reconnects stays owed (failed) until the tab is shown, then one read asks for the retained older row (OL-15)", async () => {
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
    // The read failed after the reconnect's refresh answered, so the refresh didn't re-queue it: it stays failed while the tab is hidden.
    expect(controller.current().outOfDate).toBe(true);
    const mark = room.requests.length;
    show("visible"); room.runTimers(); await settle(60);
    // OL-15, BF-6: on show the failed read is asked for again, once.
    expect(room.since(mark).filter(path => batchPath.test(path)).map(idsOf)).toEqual([[older]]);
    controller.stop();
  });
});

// A-12: the replays of the reviewer's four findings (OL-4, OL-5, OL-6), as the ledger answers them.

describe("BF-4/BF-6 reconnect retains only the work actually owed", () => {
  const change = (room: PathsRoom, sequence: number, index: number) =>
    room.durable(sequence, "message.reactions.updated", "message", message(index).id);
  const reconnect = async (room: PathsRoom) => {
    const timerCount = room.timers.length;
    room.sources.at(-1)!.onerror!();
    const retry = room.timers[timerCount];
    retry.cancelled = true;
    retry.callback();
    await settle(60);
    room.sources.at(-1)!.onopen!();
    await settle(60);
  };

  it("a reconnect serves previously failed shown rows already covered by its latest page", async () => {
    const {room,controller}=await started({[channelA]:range(1,40)});
    try {
      room.failing.set("/api/v1/messages:batch-get",503);
      change(room,2001,1); change(room,2002,2);
      runOnly(room,100); await settle(60);
      change(room,2003,2);
      runOnly(room,100); await settle(60);
      room.failing.set("/api/v1/messages:batch-get",503);
      change(room,2004,2); change(room,2005,3);
      runOnly(room,100); await settle(60);
      const mark=room.requests.length;
      await reconnect(room);
      expect(room.since(mark).filter(path=>batchPath.test(path)).flatMap(idsOf).sort())
        .toEqual([]);
    } finally {controller.stop();}
  });

  it("a hidden reconnect keeps a failed change for a retained row outside the latest page", async () => {
    const {room,controller}=await started({[channelA]:range(1,190)});
    try {
      await controller.loadOlder();
      const id=message(1).id;
      const row=()=>controller.current().messages.find(row=>row.id===id);
      const reactions=()=>row()?.reactions?.items;
      expect(row()).toBeDefined();
      expect(reactions()).toBeUndefined();
      const reaction={emoji:"👍",count:1,reacted_by_caller:false,member_ids:["mem_other"],more_members:0};
      room.channels.get(channelA)![0]=message(1,channelA,{reactions:{sequence:1,items:[reaction],more_emoji:0,next_cursor:null}});
      room.failing.set("/api/v1/messages:batch-get",503);
      change(room,2001,1); runOnly(room,100); await settle(60);
      expect(controller.current().outOfDate).toBe(true);
      show("hidden");
      const mark=room.requests.length;
      await reconnect(room);
      expect(room.since(mark).filter(path=>batchPath.test(path))).toHaveLength(0);
      expect(row()).toBeDefined();
      expect(reactions()).toBeUndefined();
      show("visible");
      room.runTimers(); await settle(60);
      expect(reactions()).toEqual([reaction]);
    } finally {controller.stop();}
  });
});

describe("BF-4/BF-6 reconnect accounts for outstanding changes to retained rows", () => {
  const batch = "/api/v1/messages:batch-get";
  const reconnect = async (room: PathsRoom) => {
    const timerCount = room.timers.length;
    room.sources.at(-1)!.onerror!();
    const retry = room.timers[timerCount];
    retry.cancelled = true;
    retry.callback();
    await settle(60);
    room.sources.at(-1)!.onopen!();
    await settle(60);
  };
  const prepare = async () => {
    const {room, controller} = await started({[channelA]: range(1, 190)});
    await controller.loadOlder();
    const id = message(1).id;
    const row = () => controller.current().messages.find(item => item.id === id);
    expect(row()).toBeDefined();
    expect(row()?.reactions?.items).toBeUndefined();
    const reaction = {emoji:"👍", count:1, reacted_by_caller:false, member_ids:["mem_other"], more_members:0};
    const updated = message(1, channelA, {reactions:{sequence:1, items:[reaction], more_emoji:0, next_cursor:null}});
    room.channels.get(channelA)![0] = updated;
    const change = () => room.durable(2001, "message.reactions.updated", "message", id);
    return {room, controller, id, row, reaction, updated, change};
  };

  it("a visible reconnect retries a failed change to a retained older row once", async () => {
    const {room, controller, id, row, reaction, change} = await prepare();
    try {
      room.failing.set(batch, 503);
      change();
      runOnly(room, 100);
      await settle(60);
      expect(controller.current().outOfDate).toBe(true);
      const mark = room.requests.length;
      await reconnect(room);
      room.runTimers();
      await settle(60);
      expect(row()?.reactions?.items).toEqual([reaction]);
      expect(room.since(mark).filter(path => batchPath.test(path)).map(idsOf)).toEqual([[id]]);
    } finally { controller.stop(); }
  });

  it("a hidden reconnect preserves a retained older row's first change read when superseding it", async () => {
    const {room, controller, id, row, reaction, updated, change} = await prepare();
    try {
      let finish!: (reply: {messages: [typeof updated]; missing_message_ids: string[]}) => void;
      room.extra.set(batch, () => new Promise(resolve => { finish = resolve; }));
      const mark = room.requests.length;
      change();
      runOnly(room, 100);
      await settle(60);
      expect(room.since(mark).filter(path => batchPath.test(path)).map(idsOf)).toEqual([[id]]);
      expect(finish).toBeTypeOf("function");
      room.extra.delete(batch);
      show("hidden");
      await reconnect(room);
      expect(row()).toBeDefined();
      finish({messages:[updated], missing_message_ids:[]});
      await settle(60);
      show("visible");
      room.runTimers();
      await settle(60);
      expect(row()?.reactions?.items).toEqual([reaction]);
    } finally { controller.stop(); }
  });
});

describe("BF-4/BF-6 reconnect keeps changes the refresh cannot cover", () => {
  const batch = "/api/v1/messages:batch-get";
  const openRetry = async (room: PathsRoom, timer: {callback: () => void; cancelled: boolean}) => {
    timer.cancelled = true;
    timer.callback();
    await settle(60);
    room.sources.at(-1)!.onopen!();
    await settle(60);
  };
  const reconnect = async (room: PathsRoom) => {
    const timerCount = room.timers.length;
    room.sources.at(-1)!.onerror!();
    await openRetry(room, room.timers[timerCount]);
  };

  it("an earlier answer cannot release the later in-flight change to the same retained row", async () => {
    const {room, controller} = await started({[channelA]: range(1, 190)});
    try {
      await controller.loadOlder();
      const id = message(1).id;
      const row = () => controller.current().messages.find(item => item.id === id);
      expect(row()).toBeDefined();
      const one = {emoji:"👍", count:1, reacted_by_caller:false, member_ids:["mem_other"], more_members:0};
      const two = {...one, count:2, member_ids:["mem_other", "mem_third"]};
      const withReaction = (sequence: number, reaction: typeof one) => message(1, channelA, {
        reactions:{sequence, items:[reaction], more_emoji:0, next_cursor:null},
      });
      const pending: Array<(reply: {messages: ReturnType<typeof message>[]; missing_message_ids: string[]}) => void> = [];
      room.extra.set(batch, () => new Promise(resolve => { pending.push(resolve); }));
      const first = withReaction(1, one), second = withReaction(2, two);
      room.channels.get(channelA)![0] = first;
      room.durable(2001, "message.reactions.updated", "message", id);
      runOnly(room, 100); await settle(60);
      room.channels.get(channelA)![0] = second;
      room.durable(2002, "message.reactions.updated", "message", id);
      runOnly(room, 100); await settle(60);
      // OL-3: one read is out at a time; the second change raised the entry's generation and waits.
      expect(pending).toHaveLength(1);
      show("hidden");
      pending[0]({messages:[first], missing_message_ids:[]});
      await settle(60);
      expect(row()?.reactions?.items).toEqual([one]);
      room.extra.delete(batch);
      await reconnect(room);
      expect(pending).toHaveLength(1);
      // OL-4: the answered read didn't settle the entry (its generation moved); it is read again once the tab is shown.
      show("visible"); room.runTimers(); await settle(60);
      expect(row()?.reactions?.items).toEqual([two]);
      expect((controller as unknown as {owed: {size(): number}}).owed.size()).toBe(0);
    } finally { controller.stop(); }
  });

  it("a failed arrival beyond the refreshed around-window remains counted", async () => {
    const {room, controller} = await started({[channelA]: range(1, 190)});
    try {
      expect(await controller.openAround(message(1).id)).toBe(true);
      expect(controller.current().hasNewer).toBe(true);
      expect(controller.current().newerCount).toBe(0);
      const arrived = message(191);
      room.channels.get(channelA)!.push(arrived);
      room.failing.set(batch, 503);
      room.durable(2001, "message.accepted", "message", arrived.id);
      runOnly(room, 100); await settle(60);
      expect(controller.current().outOfDate).toBe(true);
      await reconnect(room);
      room.runTimers(); await settle(60);
      expect(controller.current().messages.at(-1)?.accepted_sequence).toBe(101);
      expect(controller.current().newerCount).toBe(1);
      expect(controller.current().outOfDate).toBe(false);
    } finally { controller.stop(); }
  });

  it("a failed reconnect refresh keeps the retained change owed for the next refresh", async () => {
    const {room, controller} = await started({[channelA]: range(1, 190)});
    try {
      await controller.loadOlder();
      const id = message(1).id;
      const row = () => controller.current().messages.find(item => item.id === id);
      const reaction = {emoji:"👍", count:1, reacted_by_caller:false, member_ids:["mem_other"], more_members:0};
      room.channels.get(channelA)![0] = message(1, channelA, {reactions:{sequence:1, items:[reaction], more_emoji:0, next_cursor:null}});
      room.failing.set(batch, 503);
      room.durable(2001, "message.reactions.updated", "message", id);
      runOnly(room, 100); await settle(60);
      expect(controller.current().outOfDate).toBe(true);
      room.failing.set("/api/v1/snapshot", 503);
      const mark = room.requests.length;
      await reconnect(room);
      expect(controller.current().connection).toBe("lost");
      expect(room.since(mark).filter(path => batchPath.test(path))).toHaveLength(0);
      const retry = room.timers.filter(item => item.delay === 500 && !item.cancelled).at(-1)!; // the failed refresh moved the delays on (RB-2)
      await openRetry(room, retry);
      room.runTimers(); await settle(60);
      expect(controller.current().connection).toBe("connected");
      expect(room.since(mark).filter(path => batchPath.test(path)).map(idsOf)).toEqual([[id]]);
      expect(row()?.reactions?.items).toEqual([reaction]);
    } finally { controller.stop(); }
  });
});

describe("AT-469 review: the ledger at the controller boundary", () => {
  const batch = "/api/v1/messages:batch-get";
  const reaction = {emoji:"👍", count:1, reacted_by_caller:false, member_ids:["mem_other"], more_members:0};
  const reacted = (sequence: number) => message(sequence, channelA, {reactions:{sequence:1, items:[reaction], more_emoji:0, next_cursor:null}});

  it("OL-5: a change raised during a held refresh is read once after the refresh answers", async () => {
    const {room, controller} = await started({[channelA]: range(1, 40)});
    try {
      const snapshot = room.snapshot();
      let release!: (answer: typeof snapshot) => void;
      room.extra.set("/api/v1/snapshot", () => new Promise(resolve => { release = resolve; }));
      const mark = room.requests.length;
      const refreshing = controller.refreshAfterActivation();
      await settle(60);
      expect(release).toBeTypeOf("function");
      expect(room.since(mark)).toContain("/api/v1/snapshot");
      const changed = reacted(1);
      room.channels.get(channelA)![0] = changed;
      room.durable(2001, "message.reactions.updated", "message", changed.id);
      runOnly(room, 100); await settle(60);
      const whileRefreshing = room.since(mark).filter(path => batchPath.test(path));
      room.extra.delete("/api/v1/snapshot");
      release(snapshot);
      await refreshing;
      room.runTimers(); await settle(60);
      expect(controller.current().messages[0]?.reactions?.items).toEqual([reaction]);
      expect(room.since(mark).filter(path => batchPath.test(path)).map(idsOf)).toEqual([[changed.id]]);
      expect(whileRefreshing).toEqual([]);
    } finally { controller.stop(); }
  });

  it("OL-3/BF-4: a burst of 41 arrivals waiting behind a held batch uses a refresh", async () => {
    const {room, controller} = await started({[channelA]: range(1, 40)});
    try {
      const first = message(41);
      let release!: (answer: {messages: [typeof first]; missing_message_ids: []}) => void;
      room.extra.set(batch, () => new Promise(resolve => { release = resolve; }));
      room.channels.get(channelA)!.push(first);
      room.durable(2001, "message.accepted", "message", first.id);
      runOnly(room, 100); await settle(60);
      expect(release).toBeTypeOf("function");
      room.extra.delete(batch);
      const mark = room.requests.length;
      for (const item of range(42, 82)) {
        room.channels.get(channelA)!.push(item);
        room.durable(2000 + item.accepted_sequence, "message.accepted", "message", item.id);
      }
      release({messages:[first], missing_message_ids:[]});
      await settle(60);
      room.runTimers(); await settle(60);
      expect(controller.current().messages.at(-1)?.id).toBe(message(82).id);
      expect(room.since(mark).filter(path => batchPath.test(path))).toEqual([]);
      expect(room.since(mark).filter(path => path === "/api/v1/snapshot")).toHaveLength(1);
    } finally { controller.stop(); }
  });

  it("BF-4: a mixed response publishes the arrival and reaction in one view update", async () => {
    const {room, controller} = await started({[channelA]: range(1, 40)});
    const previous = message(1);
    const first = message(41);
    const arriving = message(42);
    const views: Array<[boolean, number]> = [];
    const unsubscribe = controller.subscribe(view => {
      const hasArrival = view.messages.some(item => item.id === arriving.id);
      const ticks = view.messages.find(item => item.id === previous.id)?.reactions?.items[0]?.count ?? 0;
      if (views.at(-1)?.[0] !== hasArrival || views.at(-1)?.[1] !== ticks) views.push([hasArrival, ticks]);
    });
    try {
      let release!: (answer: {messages: [typeof first]; missing_message_ids: []}) => void;
      room.extra.set(batch, () => new Promise(resolve => { release = resolve; }));
      room.channels.get(channelA)!.push(first);
      room.durable(2000, "message.accepted", "message", first.id);
      runOnly(room, 100); await settle(60);
      expect(release).toBeTypeOf("function");
      const mark = room.requests.length;
      room.channels.get(channelA)![0] = reacted(1);
      room.channels.get(channelA)!.push(arriving);
      room.durable(2001, "message.reactions.updated", "message", previous.id);
      room.durable(2002, "message.accepted", "message", arriving.id);
      runOnly(room, 100);
      runOnly(room, 100); await settle(60);
      room.extra.delete(batch);
      release({messages:[first], missing_message_ids:[]});
      await settle(60);
      // The collection time of the two entries raised during the read passes after it answers.
      room.runTimers(); await settle(60);
      expect(room.since(mark).filter(path => batchPath.test(path)).map(idsOf)).toEqual([[previous.id, arriving.id]]);
      expect(views).toEqual([[false, 0], [true, 1]]);
    } finally { unsubscribe(); controller.stop(); }
  });

  it("OL-1: switching channels leaves a still-retained row owed", async () => {
    const {room, controller} = await started({[channelA]: range(1, 40), [channelB]: [message(50, channelB)]});
    const id = message(1).id;
    const owner = Symbol();
    controller.retainMessageWindow(owner, [message(1)]);
    try {
      room.channels.get(channelA)![0] = reacted(1);
      room.durable(2001, "message.reactions.updated", "message", id);
      const mark = room.requests.length;
      await controller.selectChannel(channelB);
      room.runTimers(); await settle(60);
      expect(controller.current().selectedChannelID).toBe(channelB);
      expect(room.since(mark).filter(path => batchPath.test(path)).map(idsOf)).toEqual([[id]]);
      expect(controller.knownMessage(id)?.reactions?.items).toEqual([reaction]);
    } finally { controller.releaseMessageWindow(owner); controller.stop(); }
  });
});


describe("OL-3 controller dispatch review", () => {
  it("a departed row's elapsed timer does not start a new channel's change early", async () => {
    const first = message(41);
    const changed = message(50, channelB);
    const batch = "/api/v1/messages:batch-get";
    const {room, controller} = await started({[channelA]: range(1, 40), [channelB]: [changed]});
    try {
      let release!: (answer: {messages: [typeof first]; missing_message_ids: []}) => void;
      room.extra.set(batch, () => new Promise(resolve => { release = resolve; }));
      room.channels.get(channelA)!.push(first);
      room.durable(2000, "message.accepted", "message", first.id);
      runOnly(room, 100); await settle(60);
      expect(release).toBeTypeOf("function");
      room.durable(2001, "message.reactions.updated", "message", message(1).id);
      runOnly(room, 100); await settle(60);
      await controller.selectChannel(channelB);
      expect(controller.current().selectedChannelID).toBe(channelB);

      const mark = room.requests.length;
      room.durable(2002, "message.reactions.updated", "message", changed.id);
      room.extra.delete(batch);
      release({messages:[first], missing_message_ids:[]});
      await settle(60);
      const beforeChangeTimer = room.since(mark).filter(path => batchPath.test(path)).map(idsOf);

      runOnly(room, 100); await settle(60);
      expect(room.since(mark).filter(path => batchPath.test(path)).map(idsOf)).toEqual([[changed.id]]);
      expect(beforeChangeTimer).toEqual([]);
    } finally { controller.stop(); }
  });

  it("an overflow raised during a refresh is counted after it answers", async () => {
    const {room, controller} = await started({[channelA]: range(1, 40)});
    try {
      const snapshot = room.snapshot();
      let release!: (answer: typeof snapshot) => void;
      room.extra.set("/api/v1/snapshot", () => new Promise(resolve => { release = resolve; }));
      const mark = room.requests.length;
      const refreshing = controller.refreshAfterActivation();
      await settle(60);
      expect(release).toBeTypeOf("function");
      for (const item of range(41, 81)) {
        room.channels.get(channelA)!.push(item);
        room.durable(2000 + item.accepted_sequence, "message.accepted", "message", item.id);
      }
      runOnly(room, 100); await settle(60);
      expect(room.since(mark).filter(path => batchPath.test(path))).toEqual([]);
      expect(room.since(mark).filter(path => path === "/api/v1/snapshot")).toHaveLength(1);
      room.extra.delete("/api/v1/snapshot");
      release(snapshot);
      await refreshing;
      room.runTimers(); await settle(60);
      expect(room.since(mark).filter(path => batchPath.test(path))).toEqual([]);
      expect(room.since(mark).filter(path => path === "/api/v1/snapshot")).toHaveLength(2);
    } finally { controller.stop(); }
  });

  it("an overflow of rows outside this channel refreshes once then drains in 100-ID batches", async () => {
    const {room, controller} = await started({[channelA]: range(1, 40), [channelB]: [message(1, channelB)]});
    let clock: {mockRestore(): void} | undefined;
    try {
      const mark = room.requests.length;
      const arrivals = range(41, 190, channelB);
      // OL-17: event order is the time of the event, then the ID, so each arrival is raised a millisecond after the one before.
      let millisecond = Date.now(); clock = vi.spyOn(Date, "now").mockImplementation(() => millisecond++);
      for (const item of arrivals) {
        room.channels.get(channelB)!.push(item);
        room.durable(2000 + item.accepted_sequence, "message.accepted", "message", item.id);
      }
      for (let step = 0; step < 4; step++) {
        room.runTimers(); await settle(60);
      }
      expect(room.since(mark).filter(path => path === "/api/v1/snapshot")).toHaveLength(1);
      expect(room.since(mark).filter(path => batchPath.test(path)).map(idsOf)).toEqual([
        arrivals.slice(0, 100).map(item => item.id),
        arrivals.slice(100).map(item => item.id)
      ]);
    } finally { clock?.mockRestore(); controller.stop(); }
  });
});

describe("OL-9 step 2 counts each kind on its own", () => {
  it("21 arrivals and 20 changes make one read, not a refresh", async () => {
    const {room, controller} = await started({[channelA]: range(1, 200)});
    try {
      while (controller.current().hasMore) await controller.loadOlder();
      const mark = room.requests.length;
      const arrivals = range(201, 221);
      for (const item of arrivals) { room.channels.get(channelA)!.push(item); room.durable(5000 + item.accepted_sequence, "message.accepted", "message", item.id); }
      for (let index = 1; index <= 20; index++) room.durable(6000 + index, "message.reactions.updated", "message", `msg_${channelA}_${index}`);
      room.runTimers(); await settle(60);
      expect(room.since(mark).filter(path => path === "/api/v1/snapshot")).toHaveLength(0);
      expect(room.since(mark).filter(path => batchPath.test(path)).map(idsOf).map(ids => ids.length)).toEqual([41]);
    } finally { controller.stop(); }
  });
});

it("OL-9 drains queued arrivals after a full batch fails", async () => {
  const {room, controller} = await started({[channelA]: range(1, 40), [channelB]: [message(1, channelB)]});
  let clock: {mockRestore(): void} | undefined;
  const arrivals = range(41, 190, channelB);
  let attempts = 0;
  room.extra.set("/api/v1/messages:batch-get", path => {
    const ids = idsOf(path);
    if (++attempts <= 2) throw new Error("503");
    return {messages: ids.map(id => arrivals.find(item => item.id === id)), missing_message_ids: []};
  });
  try {
    const mark = room.requests.length;
    // OL-17: each arrival is raised a millisecond after the one before.
    let millisecond = Date.now(); clock = vi.spyOn(Date, "now").mockImplementation(() => millisecond++);
    for (const item of arrivals) {
      room.channels.get(channelB)!.push(item);
      room.durable(2000 + item.accepted_sequence, "message.accepted", "message", item.id);
    }
    for (let step = 0; step < 4; step++) {
      room.runTimers(); await settle(60);
    }
    const reads = room.since(mark).filter(path => batchPath.test(path)).map(idsOf);
    expect(reads[0]).toEqual(arrivals.slice(0, 100).map(item => item.id));
    expect(reads[1]).toContain(arrivals[100].id);
  } finally { clock?.mockRestore(); controller.stop(); }
});

it("R-34a retries a read that fails while the reconnect refresh is out", async () => {
  const {room, controller} = await started({[channelA]: range(1, 190)});
  const batch = "/api/v1/messages:batch-get";
  const snapshot = "/api/v1/snapshot";
  try {
    await controller.loadOlder();
    const retained = message(1).id;
    let rejectRead!: (error: Error) => void;
    room.extra.set(batch, () => new Promise((_, reject) => { rejectRead = reject; }));
    room.durable(2001, "message.reactions.updated", "message", retained);
    runOnly(room, 100);
    await settle(60);
    expect(rejectRead).toBeTypeOf("function");

    let releaseRefresh!: () => void;
    room.extra.set(snapshot, () => new Promise(resolve => { releaseRefresh = () => resolve(room.snapshot()); }));
    const mark = room.requests.length;
    const reconnectTimerIndex = room.timers.length;
    room.sources.at(-1)!.onerror!();
    const reconnectTimer = room.timers[reconnectTimerIndex];
    reconnectTimer.cancelled = true;
    reconnectTimer.callback();
    await settle(60);
    room.sources.at(-1)!.onopen!();
    await settle(60);
    expect(controller.current().connection).toBe("connected");
    expect(releaseRefresh).toBeTypeOf("function");
    expect(controller.current().outOfDate).not.toBe(true);

    room.extra.delete(batch);
    rejectRead(new Error("503"));
    await settle(60);
    expect(controller.current().outOfDate).toBe(true);
    noBatchSince(room, mark);
    room.extra.delete(snapshot);
    releaseRefresh();
    await settle(60);
    room.runTimers();
    await settle(60);

    expect(room.since(mark).filter(path => path === snapshot)).toHaveLength(1);
    expect(room.since(mark).filter(path => batchPath.test(path)).map(idsOf)).toEqual([[retained]]);
    expect(controller.current().outOfDate).toBe(false);
  } finally { controller.stop(); }
});

describe("OL-10 to OL-19: the closing rules", () => {
  const ownedEntries = (controller: RoomController) => (controller as unknown as {owed: {entriesOf(): Array<{id: string; kind: string; state: string}>}}).owed.entriesOf();

  it("OL-10, OL-11: Retry is one read of the failed entries at once, no refresh, and the notice stays until it answers", async () => {
    const {room, controller} = await started({[channelA]: range(1, 40)});
    vi.spyOn(console, "warn").mockImplementation(() => undefined);
    try {
      room.failing.set("/api/v1/messages:batch-get", 503);
      const arrival = message(41); room.channels.get(channelA)!.push(arrival); room.durable(2001, "message.accepted", "message", arrival.id);
      runOnly(room, 100); await settle(60);
      expect(controller.current().outOfDate).toBe(true);
      room.failing.delete("/api/v1/messages:batch-get");
      const views: Array<boolean | undefined> = [];
      controller.subscribe(view => views.push(view.outOfDate));
      const mark = room.requests.length;
      await controller.refreshOutOfDate(); await settle(60);
      expect(room.since(mark).filter(path => path === "/api/v1/snapshot")).toHaveLength(0);
      expect(room.since(mark).filter(path => batchPath.test(path)).map(idsOf)).toEqual([[arrival.id]]);
      expect(controller.current().outOfDate).toBe(false);
      expect(views.filter((value, index) => value === true && views[index - 1] === false)).toEqual([]); // OL-11: never off and on again
      expect(ownedEntries(controller)).toEqual([]);
    } finally { controller.stop(); }
  });

  it("OL-11: the notice is off while the stream is lost and shows again when it reopens", async () => {
    const {room, controller} = await started({[channelA]: range(1, 40)});
    vi.spyOn(console, "warn").mockImplementation(() => undefined);
    try {
      room.failing.set("/api/v1/messages:batch-get", 503);
      const arrival = message(41); room.channels.get(channelA)!.push(arrival); room.durable(2001, "message.accepted", "message", arrival.id);
      runOnly(room, 100); await settle(60);
      expect(controller.current().outOfDate).toBe(true);
      const timers = room.timers.length;
      room.sources.at(-1)!.onerror!(); await settle(60);
      expect(controller.current().connection).toBe("lost");
      expect(controller.current().outOfDate).toBe(false);
      const reconnectTimer = room.timers[timers]; reconnectTimer.cancelled = true; reconnectTimer.callback(); await settle(60);
      room.sources.at(-1)!.onopen!();
      expect(controller.current().outOfDate).toBe(true);
    } finally { controller.stop(); }
  });

  it("OL-19: a ledger read and a reconnect's refresh answer tell the quotes to ask for their originals again", async () => {
    const {room, controller} = await started({[channelA]: range(1, 40)});
    try {
      let told = 0;
      controller.onOriginalsRetry(() => { told++; });
      const arrival = message(41); room.channels.get(channelA)!.push(arrival); room.durable(2001, "message.accepted", "message", arrival.id);
      runOnly(room, 100); await settle(60);
      expect(told).toBe(1);
      const timers = room.timers.length;
      room.sources.at(-1)!.onerror!(); await settle(60);
      const reconnectTimer = room.timers[timers]; reconnectTimer.cancelled = true; reconnectTimer.callback(); await settle(60);
      room.sources.at(-1)!.onopen!(); await settle(60);
      expect(told).toBe(2);
    } finally { controller.stop(); }
  });

  it("A-10(b'): an arrival the latest page leaves out stays failed with the notice; one Retry reads it once and the row shows", async () => {
    const {room, controller} = await started({[channelA]: range(1, 4)});
    vi.spyOn(console, "warn").mockImplementation(() => undefined);
    try {
      const mark = room.requests.length;
      let fail!: () => void;
      room.extra.set("/api/v1/messages:batch-get", () => new Promise((_, reject) => { fail = () => reject(new HTTPError(503, {error: {message: "refused"}})); }));
      const original = message(5); room.channels.get(channelA)!.push(original); room.durable(2005, "message.accepted", "message", original.id);
      room.runTimers(); await settle(60);
      // Exactly 100 newer messages: the resync's latest page holds all of them and not the original.
      for (const item of range(6, 105)) { room.channels.get(channelA)!.push(item); room.durable(2000 + item.accepted_sequence, "message.accepted", "message", item.id); }
      room.extra.delete("/api/v1/messages:batch-get");
      const views: boolean[] = [];
      controller.subscribe(view => views.push(view.outOfDate === true));
      fail(); await settle(60);
      for (let round = 0; round < 8; round++) { room.runTimers(); await settle(60); }
      expect(views.length).toBeGreaterThan(0);
      expect(views.slice(views.indexOf(true))).not.toContain(false); // once on, the notice never drops while the original is failed
      const reads = () => room.since(mark).filter(path => batchPath.test(path)).map(idsOf).filter(ids => ids.includes(original.id));
      expect(room.since(mark).filter(path => path === "/api/v1/snapshot")).toHaveLength(1);
      expect(reads()).toEqual([[original.id]]); // only the failed one
      expect(controller.current().messages.some(item => item.id === original.id)).toBe(false);
      expect(controller.current().outOfDate).toBe(true);
      let answer!: () => void;
      room.extra.set("/api/v1/messages:batch-get", () => new Promise(resolve => { answer = () => resolve({messages: [original], missing_message_ids: []}); }));
      const retry = controller.refreshOutOfDate(); room.runTimers(); await settle(60);
      expect(reads()).toEqual([[original.id], [original.id]]); // one Retry, one read
      expect(controller.current().outOfDate).toBe(true); // OL-11: still on while the read is unanswered
      expect(views.slice(views.indexOf(true))).not.toContain(false);
      room.extra.delete("/api/v1/messages:batch-get");
      answer(); await retry; room.runTimers(); await settle(60);
      expect(reads()).toEqual([[original.id], [original.id]]); // the answer starts no further read
      expect(controller.current().messages.some(item => item.id === original.id)).toBe(true);
      expect(controller.current().outOfDate).toBe(false);
    } finally { controller.stop(); }
  });
});
