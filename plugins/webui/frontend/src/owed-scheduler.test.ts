// @vitest-environment jsdom
// AT-469 A-11 through the page's real controller: its scheduler (timers on an advancing fake clock), its reads and refreshes, and its state
// publication. Random sequences of announce, change (in either channel), time passing, read answer and failure, refresh start and answer,
// Retry, reconnect, channel switch (as separate steps, so the new channel receives events), hide and show are applied to the controller and
// to a reference model written here from OL-1 to OL-8. The bounds (100 ms collection times, the 50 ms authoritative refetch, a limit of 40, 100 IDs a read, a
// window of 100) are written in this file, not taken from production code. After every step the reference predicts:
//   - the requests the page sent, in order (snapshots, history reads and batch reads with their IDs);
//   - the owed entries (ID, kind, state), and whether a read or refresh may be out;
//   - the sequence of states published (shown values and the notice), so an intermediate publication fails.
import {afterEach, expect, it, vi} from "vitest";
import {RoomController} from "./state";
import {channelA, channelB, message, PathsRoom, range, settle} from "./paths-fixture";
import type {RoomView} from "./types";

let visibility: "visible" | "hidden" = "visible";
Object.defineProperty(document, "visibilityState", {configurable: true, get: () => visibility});
const setVisibility = (state: "visible" | "hidden") => { visibility = state; document.dispatchEvent(new Event("visibilitychange")); };
afterEach(() => { visibility = "visible"; });

const REFETCH_DELAY = 50, ARRIVAL_DELAY = 100, CHANGE_DELAY = 100, BURST_LIMIT = 40, READ_LIMIT = 100, WINDOW = 100;
const rows = [3, 31, 129, 130];
const firstArrival = 131, arrivalCount = 6, initialRows = 130;
const rowID = (row: number) => message(row).id;
const bID = message(500, channelB).id;
const interesting = (id: string) => id === bID || rows.some(row => rowID(row) === id) || (id.startsWith("msg_chn_a_") && Number(id.split("_").at(-1)) >= firstArrival);
const byID = (a: [string, number], b: [string, number]) => a[0].localeCompare(b[0], undefined, {numeric: true});

function random(seed: number): () => number {
  let state = seed >>> 0;
  return () => { state = (state * 1664525 + 1013904223) >>> 0; return state / 2 ** 32; };
}

type EntryState = "queued" | "held" | "reading" | "failed";
interface Entry {kind: "arrival" | "change"; gen: number; state: EntryState; raisedAt: number; retried: boolean; immediate: boolean}
type Timer = {kind: "wake" | "refetch"; at: number; seq: number};
type Refresh = {token: number; started: Map<string, number>; onB: boolean};

/** OL-17: the time of the event that raised the entry, then the ID. */
const order = (x: [string, Entry], y: [string, Entry]): number => x[1].raisedAt - y[1].raisedAt || (x[0] < y[0] ? -1 : 1);

/** The reference: what the page must do, written from OL-1 to OL-8, not from the controller's code. */
class Reference {
  entries = new Map<string, Entry>();
  clock = 0; refreshGen = 0; now = 0; seq = 0; hidden = false; onB = false;
  readOut?: string[];
  refreshesOut = 0; latestRefresh = 0;
  timers: Timer[] = [];
  trace: string[] = []; pubs: string[] = [];
  version = new Map<string, number>([...rows.map(row => [rowID(row), 0] as [string, number]), [bID, 0]]);
  arrived = 0;
  shown = new Map<string, number>();
  lastPub = "";
  constructor() { for (let n = 1; n <= initialRows; n++) this.shown.set(rowID(n), 0); this.lastPub = this.projection(); }

  serverCount(id: string): number { return this.version.get(id) ?? 0; }
  serverIDs(): string[] { return [...Array.from({length: initialRows}, (_, i) => rowID(i + 1)), ...Array.from({length: this.arrived}, (_, i) => rowID(firstArrival + i))]; }
  projection(): string {
    return JSON.stringify([this.notice(), [...this.shown].filter(([id]) => interesting(id)).sort(byID)]);
  }
  /** One published state, when it differs from the one before. */
  emit(): void { const value = this.projection(); if (value !== this.lastPub) { this.pubs.push(value); this.lastPub = value; } }
  /** OL-11: shown while an entry is failed or queued again without an answer; never while the stream is lost. */
  lost = false;
  notice(): boolean { return !this.lost && [...this.entries.values()].some(entry => entry.state === "failed" || entry.retried); }
  /** OL-15: on show the failed entries are queued again, due after the collection time. */
  requeueFailed(): void { for (const entry of this.entries.values()) if (entry.state === "failed") { entry.state = "queued"; entry.raisedAt = this.now; entry.retried = true; entry.immediate = false; } }
  /** OL-10: Retry queues every failed entry, due at once, and starts one read of them. */
  retry(): void {
    for (const entry of this.entries.values()) if (entry.state === "failed") { entry.state = entry.kind === "change" && this.hidden ? "held" : "queued"; entry.raisedAt = this.now; entry.retried = true; entry.immediate = true; }
    this.emit();
    this.decide();
  }
  /** OL-18: a published window that shows no row for an owed change drops it. */
  dropUnretained(): void { for (const [id, entry] of [...this.entries]) if (entry.kind === "change" && !this.shown.has(id)) this.entries.delete(id); }

  hasTimer(kind: Timer["kind"]): boolean { return this.timers.some(timer => timer.kind === kind); }
  arm(kind: "refetch"): void { if (!this.hasTimer(kind)) this.timers.push({kind, at: this.now + REFETCH_DELAY, seq: this.seq++}); }
  disarm(kind: Timer["kind"]): void { this.timers = this.timers.filter(timer => timer.kind !== kind); }
  /** The one wake-up of the start decision: kept when it is already due no later, replaced when an earlier time is needed. */
  armWake(at: number): void {
    const existing = this.timers.find(timer => timer.kind === "wake");
    if (existing && existing.at <= at) return;
    this.timers = this.timers.filter(timer => timer.kind !== "wake");
    this.timers.push({kind: "wake", at, seq: this.seq++});
  }

  raise(id: string, kind: "arrival" | "change"): void {
    const entry = this.entries.get(id), gen = ++this.clock;
    if (!entry) { this.entries.set(id, {kind, gen, raisedAt: this.now, retried: false, immediate: false, state: kind === "change" && this.hidden ? "held" : "queued"}); return; }
    entry.gen = gen;
    // OL-16: one ID, one entry, its first kind.
    // R-34a, OL-11, OL-15: a new event for a message whose read failed asks for it again, and the notice stays on until that read answers.
    if (entry.state === "failed") { entry.state = entry.kind === "change" && this.hidden ? "held" : "queued"; entry.raisedAt = this.now; entry.retried = true; }
    this.emit();
  }
  setHidden(hidden: boolean): void {
    this.hidden = hidden;
    for (const entry of this.entries.values()) {
      if (hidden && entry.kind === "change" && entry.state === "queued") entry.state = "held";
      else if (!hidden && entry.state === "held") entry.state = "queued";
    }
  }
  queuedCount(kind: "arrival" | "change", since: number): number {
    return [...this.entries.values()].filter(entry => entry.kind === kind && entry.gen > since && entry.state === "queued").length;
  }
  hasQueued(): boolean { return [...this.entries.values()].some(entry => entry.state === "queued"); }
  /** The earliest time a queued entry's collection time ends (OL-9 steps 3 and 4). */
  wakeAt(): number | undefined {
    const queued = [...this.entries.values()].filter(entry => entry.state === "queued");
    if (!queued.length) return undefined;
    return Math.min(...queued.map(entry => entry.raisedAt + (entry.kind === "arrival" ? ARRIVAL_DELAY : CHANGE_DELAY)));
  }

  /** OL-9 `decide(now)`: the one start decision. An event only arms the wake-up; every other trigger applies the steps in order. */
  decide(event = false): void {
    if (this.refreshesOut > 0 || this.readOut) return;
    if (event) { const wake = this.wakeAt(); if (wake !== undefined) this.armWake(wake); return; }
    // OL-10: an entry a Retry made due at once is read before a refresh the collected events would start.
    const immediate = [...this.entries.values()].some(entry => entry.state === "queued" && entry.immediate);
    if (!immediate && (this.queuedCount("arrival", this.refreshGen) > BURST_LIMIT || this.queuedCount("change", this.refreshGen) > BURST_LIMIT)) { this.pendingFinish.push(this.refreshBegin()); return; }
    const wake = this.wakeAt();
    if (wake === undefined) return;
    if (wake > this.now && !immediate) { this.armWake(wake); return; }
    const readable = [...this.entries.entries()].filter(([, entry]) => entry.kind === "arrival" || !this.hidden).sort(order);
    const queued = readable.filter(([, entry]) => entry.state === "queued").slice(0, READ_LIMIT);
    const failed = readable.filter(([, entry]) => entry.state === "failed").slice(0, READ_LIMIT - queued.length);
    const eligible = [...queued, ...failed].sort(order);
    for (const [, entry] of eligible) { entry.state = "reading"; entry.immediate = false; }
    this.readOut = eligible.map(([id]) => id);
    this.readGens = new Map(eligible.map(([id, entry]) => [id, entry.gen]));
    this.trace.push(`R:${this.readOut.join(",")}`);
    this.emit();
  }
  readGens = new Map<string, number>();
  /** Refreshes the decision started: they answer once the step's synchronous work is done. */
  pendingFinish: Refresh[] = [];
  flush(): void { while (this.pendingFinish.length) this.refreshFinish(this.pendingFinish.shift()!); }

  /** A read answered (`ok`) or failed: one publication. */
  answer(ok: boolean): void {
    const ids = this.readOut!;
    this.readOut = undefined;
    const live = ids.filter(id => this.entries.get(id)?.state === "reading");
    if (ok) {
      for (const id of live) {
        const entry = this.entries.get(id)!;
        if (entry.kind === "arrival") { if (!this.onB) this.shown.set(id, this.serverCount(id)); }
        else if (this.shown.has(id)) this.shown.set(id, this.serverCount(id));
      }
    } else if (live.some(id => this.entries.get(id)!.kind === "arrival")) this.arm("refetch");
    for (const id of ids) {
      const entry = this.entries.get(id);
      if (!entry || entry.state !== "reading") continue;
      if (entry.gen !== this.readGens.get(id)) entry.state = entry.kind === "change" && this.hidden ? "held" : "queued";
      else if (!ok) { entry.state = "failed"; entry.retried = false; entry.immediate = false; }
      else this.entries.delete(id);
    }
    this.decide();
    this.emit();
  }

  fetchedByRefresh(onB: boolean): string[] { return onB ? [bID] : this.serverIDs().slice(-WINDOW); }
  refreshBegin(): Refresh {
    this.disarm("refetch");
    this.refreshGen = this.clock; this.refreshesOut = 1; // OL-14: the newest refresh holds the gate; an earlier one is abandoned
    this.trace.push("S");
    return {token: ++this.latestRefresh, started: new Map([...this.entries].map(([id, entry]) => [id, entry.gen])), onB: this.onB};
  }
  refreshFinish(refresh: Refresh, reconnect = false): void {
    if (refresh.token === this.latestRefresh) {
      this.trace.push(refresh.onB ? "HB" : "H");
      const fetched = this.fetchedByRefresh(refresh.onB);
      if (refresh.onB) this.shown = new Map([[bID, this.serverCount(bID)]]);
      else for (const id of fetched) this.shown.set(id, this.serverCount(id));
      for (const id of fetched) { const entry = this.entries.get(id); if (entry && refresh.started.get(id) === entry.gen) this.entries.delete(id); }
      // R-34a: the answer of the refresh a reconnect starts asks again for every failed read.
      if (reconnect) for (const entry of this.entries.values()) if (entry.state === "failed") { entry.state = entry.kind === "change" && this.hidden ? "held" : "queued"; entry.raisedAt = this.now; entry.retried = true; }
      this.dropUnretained();
      this.emit();
    }
    if (refresh.token === this.latestRefresh) { this.refreshesOut = 0; if (this.entries.size > 0) this.decide(); }
    this.emit();
  }

  /** Selecting a channel empties the window (and drops the changes no view retains), then reads the channel's latest page. */
  select(toB: boolean): void {
    this.onB = toB;
    this.shown = new Map();
    this.dropUnretained(); // OL-18: the emptied window drops the owed changes in the same publication
    this.emit();
    this.trace.push(toB ? "HB" : "H");
    this.shown = toB ? new Map([[bID, this.serverCount(bID)]]) : new Map(this.fetchedByRefresh(false).map(id => [id, this.serverCount(id)]));
    this.emit();
  }

  /** Time passes: timers fire in order of their time, each at its own time. A refresh a timer starts is still out when the next timer fires, and answers afterwards. */
  tick(ms: number): void {
    const target = this.now + ms;
    const begun: Refresh[] = [];
    for (;;) {
      const next = this.timers.filter(timer => timer.at <= target).sort((a, b) => a.at - b.at || a.seq - b.seq)[0];
      if (!next) break;
      this.timers = this.timers.filter(timer => timer !== next);
      this.now = Math.max(this.now, next.at);
      if (next.kind === "refetch") begun.push(this.refreshBegin()); else this.decide();
    }
    this.now = target;
    for (const refresh of begun) this.refreshFinish(refresh);
  }
}

async function run(seed: number): Promise<void> {
  const next = random(seed);
  const pick = <T>(items: T[]): T => items[Math.floor(next() * items.length)];
  const room = new PathsRoom({[channelA]: range(1, initialRows), [channelB]: [message(500, channelB)]});
  // The fake clock: every timer the page sets is stamped with the time it is due.
  let now = 0;
  const stamped = new WeakMap<object, number>();
  const later = room.later.bind(room);
  room.later = (callback: () => void, delay: number) => { const handle = later(callback, delay); stamped.set(room.timers[handle], now + delay); return handle; };
  const controller = new RoomController(room);
  vi.spyOn(console, "warn").mockImplementation(() => undefined);
  const clockSpy = vi.spyOn(Date, "now").mockImplementation(() => now);
  await controller.start();
  room.emit("live.snapshot", {members: [], runtime: {state: "ready"}});
  await settle();
  while (controller.current().hasMore) await controller.loadOlder();
  const model = new Reference();
  const baseline = room.requests.length;

  type Held = {ids: string[]; settle: (ok: boolean) => void};
  const reads: Held[] = [];
  const server = (id: string) => {
    const count = model.serverCount(id);
    const channel = id.includes("chn_b") ? channelB : channelA;
    return message(Number(id.split("_").at(-1)), channel, count ? {reactions: {sequence: count, items: [{emoji: "👍", count, reacted_by_caller: false, member_ids: ["mem_other"], more_members: 0}], more_emoji: 0, next_cursor: null}} : {});
  };
  const republish = () => { const list = room.channels.get(channelA)!; for (const row of rows) list[row - 1] = server(rowID(row)); room.channels.get(channelB)![0] = server(bID); };
  room.extra.set("/api/v1/messages:batch-get", (path: string) => {
    const ids = decodeURIComponent(path.split("message_ids=")[1]).split(",");
    return new Promise((resolve, reject) => reads.push({ids, settle: ok => ok ? resolve({messages: ids.map(server), missing_message_ids: []}) : reject(new Error("503"))}));
  });
  room.extra.set("/sidebar-order", () => ({revision: 0, channels: [], members: []}));
  let snapshotHold = false;
  const heldSnapshots: Array<() => void> = [];
  const heldRefreshes: Refresh[] = [];
  room.extra.set("/api/v1/snapshot", () => {
    const snapshot = room.snapshot();
    if (!snapshotHold) return snapshot;
    snapshotHold = false;
    return new Promise(resolve => heldSnapshots.push(() => resolve(room.snapshot())));
  });

  const projectionOf = (view: RoomView) => JSON.stringify([view.outOfDate === true,
    view.messages.filter(item => interesting(item.id)).map((item): [string, number] => [item.id, item.reactions?.items[0]?.count ?? 0]).sort(byID)]);
  let views: string[] = [];
  let lastView = projectionOf(controller.current());
  let rawViews = 0;
  controller.subscribe(view => { rawViews++; const value = projectionOf(view); if (value !== lastView) { views.push(value); lastView = value; } });

  let sequence = 5000;
  const owed = () => (controller as unknown as {owed: {entriesOf(): Array<{id: string; kind: string; state: string}>}}).owed.entriesOf();
  const history: string[] = [];
  const tokens = () => room.requests.slice(baseline).flatMap((path): string[] => {
    if (path === "/api/v1/snapshot") return ["S"];
    if (path.startsWith("/api/v1/messages:batch-get")) return [`R:${decodeURIComponent(path.split("message_ids=")[1])}`];
    if (path.startsWith("/api/v1/messages?channel_id=chn_a&at_or_before")) return ["H"];
    if (path.startsWith("/api/v1/messages?channel_id=chn_b&at_or_before")) return ["HB"];
    return [];
  });
  /** Fires, in order of time, the timers whose time has come. */
  const advanceClock = (ms: number) => {
    const target = now + ms;
    for (;;) {
      const due = room.timers.filter(timer => !timer.cancelled && (stamped.get(timer) ?? Infinity) <= target).sort((a, b) => stamped.get(a)! - stamped.get(b)!)[0];
      if (!due) break;
      now = Math.max(now, stamped.get(due)!);
      due.cancelled = true; due.callback();
    }
    now = target;
  };

  /** The stream is lost and opens again: the notice follows the loss (OL-11); the reconnect's refresh is the caller's. */
  const reopen = async (): Promise<void> => {
    const count = room.timers.length;
    room.sources.at(-1)!.onerror?.(); model.lost = true; model.emit(); await settle();
    const retry = room.timers[count]; retry.cancelled = true; retry.callback(); await settle();
    room.sources.at(-1)!.onopen?.(); model.lost = false; model.emit();
  };

  const apply = async (action: string): Promise<void> => {
    switch (action) {
      case "change": {
        const row = pick(rows), id = rowID(row);
        model.version.set(id, model.serverCount(id) + 1); republish();
        if (model.shown.has(id)) { model.raise(id, "change"); model.decide(true); }
        room.durable(++sequence, "message.reactions.updated", "message", id);
        return;
      }
      case "changeB": {
        model.version.set(bID, model.serverCount(bID) + 1); republish();
        if (model.shown.has(bID)) { model.raise(bID, "change"); model.decide(true); }
        room.durable(++sequence, "message.reactions.updated", "message", bID);
        return;
      }
      case "flood": {
        if (model.arrived + 45 > 60) return;
        for (let count = 0; count < 45; count++) {
          const item = message(firstArrival + model.arrived++); room.channels.get(channelA)!.push(item);
          model.raise(item.id, "arrival"); model.decide(true);
          room.durable(++sequence, "message.accepted", "message", item.id);
        }
        return;
      }
      case "announce": {
        if (model.arrived >= arrivalCount) return;
        const item = message(firstArrival + model.arrived++); room.channels.get(channelA)!.push(item);
        model.raise(item.id, "arrival"); model.decide(true);
        room.durable(++sequence, "message.accepted", "message", item.id);
        return;
      }
      case "tick": {
        const ms = pick([10, 40, 50, 60, 100, 150]);
        advanceClock(ms); model.tick(ms);
        return;
      }
      case "answer": case "fail": {
        if (!reads.length) return;
        const read = reads.shift()!;
        expect(read.ids).toEqual(model.readOut);
        read.settle(action === "answer"); model.answer(action === "answer");
        return;
      }
      case "hide": if (visibility === "visible") { setVisibility("hidden"); model.setHidden(true); } return;
      case "show": if (visibility === "hidden") { setVisibility("visible"); model.setHidden(false); model.requeueFailed(); model.decide(); } return; // OL-15: BF-6 asks again for the failed reads
      case "refreshStart": if (model.refreshesOut === 0) { snapshotHold = true; void controller.refreshAfterActivation(); heldRefreshes.push(model.refreshBegin()); } return;
      case "refreshAnswer": if (heldSnapshots.length) { heldSnapshots.shift()!(); model.refreshFinish(heldRefreshes.shift()!); } return;
      case "retry": if (model.notice()) { await controller.refreshOutOfDate(); model.retry(); } return; // OL-10: Retry is a read, never a refresh
      case "reconnect": { // OL-14: a reconnect while a refresh is held abandons it
        await reopen();
        const refresh = model.refreshBegin(); await settle(40); model.refreshFinish(refresh, true);
        return;
      }
      case "reconnectTwice": { // OL-14: the first reconnect's snapshot is still held when the stream is lost and reopened again; it is abandoned
        snapshotHold = true;
        await reopen();
        heldRefreshes.push(model.refreshBegin()); await settle(40);
        await reopen();
        const refresh = model.refreshBegin(); await settle(40); model.refreshFinish(refresh, true);
        return;
      }
      case "toB": if (model.refreshesOut === 0 && !model.onB) { await controller.selectChannel(channelB); model.select(true); } return;
      case "toA": if (model.refreshesOut === 0 && model.onB) { await controller.selectChannel(channelA); model.select(false); } return;
    }
  };

  const actions = ["change", "change", "changeB", "announce", "announce", "flood", "tick", "tick", "tick", "answer", "answer", "fail", "hide", "show", "refreshStart", "refreshAnswer", "retry", "reconnect", "reconnectTwice", "toB", "toA"];
  const step = async (action: string) => {
    history.push(action);
    views = []; rawViews = 0; model.trace = []; model.pubs = []; model.lastPub = lastView;
    const traceBefore = tokens().length;
    await apply(action);
    await settle(40);
    model.flush();
    try {
      // The requests sent, in order.
      expect(tokens().slice(traceBefore)).toEqual(model.trace);
      // Whether a read may be out.
      expect(reads.length).toBe(model.readOut ? 1 : 0);
      // The owed entries.
      expect(owed().map(entry => [entry.id, entry.kind, entry.state])).toEqual([...model.entries].map(([id, entry]) => [id, entry.kind, entry.state]).sort((a, b) => String(a[0]).localeCompare(String(b[0]))));
      // BF-4: a ledger answer publishes once per changed state; a second update repeating the values shown fails.
      if ((action === "answer" || action === "fail") && !model.trace.includes("S")) expect(rawViews).toBeLessThanOrEqual(Math.max(1, views.length));
      // The states published, in order, and the one shown now.
      if (JSON.stringify(views) !== JSON.stringify(model.pubs)) throw new Error(`published ${JSON.stringify(views)} but the reference expects ${JSON.stringify(model.pubs)}`);
      expect(projectionOf(controller.current())).toBe(model.projection());
    } catch (error) {
      throw new Error(`after [${history.join(", ")}]: ${(error as Error).message}`, {cause: error});
    }
  };

  try {
    for (let index = 0; index < 24; index++) await step(pick(actions));
    // Drain: everything answers, the tab is shown, time passes; then the reference and the page are both quiet.
    for (let round = 0; round < 40; round++) {
      if (reads.length) { await step("answer"); continue; }
      if (heldSnapshots.length) { await step("refreshAnswer"); continue; }
      if (visibility === "hidden") { await step("show"); continue; }
      if (model.onB) { await step("toA"); continue; }
      if (model.timers.length || model.hasQueued()) { await step("tick"); continue; }
      if (model.notice()) { await step("retry"); continue; }
      break;
    }
    expect(owed()).toEqual([]);
    expect(model.entries.size).toBe(0);
    expect(controller.current().outOfDate === true).toBe(false);
    for (const row of rows) {
      const shown = controller.current().messages.find(item => item.id === rowID(row));
      if (shown) expect(shown.reactions?.items[0]?.count ?? 0).toBe(model.serverCount(rowID(row)));
    }
  } finally { controller.stop(); clockSpy.mockRestore(); }
}

it("through the real controller, 1,000 random sequences match the reference after every step and end with nothing owed", async () => {
  const total = Number(process.env.SEEDS ?? 1000);
  for (let seed = Number(process.env.SEED ?? 1); seed <= (process.env.SEED ? Number(process.env.SEED) : total); seed++) {
    try { await run(seed); } catch (error) { throw new Error(`seed ${seed}: ${(error as Error).message}`, {cause: error}); }
  }
}, 900000);
