// @vitest-environment jsdom
// AT-469 A-11 through the page's real controller: its scheduler (timers on a fake clock), its reads and its state publication.
// Random sequences of announce, change, read answer and failure, refresh start and answer, Retry, reconnect, channel switch, hide and show
// are applied to the controller and to a reference model written here. The bounds (50 ms and 100 ms collection times, a limit of 40, 100 IDs
// a read) are written in this file, not taken from production code. After every step the reference predicts the batch reads sent and their
// order, the owed entries, the published shown values (a read's answer is one publication) and the notice.
import {afterEach, expect, it, vi} from "vitest";
import {RoomController} from "./state";
import {channelA, channelB, message, PathsRoom, range, settle} from "./paths-fixture";
import type {RoomView} from "./types";

let visibility: "visible" | "hidden" = "visible";
Object.defineProperty(document, "visibilityState", {configurable: true, get: () => visibility});
const setVisibility = (state: "visible" | "hidden") => { visibility = state; document.dispatchEvent(new Event("visibilitychange")); };
afterEach(() => { visibility = "visible"; });

const ARRIVAL_DELAY = 50, CHANGE_DELAY = 100, BURST_LIMIT = 40, READ_LIMIT = 100, WINDOW = 100;
const rows = [3, 31, 129, 130];
const firstArrival = 131, arrivalCount = 6, initialRows = 130;
const rowID = (row: number) => message(row).id;

function random(seed: number): () => number {
  let state = seed >>> 0;
  return () => { state = (state * 1664525 + 1013904223) >>> 0; return state / 2 ** 32; };
}

type EntryState = "queued" | "held" | "reading" | "failed";
interface Entry {kind: "arrival" | "change"; gen: number; state: EntryState}
type Timer = {kind: "arrival" | "change" | "refetch"; delay: number; stream?: number};

/** The reference: what the page must do, written from OL-1 to OL-8, not from the controller's code. */
class Reference {
  entries = new Map<string, Entry>();
  clock = 0; refreshGen = 0; stream = 0; hidden = false;
  readOut?: {ids: string[]; gens: Map<string, number>; stream: number};
  refreshesOut = 0; heldStarted?: Map<string, number>;
  due = false; timers: Timer[] = [];
  sends: string[][] = []; refreshStarts = 0;
  version = new Map<string, number>(rows.map(row => [rowID(row), 0]));
  arrived = 0;
  shown = new Map<string, number>(); // id -> reaction count of the shown rows
  constructor() { for (let n = 1; n <= initialRows; n++) this.shown.set(rowID(n), 0); }
  serverCount(id: string): number { return this.version.get(id) ?? 0; }
  serverIDs(): string[] { return [...Array.from({length: initialRows}, (_, i) => rowID(i + 1)), ...Array.from({length: this.arrived}, (_, i) => rowID(firstArrival + i))]; }

  hasTimer(kind: Timer["kind"]): boolean { return this.timers.some(timer => timer.kind === kind); }
  arm(kind: "arrival" | "change" | "refetch"): void { if (!this.hasTimer(kind)) this.timers.push({kind, delay: kind === "change" ? CHANGE_DELAY : ARRIVAL_DELAY, stream: kind === "refetch" ? this.stream : undefined}); }
  disarm(kind: Timer["kind"]): void { this.timers = this.timers.filter(timer => timer.kind !== kind); }

  raise(id: string, kind: "arrival" | "change"): void {
    const entry = this.entries.get(id), gen = ++this.clock;
    if (!entry) { this.entries.set(id, {kind, gen, state: kind === "change" && this.hidden ? "held" : "queued"}); return; }
    entry.gen = gen;
    if (kind === "arrival" && entry.kind === "change") { entry.kind = "arrival"; if (entry.state === "held") entry.state = "queued"; }
  }
  setHidden(hidden: boolean): void {
    this.hidden = hidden;
    for (const entry of this.entries.values()) {
      if (hidden && entry.kind === "change" && entry.state === "queued") entry.state = "held";
      else if (!hidden && entry.state === "held") entry.state = "queued";
    }
  }
  queuedCount(kind: "arrival" | "change", since: number): number {
    return [...this.entries.values()].filter(entry => entry.kind === kind && entry.gen > since && (entry.state === "queued" || entry.state === "failed")).length;
  }
  hasQueued(): boolean { return [...this.entries.values()].some(entry => entry.state === "queued"); }
  armByKind(): void { this.arm([...this.entries.values()].some(entry => entry.kind === "arrival" && (entry.state === "queued" || entry.state === "failed")) ? "arrival" : "change"); }

  /** The one start decision. */
  decide(): void {
    if (this.refreshesOut > 0) return;
    if (this.queuedCount("arrival", this.refreshGen) > BURST_LIMIT) { this.refresh(); return; }
    if (!this.hidden && this.queuedCount("change", this.refreshGen) > BURST_LIMIT) { this.refresh(); return; }
    if (this.readOut) { this.due = this.hasQueued(); return; }
    const eligible = [...this.entries.entries()].filter(([, entry]) => (entry.state === "queued" || entry.state === "failed") && (entry.kind === "arrival" || !this.hidden))
      .sort((a, b) => a[1].gen - b[1].gen).slice(0, READ_LIMIT);
    if (!eligible.length) return;
    for (const [, entry] of eligible) entry.state = "reading";
    this.readOut = {ids: eligible.map(([id]) => id), gens: new Map(eligible.map(([id, entry]) => [id, entry.gen])), stream: this.stream};
    this.sends.push(this.readOut.ids);
  }

  /** A read answered (`ok`) or failed. */
  answer(ok: boolean): void {
    const read = this.readOut!;
    this.readOut = undefined;
    const sameStream = read.stream === this.stream;
    const live = sameStream ? read.ids.filter(id => this.entries.get(id)?.state === "reading") : [];
    if (sameStream && ok) {
      for (const id of live) {
        const entry = this.entries.get(id)!;
        if (entry.kind === "arrival") this.shown.set(id, this.serverCount(id));
        else if (this.shown.has(id)) this.shown.set(id, this.serverCount(id));
      }
    }
    if (sameStream && !ok && live.some(id => this.entries.get(id)!.kind === "arrival")) this.arm("refetch");
    for (const id of read.ids) {
      const entry = this.entries.get(id);
      if (!entry || entry.state !== "reading") continue;
      const moved = entry.gen !== read.gens.get(id);
      if (!sameStream || moved) entry.state = entry.kind === "change" && this.hidden ? "held" : "queued";
      else if (!ok) entry.state = "failed";
      else this.entries.delete(id);
    }
    if (this.due) { this.due = false; this.decide(); return; }
    if (this.hasQueued()) this.armByKind();
  }

  fetchedByRefresh(): string[] { return this.serverIDs().slice(-WINDOW); }
  latestRefresh = 0;
  /** A refresh starts: the newest one is the only one whose answer applies (an older one still out is stale). */
  refreshBegin(): {token: number; started: Map<string, number>} {
    this.refreshStarts++;
    this.disarm("change"); this.disarm("refetch");
    this.refreshGen = this.clock; this.refreshesOut++;
    return {token: ++this.latestRefresh, started: new Map([...this.entries].map(([id, entry]) => [id, entry.gen]))};
  }
  refreshFinish(refresh: {token: number; started: Map<string, number>}): void {
    if (refresh.token === this.latestRefresh) {
      const fetched = this.fetchedByRefresh();
      for (const id of fetched) this.shown.set(id, this.serverCount(id));
      for (const id of fetched) { const entry = this.entries.get(id); if (entry && refresh.started.get(id) === entry.gen) this.entries.delete(id); }
    }
    this.refreshesOut--;
    if (this.entries.size > 0) this.armByKind();
  }
  refresh(): void { this.refreshFinish(this.refreshBegin()); }

  retainedAll(): Set<string> { return new Set(this.shown.keys()); }
  /** Switching channel leaves the window empty, drops the changes no view retains, and reads the latest page of the channel on return. */
  switchAndBack(): void {
    for (const [id, entry] of [...this.entries]) if (entry.kind === "change") this.entries.delete(id);
    this.shown = new Map(this.fetchedByRefresh().map(id => [id, this.serverCount(id)]));
  }
  notice(): boolean { return [...this.entries.values()].some(entry => entry.state === "failed"); }
  /** Timers fire one after another within one instant: a refresh a timer starts is still out when the next timer fires, and answers afterwards. */
  advance(limit: number): void {
    const begun: Array<ReturnType<Reference["refreshBegin"]>> = [];
    for (const timer of [...this.timers]) {
      if (timer.delay > limit || !this.timers.includes(timer)) continue;
      this.timers = this.timers.filter(item => item !== timer);
      if (timer.kind === "refetch") { if (timer.stream === this.stream) begun.push(this.refreshBegin()); } else this.decide();
    }
    for (const refresh of begun) this.refreshFinish(refresh);
  }
}

async function run(seed: number): Promise<void> {
  const next = random(seed);
  const pick = <T>(items: T[]): T => items[Math.floor(next() * items.length)];
  const room = new PathsRoom({[channelA]: range(1, initialRows), [channelB]: [message(500, channelB)]});
  const controller = new RoomController(room);
  vi.spyOn(console, "warn").mockImplementation(() => undefined);
  await controller.start();
  room.emit("live.snapshot", {members: [], runtime: {state: "ready"}});
  await settle();
  while (controller.current().hasMore) await controller.loadOlder();
  const model = new Reference();

  type Held = {ids: string[]; settle: (ok: boolean) => void};
  const reads: Held[] = [];
  const server = (id: string) => {
    const row = Number(id.split("_").at(-1));
    return message(row, channelA, model.serverCount(id) ? {reactions: {sequence: model.serverCount(id), items: [{emoji: "👍", count: model.serverCount(id), reacted_by_caller: false, member_ids: ["mem_other"], more_members: 0}], more_emoji: 0, next_cursor: null}} : {});
  };
  const republish = () => { const list = room.channels.get(channelA)!; for (const row of rows) list[row - 1] = server(rowID(row)); };
  room.extra.set("/api/v1/messages:batch-get", (path: string) => {
    const ids = decodeURIComponent(path.split("message_ids=")[1]).split(",");
    return new Promise((resolve, reject) => reads.push({ids, settle: ok => ok ? resolve({messages: ids.map(server), missing_message_ids: []}) : reject(new Error("503"))}));
  });
  room.extra.set("/sidebar-order", () => ({revision: 0, channels: [], members: []}));
  let snapshotHold = false;
  const heldSnapshots: Array<() => void> = [];
  const heldRefreshes: Array<ReturnType<Reference["refreshBegin"]>> = [];
  room.extra.set("/api/v1/snapshot", () => {
    const snapshot = room.snapshot();
    if (!snapshotHold) return snapshot;
    snapshotHold = false;
    return new Promise(resolve => heldSnapshots.push(() => resolve(room.snapshot())));
  });

  const views: string[] = [];
  const tuple = (view: RoomView) => JSON.stringify([view.outOfDate === true,
    view.messages.filter(item => rows.some(row => rowID(row) === item.id) || Number(item.id.split("_").at(-1)) >= firstArrival)
      .map(item => [item.id, item.reactions?.items[0]?.count ?? 0])]);
  controller.subscribe(view => { const value = tuple(view); if (views.at(-1) !== value) views.push(value); });
  const expectedTuple = () => JSON.stringify([model.notice(),
    [...model.shown].filter(([id]) => rows.some(row => rowID(row) === id) || Number(id.split("_").at(-1)) >= firstArrival)
      .sort((a, b) => a[0].localeCompare(b[0], undefined, {numeric: true})).map(([id, count]) => [id, count])]);
  const sortedActual = () => { const view = controller.current(); return JSON.stringify([view.outOfDate === true,
    view.messages.filter(item => rows.some(row => rowID(row) === item.id) || Number(item.id.split("_").at(-1)) >= firstArrival)
      .map(item => [item.id, item.reactions?.items[0]?.count ?? 0]).sort((a, b) => String(a[0]).localeCompare(String(b[0]), undefined, {numeric: true}))]); };

  let sequence = 5000;
  const owed = () => (controller as unknown as {owed: {entriesOf(): Array<{id: string; kind: string; state: string}>}}).owed.entriesOf();
  const fire = (limit: number) => {
    const waiting = room.timers.filter(timer => !timer.cancelled && timer.delay <= limit);
    for (const timer of waiting) if (!timer.cancelled) { timer.cancelled = true; timer.callback(); }
  };
  const history: string[] = [];
  let sentSeen = 0;

  const apply = async (action: string): Promise<boolean> => {
    // Returns whether the action is one answer to a read (its publication must be a single update).
    switch (action) {
      case "change": {
        const row = pick(rows), id = rowID(row);
        model.version.set(id, model.serverCount(id) + 1); republish();
        if (model.shown.has(id)) model.raise(id, "change"), model.arm("change");
        room.durable(++sequence, "message.reactions.updated", "message", id);
        return false;
      }
      case "announce": {
        if (model.arrived >= arrivalCount) return false;
        const item = message(firstArrival + model.arrived++); room.channels.get(channelA)!.push(item);
        model.raise(item.id, "arrival"); model.arm("arrival");
        room.durable(++sequence, "message.accepted", "message", item.id);
        return false;
      }
      case "fire50": fire(ARRIVAL_DELAY); model.advance(ARRIVAL_DELAY); return false;
      case "fire100": fire(CHANGE_DELAY); model.advance(CHANGE_DELAY); return false;
      case "answer": case "fail": {
        if (!reads.length) return false;
        const read = reads.shift()!;
        expect(read.ids).toEqual(model.readOut!.ids);
        read.settle(action === "answer"); model.answer(action === "answer");
        return true;
      }
      case "hide": if (visibility === "visible") { setVisibility("hidden"); model.setHidden(true); } return false;
      case "show": if (visibility === "hidden") { setVisibility("visible"); model.setHidden(false); if (model.entries.size) model.arm("change"); } return false;
      case "refreshStart": if (model.refreshesOut === 0) { snapshotHold = true; void controller.refreshAfterActivation(); heldRefreshes.push(model.refreshBegin()); } return false;
      case "refreshAnswer": if (heldSnapshots.length) { heldSnapshots.shift()!(); model.refreshFinish(heldRefreshes.shift()!); } return false;
      case "retry": if (model.refreshesOut === 0 && model.notice()) {
        for (const entry of model.entries.values()) if (entry.state === "failed") entry.state = entry.kind === "change" && model.hidden ? "held" : "queued";
        await controller.refreshOutOfDate(); model.refresh();
      } return false;
      case "reconnect": if (model.refreshesOut === 0) {
        const count = room.timers.length;
        room.sources.at(-1)!.onerror?.(); await settle();
        const retry = room.timers[count]; retry.cancelled = true; retry.callback(); await settle();
        room.sources.at(-1)!.onopen?.();
        model.refresh();
      } return false;
      case "switch": if (model.refreshesOut === 0) {
        await controller.selectChannel(channelB); await controller.selectChannel(channelA);
        model.switchAndBack();
      } return false;
    }
    return false;
  };

  const actions = ["change", "change", "change", "announce", "announce", "fire50", "fire100", "answer", "answer", "fail", "hide", "show", "refreshStart", "refreshAnswer", "retry", "reconnect", "switch"];
  const step = async (action: string) => {
    history.push(action);
    const before = views.length;
    const answered = await apply(action);
    await settle(40);
    try {
      // The batch reads sent, in order.
      const sent = model.sends.slice(sentSeen);
      const requests = room.requests.filter(path => /^\/api\/v1\/messages:batch-get\?message_ids=/.test(path)).map(path => decodeURIComponent(path.split("message_ids=")[1]).split(","));
      expect(requests.slice(sentSeen)).toEqual(sent);
      sentSeen = model.sends.length;
      // Whether a read or a refresh may be out.
      expect(reads.length).toBe(model.readOut ? 1 : 0);
      // The owed entries and the notice.
      expect(owed().map(entry => [entry.id, entry.kind, entry.state])).toEqual([...model.entries].map(([id, entry]) => [id, entry.kind, entry.state]).sort((a, b) => String(a[0]).localeCompare(String(b[0]))));
      // The published shown values: one update for a read's answer, and the final one equals the reference.
      if (sortedActual() !== expectedTuple()) throw new Error(`shown values differ: page ${sortedActual()} reference ${expectedTuple()}`);
      if (answered && views.length - before > 1) throw new Error(`an answer published ${views.length - before} different states: ${views.slice(before).join(" then ")}`);
    } catch (error) {
      throw new Error(`after [${history.join(", ")}]: ${(error as Error).message}`, {cause: error});
    }
  };

  try {
    for (let index = 0; index < 22; index++) await step(pick(actions));
    // Drain: everything answers, the tab is shown, time passes; then the reference and the page are both quiet.
    for (let round = 0; round < 30; round++) {
      if (reads.length) { await step("answer"); continue; }
      if (heldSnapshots.length) { await step("refreshAnswer"); continue; }
      if (visibility === "hidden") { await step("show"); continue; }
      if (model.timers.length || model.hasQueued()) { await step("fire100"); continue; }
      if (model.notice()) { await step("retry"); continue; }
      break;
    }
    // Entries that remain failed after a Retry are read by the next read; one more pass settles them.
    for (let round = 0; round < 6 && (model.entries.size || reads.length); round++) { if (reads.length) await step("answer"); else await step("fire100"); }
    expect(owed()).toEqual([]);
    expect(model.entries.size).toBe(0);
    expect(controller.current().outOfDate === true).toBe(false);
    for (const row of rows) {
      const shown = controller.current().messages.find(item => item.id === rowID(row));
      if (shown) expect(shown.reactions?.items[0]?.count ?? 0).toBe(model.serverCount(rowID(row)));
    }
  } finally { controller.stop(); }
}

it("through the real controller, 1,000 random sequences match the reference after every step and end with nothing owed", async () => {
  const total = Number(process.env.SEEDS ?? 1000);
  for (let seed = Number(process.env.SEED ?? 1); seed <= (process.env.SEED ? Number(process.env.SEED) : total); seed++) {
    try { await run(seed); } catch (error) { throw new Error(`seed ${seed}: ${(error as Error).message}`, {cause: error}); }
  }
}, 900000);
