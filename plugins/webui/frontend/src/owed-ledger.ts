/**
 * AT-469 OL-1 to OL-7: the one record of the message reads the page still owes, for announced arrivals and for changes to shown messages.
 * It does no reading: the controller sends the reads and tells the ledger what happened, and the ledger is the only place an owed ID lives.
 * Every call applies in the order it is made (one serialized state machine, AGENTS §9).
 */
export type OwedKind = "arrival" | "change";
export type OwedState = "queued" | "held" | "reading" | "failed";
/** `immediate`: a Retry made the entry due at once; the deadline holds until a read carries it (OL-10). `retried`: the entry was `failed` and has been queued again without an answer yet; the notice stays on for it (OL-11). */
export interface OwedEntry {id: string; kind: OwedKind; generation: number; state: OwedState; raisedAt: number; retried: boolean; immediate: boolean}
/** OL-17: event order is the time of the event that raised the entry, then its ID. */
const byEvent = (a: OwedEntry, b: OwedEntry): number => a.raisedAt - b.raisedAt || (a.id < b.id ? -1 : a.id > b.id ? 1 : 0);
/** How an answered read settled one ID: its message was found or is missing (`settled`), the read failed, or the answer was discarded (`released`, no notice). */
export type OwedOutcome = "settled" | "failed" | "released";

/** The most IDs one ledger read carries (OL-3, and the room's limit). */
export const owedReadLimit = 100;

export class OwedLedger {
  private readonly entries = new Map<string, OwedEntry>();
  /** The generation of each entry in the read that is out, as it was when the read was sent (OL-3); empty when none is out. */
  private sent = new Map<string, number>();
  private clock = 0;
  private hidden = false;

  /** OL-2: an announcement or a change raises the ID's generation, creating its entry `queued` (or `held` for a change while the tab is hidden). */
  raise(id: string, kind: OwedKind, now = 0): void {
    const entry = this.entries.get(id);
    const generation = ++this.clock;
    if (!entry) { this.entries.set(id, {id, kind, generation, raisedAt: now, state: kind === "change" && this.hidden ? "held" : "queued", retried: false, immediate: false}); return; }
    entry.generation = generation;
    // OL-16: one ID, one entry, its first kind: a later announcement or change raises it and never changes its kind.
    // R-34a: a new event for a message whose read failed asks for it again (OL-15: a change while hidden is held).
    if (entry.state === "failed") { entry.state = entry.kind === "change" && this.hidden ? "held" : "queued"; entry.raisedAt = now; entry.retried = true; }
  }

  /** OL-7: hiding holds the queued changes; showing queues every held entry. */
  setHidden(hidden: boolean): void {
    this.hidden = hidden;
    for (const entry of this.entries.values()) {
      if (hidden && entry.kind === "change" && entry.state === "queued") entry.state = "held";
      else if (!hidden && entry.state === "held") entry.state = "queued";
    }
  }

  /** OL-3: the entries the next read carries, up to the limit, in event order; undefined while a read is out or when nothing can be read. */
  startRead(): string[] | undefined {
    if (this.sent.size) return undefined;
    // OL-9 step 3: the queued entries first, in event order, up to the limit; failed entries take the room left. The request goes in event order.
    const readable = [...this.entries.values()].filter((entry) => (entry.kind === "arrival" || !this.hidden)).sort(byEvent);
    const queued = readable.filter((entry) => entry.state === "queued").slice(0, owedReadLimit);
    const failed = readable.filter((entry) => entry.state === "failed").slice(0, owedReadLimit - queued.length);
    const eligible = [...queued, ...failed].sort(byEvent);
    if (!eligible.length) return undefined;
    for (const entry of eligible) { this.sent.set(entry.id, entry.generation); entry.state = "reading"; entry.immediate = false; }
    return eligible.map((entry) => entry.id);
  }

  /** OL-4: the read that is out answered. An entry whose generation moved since sending goes back to `queued` whatever the outcome. */
  finishRead(outcome: (id: string) => OwedOutcome): void {
    const sent = this.sent;
    this.sent = new Map();
    for (const [id, generation] of sent) {
      const entry = this.entries.get(id);
      if (!entry || entry.state !== "reading") continue; // a refresh settled it meanwhile (OL-5)
      const result = outcome(id);
      if (entry.generation !== generation || result === "released") entry.state = entry.kind === "change" && this.hidden ? "held" : "queued";
      else if (result === "failed") { entry.state = "failed"; entry.retried = false; entry.immediate = false; }
      else this.entries.delete(id);
    }
  }

  /** The Retry on the notice: failed entries are asked for again with the next read. */
  requeueFailed(now: number, immediate = false): void {
    for (const entry of this.entries.values()) if (entry.state === "failed") {
      entry.state = entry.kind === "change" && this.hidden ? "held" : "queued";
      entry.raisedAt = now; entry.retried = true; entry.immediate = immediate;
    }
  }

  /** OL-5: a refresh records every entry's generation when it starts. */
  refreshStart(): ReadonlyMap<string, number> {
    return new Map([...this.entries.values()].map((entry) => [entry.id, entry.generation]));
  }

  /**
   * OL-5: when the refresh answers it removes each entry whose ID the refreshed window contains and whose generation hasn't moved since it
   * started. Every other entry stays. A read that was out still settles by `finishRead` if it answers afterwards.
   */
  refreshEnd(started: ReadonlyMap<string, number>, covered: ReadonlySet<string>): void {
    for (const entry of [...this.entries.values()]) {
      if (covered.has(entry.id) && started.get(entry.id) === entry.generation) {
        this.entries.delete(entry.id); // a read still out for it is accounted for when it answers (finishRead skips a missing entry)
      }
    }
  }

  /** A channel change: drops the owed changes of the rows `gone` names (rows no view retains any longer). Arrivals stay. */
  dropChanges(gone: (id: string) => boolean): void {
    for (const entry of [...this.entries.values()]) if (entry.kind === "change" && gone(entry.id)) this.entries.delete(entry.id);
  }

  /** OL-1: the notice shows while any entry is failed. */
  /** Whether any entry waits in `queued` (a change held while hidden isn't one). */
  /** The time of the event that raised the oldest queued entry of a kind (OL-9 step 3); undefined when none is queued. */
  oldestQueued(kind: OwedKind): number | undefined {
    let oldest: number | undefined;
    for (const entry of this.entries.values()) if (entry.kind === kind && entry.state === "queued" && (oldest === undefined || entry.raisedAt < oldest)) oldest = entry.raisedAt;
    return oldest;
  }
  /** The earliest time a queued entry's collection time ends (OL-9 steps 3 and 4); undefined when none is queued. */
  wakeAt(arrivalDelay: number, changeDelay: number): number | undefined {
    const arrival = this.oldestQueued("arrival"), change = this.oldestQueued("change");
    const at = Math.min(arrival === undefined ? Infinity : arrival + arrivalDelay, change === undefined ? Infinity : change + changeDelay);
    return at === Infinity ? undefined : at;
  }
  /** Whether a queued entry is due at once because a Retry asked for it (OL-10). */
  hasImmediate(): boolean { return [...this.entries.values()].some((entry) => entry.state === "queued" && entry.immediate); }
  hasQueued(): boolean { return [...this.entries.values()].some((entry) => entry.state === "queued"); }
  hasFailed(): boolean { return [...this.entries.values()].some((entry) => entry.state === "failed"); }
  /** OL-11: the notice follows an entry that is `failed`, or was and has been queued again without an answer. */
  noticeOn(): boolean { return [...this.entries.values()].some((entry) => entry.state === "failed" || entry.retried); }
  isHidden(): boolean { return this.hidden; }
  readOut(): boolean { return this.sent.size > 0; }
  size(): number { return this.entries.size; }
  get(id: string): OwedEntry | undefined { const entry = this.entries.get(id); return entry && {...entry}; }
  entriesOf(): OwedEntry[] { return [...this.entries.values()].map((entry) => ({...entry})).sort((a, b) => a.id.localeCompare(b.id)); }
  /** The ledger's current generation. */
  generationNow(): number { return this.clock; }
  /** The queued entries of one kind raised after `since` (the limit of 40 decides between a read and a refresh, BF-4). */
  queued(kind: OwedKind, since = 0): number {
    return [...this.entries.values()].filter((entry) => entry.kind === kind && entry.generation > since && entry.state === "queued").length;
  }
}
