import type {Channel, ConnectionState, LiveMember, LiveSnapshot, Message, MessagePage, RoomSnapshot, RoomView} from "./types";

const historyPageSize = 40;
const reconnectMaximumMilliseconds = 10_000;

export interface BrowserSession {
  csrfToken: string;
}

export interface EventSourceLike {
  close(): void;
  addEventListener(type: string, listener: (event: MessageEvent<string>) => void): void;
  onopen: (() => void) | null;
  onerror: (() => void) | null;
  onmessage: (() => void) | null;
}

export interface RoomTransport {
  fetchJSON<T>(path: string, init?: RequestInit): Promise<T>;
  events(path: string): EventSourceLike;
  later(callback: () => void, milliseconds: number): number;
  cancelLater(handle: number): void;
}

export function createBrowserTransport(session: BrowserSession): RoomTransport {
  return {
    async fetchJSON<T>(path: string, init?: RequestInit): Promise<T> {
      const method = (init?.method ?? "GET").toUpperCase();
      const headers = new Headers(init?.headers);
      if (method !== "GET" && method !== "HEAD") {
        headers.set("X-Teamup-CSRF", session.csrfToken);
      }
      const response = await fetch(path, {...init, method, headers, credentials: "same-origin"});
      if (!response.ok) {
        throw new Error(`Teamup request failed (${response.status})`);
      }
      return await response.json() as T;
    },
    events(path: string): EventSourceLike {
      return new EventSource(path) as EventSourceLike;
    },
    later(callback, milliseconds) {
      return window.setTimeout(callback, milliseconds);
    },
    cancelLater(handle) {
      window.clearTimeout(handle);
    }
  };
}

export async function establishBrowserSession(): Promise<BrowserSession> {
  const secret = window.location.hash.slice(1);
  window.history.replaceState(null, "", window.location.pathname);
  const response = secret
    ? await fetch("/bootstrap", {
        method: "POST",
        credentials: "same-origin",
        headers: {"Content-Type": "application/json"},
        body: JSON.stringify({secret})
      })
    : await fetch("/browser-session", {credentials: "same-origin"});
  if (!response.ok) {
    throw new Error(secret
      ? "The launch link is invalid or already used."
      : "This tab is not connected to an active Teamup launch.");
  }
  const document = await response.json() as {csrf_token?: unknown};
  if (typeof document.csrf_token !== "string" || document.csrf_token.length === 0) {
    throw new Error("The browser session response is invalid.");
  }
  return {csrfToken: document.csrf_token};
}

function activeChannels(snapshot: RoomSnapshot): Channel[] {
  return snapshot.channels.filter((channel) => channel.status !== "archived" && !channel.archived_at);
}

export function initialChannel(snapshot: RoomSnapshot, prior?: string): string | undefined {
  const channels = activeChannels(snapshot);
  if (prior && channels.some((channel) => channel.id === prior)) return prior;
  return channels.find((channel) => channel.global)?.id ?? channels[0]?.id;
}

export function replaceLiveMember(live: LiveSnapshot, member: LiveMember): LiveSnapshot {
  return {
    ...live,
    members: [...live.members.filter((current) => current.member_id !== member.member_id), member]
  };
}

function validLiveSnapshot(value: LiveSnapshot): boolean {
  return typeof value === "object" && value !== null && Array.isArray(value.members) &&
    typeof value.runtime === "object" && value.runtime !== null && typeof value.runtime.state === "string";
}

function validLiveMember(value: LiveMember): boolean {
  return typeof value === "object" && value !== null && typeof value.member_id === "string" &&
    value.member_id.length > 0 && typeof value.online === "boolean";
}

function mergeMessages(current: Message[], older: Message[]): Message[] {
  const byID = new Map<string, Message>();
  for (const message of [...older, ...current]) byID.set(message.id, message);
  return [...byID.values()].sort((left, right) => left.accepted_sequence - right.accepted_sequence);
}

function parseEvent<T>(event: MessageEvent<string>): T {
  return JSON.parse(event.data) as T;
}

export class RoomController {
  private state: RoomView = {connection: "connecting", messages: [], hasMore: false, loadingOlder: false};
  private readonly listeners = new Set<(state: RoomView) => void>();
  private source?: EventSourceLike;
  private generation = 0;
  private durableCursor = 0;
  private stopped = false;
  private retry = 0;
  private retryTimer?: number;
  private refetchTimer?: number;
  private channelRequest = 0;

  constructor(private readonly transport: RoomTransport) {}

  subscribe(listener: (state: RoomView) => void): () => void {
    this.listeners.add(listener);
    listener(this.state);
    return () => this.listeners.delete(listener);
  }

  current(): RoomView { return this.state; }

  async start(): Promise<void> {
    await this.resynchronize("connecting");
  }

  stop(): void {
    this.stopped = true;
    this.generation++;
    this.source?.close();
    if (this.retryTimer !== undefined) this.transport.cancelLater(this.retryTimer);
    if (this.refetchTimer !== undefined) this.transport.cancelLater(this.refetchTimer);
  }

  async selectChannel(channelID: string): Promise<void> {
    if (!this.state.snapshot || this.state.selectedChannelID === channelID) return;
    if (!activeChannels(this.state.snapshot).some((channel) => channel.id === channelID)) return;
    const request = ++this.channelRequest;
    this.patch({selectedChannelID: channelID, messages: [], hasMore: false, olderCursor: undefined, loadingOlder: true, error: undefined});
    try {
      const page = await this.fetchHistory(channelID, this.state.snapshot.through_sequence);
      if (request !== this.channelRequest || this.stopped) return;
      this.patch(historyState(page));
    } catch (error) {
      if (request !== this.channelRequest || this.stopped) return;
      this.patch({loadingOlder: false, error: describeError(error)});
    }
  }

  async loadOlder(): Promise<void> {
    const {selectedChannelID, olderCursor, loadingOlder, hasMore} = this.state;
    if (!selectedChannelID || olderCursor === undefined || loadingOlder || !hasMore) return;
    const request = this.channelRequest;
    this.patch({loadingOlder: true});
    try {
      const page = await this.fetchHistory(selectedChannelID, olderCursor);
      if (request !== this.channelRequest || this.state.selectedChannelID !== selectedChannelID || this.stopped) return;
      this.patch({...historyState(page), messages: mergeMessages(this.state.messages, page.messages)});
    } catch (error) {
      if (request !== this.channelRequest || this.state.selectedChannelID !== selectedChannelID || this.stopped) return;
      this.patch({loadingOlder: false, error: describeError(error)});
    }
  }

  private async resynchronize(connection: ConnectionState): Promise<void> {
    if (this.retryTimer !== undefined) {
      this.transport.cancelLater(this.retryTimer);
      this.retryTimer = undefined;
    }
    if (this.refetchTimer !== undefined) {
      this.transport.cancelLater(this.refetchTimer);
      this.refetchTimer = undefined;
    }
    const generation = ++this.generation;
    this.source?.close();
    this.source = undefined;
    const channelRequest = ++this.channelRequest;
    this.patch({connection, error: undefined});
    try {
      const snapshot = await this.transport.fetchJSON<RoomSnapshot>("/api/v1/snapshot");
      if (generation !== this.generation || this.stopped) return;
      const selectedChannelID = initialChannel(snapshot, this.state.selectedChannelID);
      const page = selectedChannelID
        ? await this.fetchHistory(selectedChannelID, snapshot.through_sequence)
        : {messages: [], has_more: false} satisfies MessagePage;
      if (generation !== this.generation || this.stopped) return;
      if (channelRequest !== this.channelRequest) {
        // A user selection made while history was in flight owns the visible
        // channel. Restarting also invalidates that older selection request
        // and binds the latest choice to one fresh snapshot watermark.
        void this.resynchronize("reconnecting");
        return;
      }
      this.durableCursor = snapshot.through_sequence;
      this.patch({snapshot, live: snapshot.live, selectedChannelID, ...historyState(page)});
      this.openEvents(generation, snapshot.through_sequence);
    } catch (error) {
      if (generation !== this.generation || this.stopped) return;
      this.patch({connection: "disconnected", error: describeError(error)});
      this.scheduleReconnect(generation);
    }
  }

  private async fetchHistory(channelID: string, atOrBefore: number): Promise<MessagePage> {
    const query = new URLSearchParams({
      channel_id: channelID,
      at_or_before_sequence: String(atOrBefore),
      limit: String(historyPageSize)
    });
    return await this.transport.fetchJSON<MessagePage>(`/api/v1/messages?${query}`);
  }

  private openEvents(generation: number, cursor: number): void {
    const source = this.transport.events(`/api/v1/events?after_sequence=${encodeURIComponent(cursor)}`);
    this.source = source;
    let first = true;
    const current = () => generation === this.generation && !this.stopped && this.source === source;
    const requireSnapshotFirst = (kind: string): boolean => {
      if (!first) return true;
      if (kind === "live.snapshot") {
        first = false;
        return true;
      }
      this.recoverStream(generation, "The room stream did not begin with a live snapshot.");
      return false;
    };

    source.onopen = () => {
      if (current()) this.patch({connection: "reconnecting"});
    };
    source.addEventListener("live.snapshot", (event) => {
      if (!current() || !requireSnapshotFirst("live.snapshot")) return;
      try {
        const live = parseEvent<LiveSnapshot>(event);
        if (!validLiveSnapshot(live)) throw new Error();
        this.retry = 0;
        this.patch({live, connection: "connected", error: undefined});
      } catch {
        this.recoverStream(generation, "The room sent an invalid live snapshot.");
      }
    });
    source.addEventListener("live.member", (event) => {
      if (!current() || !requireSnapshotFirst("live.member") || !this.state.live) return;
      try {
        const member = parseEvent<LiveMember>(event);
        if (!validLiveMember(member)) throw new Error();
        this.patch({live: replaceLiveMember(this.state.live, member)});
      }
      catch { this.recoverStream(generation, "The room sent an invalid member update."); }
    });
    source.addEventListener("live.runtime", (event) => {
      if (!current() || !requireSnapshotFirst("live.runtime") || !this.state.live) return;
      try {
        const runtime = parseEvent<LiveSnapshot["runtime"]>(event);
        if (typeof runtime !== "object" || runtime === null || typeof runtime.state !== "string") throw new Error();
        this.patch({live: {...this.state.live, runtime}});
      }
      catch { this.recoverStream(generation, "The room sent an invalid runtime update."); }
    });
    source.addEventListener("durable.event", (event) => {
      if (!current() || !requireSnapshotFirst("durable.event")) return;
      try {
        const document = parseEvent<{sequence: number}>(event);
        if (!Number.isSafeInteger(document.sequence) || document.sequence < this.durableCursor) throw new Error();
        // The durable stream is at-least-once. An equal sequence is the last
        // event observed again and has no new invalidation to apply.
        if (document.sequence === this.durableCursor) return;
        this.durableCursor = document.sequence;
        this.scheduleAuthoritativeRefetch(generation);
      } catch { this.recoverStream(generation, "The room sent an invalid durable event."); }
    });
    source.addEventListener("durable.cursor", (event) => {
      if (!current() || !requireSnapshotFirst("durable.cursor")) return;
      try {
        const document = parseEvent<{through_sequence: number}>(event);
        if (!Number.isSafeInteger(document.through_sequence) || document.through_sequence < this.durableCursor) throw new Error();
        this.durableCursor = document.through_sequence;
      } catch { this.recoverStream(generation, "The room sent an invalid durable cursor."); }
    });
    source.onmessage = () => {
      if (current()) this.recoverStream(generation, "The room sent an unsupported stream event.");
    };
    source.onerror = () => {
      if (current()) this.recoverStream(generation);
    };
  }

  private recoverStream(generation: number, error?: string): void {
    if (generation !== this.generation || this.stopped) return;
    this.source?.close();
    this.source = undefined;
    this.patch({connection: "disconnected", error});
    this.scheduleReconnect(generation);
  }

  private scheduleReconnect(generation: number): void {
    if (this.retryTimer !== undefined || this.stopped) return;
    const delay = Math.min(250 * (2 ** this.retry++), reconnectMaximumMilliseconds);
    this.retryTimer = this.transport.later(() => {
      this.retryTimer = undefined;
      if (generation === this.generation && !this.stopped) void this.resynchronize("reconnecting");
    }, delay);
  }

  private scheduleAuthoritativeRefetch(generation: number): void {
    if (this.refetchTimer !== undefined || this.stopped) return;
    this.refetchTimer = this.transport.later(() => {
      this.refetchTimer = undefined;
      if (generation === this.generation && !this.stopped) void this.resynchronize("reconnecting");
    }, 50);
  }

  private patch(patch: Partial<RoomView>): void {
    this.state = {...this.state, ...patch};
    for (const listener of this.listeners) listener(this.state);
  }
}

function historyState(page: MessagePage): Pick<RoomView, "messages" | "hasMore" | "olderCursor" | "loadingOlder"> {
  return {
    messages: [...page.messages].sort((left, right) => left.accepted_sequence - right.accepted_sequence),
    hasMore: page.has_more,
    olderCursor: page.next_at_or_before_sequence ?? undefined,
    loadingOlder: false
  };
}

function describeError(error: unknown): string {
  return error instanceof Error ? error.message : "The project room is unavailable.";
}
