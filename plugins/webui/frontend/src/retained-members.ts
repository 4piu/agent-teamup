import {t} from "./i18n";
import {HTTPError} from "./transport";
import type {Member, RoomSnapshot} from "./types";

type Read = {attempts: number; pending: boolean; done?: boolean; failedAt?: RoomSnapshot["live"]};

/** R-14: snapshots deliberately omit dismissed recipients. Keep authoritative
 * member-route answers for this page, with four reads in flight and one retry
 * only after the snapshot is authoritatively read again. */
export class RetainedMembers {
  private readonly answers = new Map<string, Member>();
  private readonly reads = new Map<string, Read>();
  private readonly listeners = new Set<() => void>();
  private readonly queue: string[] = [];
  private running = 0;

  constructor(private readonly load: (id: string) => Promise<Member>,
    private readonly snapshot: () => RoomSnapshot | undefined) {}

  get(id: string): Member | undefined { return this.answers.get(id); }
  /** True once a lookup for this member has answered or failed (W5-1); until then the page shows no ID for it. */
  finished(id: string): boolean {
    return this.answers.has(id) || this.reads.get(id)?.done === true;
  }
  subscribe(listener: () => void): () => void {
    this.listeners.add(listener);
    return () => { this.listeners.delete(listener); };
  }
  ensure(ids: string[]): void {
    const snapshot = this.snapshot();
    const known = new Set(snapshot?.members.map(member => member.id));
    for (const id of ids) {
      if (known.has(id) || this.reads.has(id)) continue;
      this.reads.set(id, {attempts: 0, pending: true});
      this.queue.push(id);
    }
    for (const [id, read] of this.reads) {
      if (known.has(id) || read.pending || read.attempts !== 1 || this.answers.has(id) || read.failedAt === snapshot?.live) continue;
      read.pending = true;
      this.queue.push(id);
    }
    this.pump();
  }
  private pump(): void {
    while (this.running < 4 && this.queue.length) {
      const id = this.queue.shift()!;
      const read = this.reads.get(id)!;
      // A queued recipient can reappear in an authoritative snapshot before
      // its request starts; that snapshot remains the winning source.
      if (this.snapshot()?.members.some(member => member.id === id)) {
        this.reads.delete(id);
        continue;
      }
      read.attempts++;
      this.running++;
      void this.request(id, read);
    }
  }
  private async request(id: string, read: Read): Promise<void> {
    try {
      this.answers.set(id, await this.load(id));
    } catch (error) {
      if (error instanceof HTTPError && error.status === 404) {
        // The contract explicitly defines a partial member stand-in for 404.
        this.answers.set(id, {id, display_name: t("retainedMembers.removed"), membership: "dismissed"} as Member);
      } else {
        console.error("Could not read retained member", error);
        // Local member/instruction projections spread the snapshot but keep its
        // original live document; only an authoritative GET replaces it.
        read.failedAt = this.snapshot()?.live;
      }
    } finally {
      read.pending = false;
      read.done = true;
      this.running--;
      for (const listener of this.listeners) listener();
      this.pump();
    }
  }
}
