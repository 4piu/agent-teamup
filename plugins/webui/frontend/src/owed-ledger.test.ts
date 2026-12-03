// AT-469 A-11: the owed ledger against a reference model, over random sequences of events, answers, failures, Retry, refreshes and hide/show.
import {describe, expect, it} from "vitest";
import {OwedLedger, owedReadLimit, type OwedKind, type OwedOutcome, type OwedState} from "./owed-ledger";

// ---- The reference model: the rules OL-1 to OL-7 written as plainly as possible, sharing nothing with the ledger. ----
interface ModelEntry {kind: OwedKind; generation: number; state: OwedState; raisedAt: number; retried: boolean}
class Model {
  entries: Record<string, ModelEntry> = {};
  out: Record<string, number> | undefined;
  clock = 0;
  hidden = false;
  event(id: string, kind: OwedKind, now: number) {
    const generation = ++this.clock, entry = this.entries[id];
    if (!entry) { this.entries[id] = {kind, generation, raisedAt: now, retried: false, state: kind === "change" && this.hidden ? "held" : "queued"}; return; }
    entry.generation = generation;
    // A new event for a message whose read failed asks for it again (R-34a, OL-15, OL-16, OL-17).
    if (entry.state === "failed") { entry.state = entry.kind === "change" && this.hidden ? "held" : "queued"; entry.raisedAt = now; entry.retried = true; }
  }
  hide() { this.hidden = true; for (const entry of Object.values(this.entries)) if (entry.kind === "change" && entry.state === "queued") entry.state = "held"; }
  show() { this.hidden = false; for (const entry of Object.values(this.entries)) if (entry.state === "held") entry.state = "queued"; }
  /** OL-17: the time of the event, then the ID. */
  order(x: string, y: string): number { return this.entries[x].raisedAt - this.entries[y].raisedAt || (x < y ? -1 : 1); }
  send(): string[] | undefined {
    if (this.out) return undefined;
    const readable = Object.keys(this.entries).filter((id) => this.entries[id].kind === "arrival" || !this.hidden)
      .sort((x, y) => this.order(x, y));
    const queued = readable.filter((id) => this.entries[id].state === "queued").slice(0, owedReadLimit);
    const failed = readable.filter((id) => this.entries[id].state === "failed").slice(0, owedReadLimit - queued.length);
    const ids = [...queued, ...failed].sort((x, y) => this.order(x, y));
    if (!ids.length) return undefined;
    this.out = {};
    for (const id of ids) { this.out[id] = this.entries[id].generation; this.entries[id].state = "reading"; }
    return ids;
  }
  answer(outcome: (id: string) => OwedOutcome) {
    const out = this.out!; this.out = undefined;
    for (const id of Object.keys(out)) {
      const entry = this.entries[id];
      if (!entry || entry.state !== "reading") continue;
      const result = outcome(id);
      if (entry.generation !== out[id] || result === "released") entry.state = entry.kind === "change" && this.hidden ? "held" : "queued";
      else if (result === "failed") { entry.state = "failed"; entry.retried = false; }
      else delete this.entries[id];
    }
  }
  retry(now: number) { for (const entry of Object.values(this.entries)) if (entry.state === "failed") { entry.state = entry.kind === "change" && this.hidden ? "held" : "queued"; entry.raisedAt = now; entry.retried = true; } }
  refreshStart() { return Object.fromEntries(Object.entries(this.entries).map(([id, entry]) => [id, entry.generation])); }
  refreshEnd(started: Record<string, number>, covered: string[]) {
    for (const id of Object.keys(this.entries)) if (covered.includes(id) && started[id] === this.entries[id].generation) delete this.entries[id];
  }
  notice() { return Object.values(this.entries).some((entry) => entry.state === "failed" || entry.retried); }
  list() { return Object.entries(this.entries).map(([id, {kind, generation, state, raisedAt}]) => ({id, kind, generation, state, raisedAt})).sort((a, b) => a.id.localeCompare(b.id)); }
}

// ---- A tiny world around both: the server's latest version of each message, and what the page shows. ----
const ids = ["a", "b", "c", "d", "e"];
function random(seed: number) { let state = seed >>> 0; return () => { state = (state * 1664525 + 1013904223) >>> 0; return state / 2 ** 32; }; }

describe("the owed ledger agrees with the reference model (A-11)", () => {
  it("over 1,000 random sequences, and ends with nothing owed, the page equal to the server, the notice off and no held entry read", () => {
    for (let seed = 1; seed <= 1000; seed++) {
      const next = random(seed), pick = <T,>(list: readonly T[]): T => list[Math.floor(next() * list.length)];
      const ledger = new OwedLedger(), model = new Model();
      const server: Record<string, number> = {}, page: Record<string, number> = {};
      let refresh: {ledger: ReadonlyMap<string, number>; model: Record<string, number>; covered: string[]} | undefined;
      let readIDs: string[] | undefined, readAt: Record<string, number> = {};
      const log: string[] = [];
      const same = () => {
        expect(ledger.entriesOf().map(({id, kind, generation, state, raisedAt}) => ({id, kind, generation, state, raisedAt})), `seed ${seed}: ${log.join(" ")}`).toEqual(model.list());
        expect(ledger.noticeOn(), `seed ${seed}: ${log.join(" ")}`).toBe(model.notice());
      };
      const startRead = () => {
        const heldBefore = new Set(model.list().filter((entry) => entry.state === "held").map((entry) => entry.id));
        const sent = ledger.startRead(), expected = model.send();
        expect(sent, `seed ${seed}: ${log.join(" ")}`).toEqual(expected);
        if (sent) { for (const id of sent) expect(heldBefore.has(id), `seed ${seed}: a held entry ${id} was read`).toBe(false); readIDs = sent; readAt = Object.fromEntries(sent.map((id) => [id, server[id] ?? 0])); }
      };
      const answerRead = (mode: "ok" | "fail" | "release") => {
        const outcome = (id: string): OwedOutcome => mode === "fail" ? "failed" : mode === "release" ? "released" : "settled";
        if (mode === "ok") for (const id of readIDs!) if (server[id] !== undefined) page[id] = Math.max(page[id] ?? 0, readAt[id]);
        ledger.finishRead(outcome); model.answer(outcome); readIDs = undefined;
      };
      const steps = 20 + Math.floor(next() * 40);
      for (let step = 0; step < steps; step++) {
        const action = pick(["announce", "change", "start", "ok", "fail", "release", "retry", "refreshStart", "refreshEnd", "hide", "show"] as const);
        const id = pick(ids);
        log.push(`${action}${["announce", "change"].includes(action) ? `:${id}` : ""}`);
        if (action === "announce" || action === "change") {
          const kind: OwedKind = action === "announce" ? "arrival" : "change";
          server[id] = (server[id] ?? 0) + 1;
          ledger.raise(id, kind, Math.floor(step / 2)); model.event(id, kind, Math.floor(step / 2));
        } else if (action === "start") startRead();
        else if (action === "retry") { ledger.requeueFailed(Math.floor(step / 2)); model.retry(Math.floor(step / 2)); }
        else if (action === "hide") { ledger.setHidden(true); model.hide(); }
        else if (action === "show") { ledger.setHidden(false); model.show(); }
        else if (action === "refreshStart" && !refresh) {
          const covered = ids.filter(() => next() < 0.6);
          refresh = {ledger: ledger.refreshStart(), model: model.refreshStart(), covered};
        } else if (action === "refreshEnd" && refresh) {
          for (const covered of refresh.covered) if (server[covered] !== undefined) page[covered] = Math.max(page[covered] ?? 0, server[covered]); // the refresh read the latest it saw
          // The refresh read what the server had when it started; entries raised since keep their generation and stay.
          ledger.refreshEnd(refresh.ledger, new Set(refresh.covered)); model.refreshEnd(refresh.model, refresh.covered); refresh = undefined;
        } else if (readIDs && (action === "ok" || action === "fail" || action === "release")) answerRead(action);
        same();
      }
      // Drain: every read and refresh answers, the tab is shown, and reads go until nothing is owed.
      if (refresh) { ledger.refreshEnd(refresh.ledger, new Set()); model.refreshEnd(refresh.model, []); refresh = undefined; }
      if (readIDs) answerRead("ok");
      ledger.setHidden(false); model.show(); ledger.requeueFailed(99); model.retry(99); same();
      for (let guard = 0; guard < 100; guard++) {
        startRead();
        if (!readIDs) break;
        answerRead("ok"); same();
      }
      expect(ledger.size(), `seed ${seed}: ${log.join(" ")}`).toBe(0);
      expect(ledger.noticeOn()).toBe(false);
      for (const id of ids) if (server[id] !== undefined) expect(page[id], `seed ${seed}: ${log.join(" ")} (page ${id})`).toBe(server[id]);
    }
  });
});

describe("the closing rules on the ledger", () => {
  it("OL-16: one ID keeps its first kind (a change for an owed arrival that failed leaves it an arrival, queued even while hidden; an announcement leaves a change a change); OL-17 orders by time, then ID", () => {
    const ledger = new OwedLedger();
    ledger.raise("b", "arrival", 5); ledger.raise("a", "arrival", 5); ledger.raise("c", "arrival", 1);
    ledger.setHidden(true);
    expect(ledger.startRead()).toEqual(["c", "a", "b"]);
    ledger.finishRead(() => "failed");
    ledger.raise("b", "change", 9);
    expect(ledger.get("b")).toMatchObject({kind: "arrival", state: "queued", raisedAt: 9, retried: true});
    expect(ledger.noticeOn()).toBe(true);
  });
  it("OL-16: an announcement for an ID first held as a change leaves it a held change", () => {
    const ledger = new OwedLedger();
    ledger.setHidden(true);
    ledger.raise("id", "change", 1); ledger.raise("id", "arrival", 2);
    expect(ledger.get("id")).toMatchObject({kind: "change", state: "held", raisedAt: 1});
    expect(ledger.startRead()).toBeUndefined();
  });

  it("OL-10: a Retry's deadline holds until a read carries the entry", () => {
    const ledger = new OwedLedger();
    ledger.raise("a", "arrival", 1);
    ledger.startRead(); ledger.finishRead(() => "failed");
    ledger.requeueFailed(5, true);
    expect(ledger.hasImmediate()).toBe(true);
    ledger.startRead();
    expect(ledger.hasImmediate()).toBe(false);
  });
});
