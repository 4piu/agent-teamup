import {failureShown} from "./failure";
import {HTTPError, type RoomTransport} from "./transport";
import type {Message} from "./types";
import type {Text} from "./words";

type PendingBookmark = {confirmed: boolean; desired: boolean};
export type BookmarkFailure = {id: string; action: "add" | "remove" | "unavailable"; reason: Text};

export const bookmarkPath = (memberID: string) => `/api/v1/members/${encodeURIComponent(memberID)}/bookmarks`;

/** The pending press belongs to the room, so leaving a row cannot interrupt it. */
export class BookmarkMutations {
  private readonly pending = new Map<string, PendingBookmark>();
  private readonly listeners = new Set<() => void>();
  private version = 0;
  private confirmedWrites = 0;
  private readonly failures = new Map<string, BookmarkFailure>();

  constructor(private readonly transport: RoomTransport, private readonly confirm: (id: string, bookmarked: boolean) => void) {}

  subscribe = (listener: () => void) => {
    this.listeners.add(listener);
    return () => { this.listeners.delete(listener); };
  };
  revision = () => this.version;
  confirmedRevision = () => this.confirmedWrites;
  failureFor = (id: string) => this.failures.get(id);
  desired = (id: string) => this.pending.get(id)?.desired;

  private notify() {
    this.version++;
    for (const listener of this.listeners) listener();
  }

  async toggle(memberID: string, message: Pick<Message, "id" | "bookmarked">) {
    const id = message.id;
    this.failures.delete(id);
    const running = this.pending.get(id);
    if (running) {
      running.desired = !running.desired;
      this.notify();
      return;
    }
    const confirmed = message.bookmarked === true;
    const pending = {confirmed, desired: !confirmed};
    this.pending.set(id, pending);
    this.notify();

    try {
      while (pending.desired !== pending.confirmed) {
        const adding = pending.desired;
        try {
          await this.transport.fetchJSON(`${bookmarkPath(memberID)}/${encodeURIComponent(id)}`, {method: adding ? "PUT" : "DELETE"});
          pending.confirmed = adding;
          this.confirmedWrites++;
          this.confirm(id, adding);
        } catch (error) {
          this.failures.set(id, {id, action: error instanceof HTTPError && error.status === 404 ? "unavailable" : adding ? "add" : "remove",
            reason: failureShown(error)});
          break;
        }
      }
    } finally {
      this.pending.delete(id);
      this.notify();
    }
  }
}
