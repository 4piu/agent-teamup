import {describe, expect, it, vi} from "vitest";
import {createBrowserTransport, RoomController, type EventSourceLike, type RoomTransport} from "./state";
import type {LiveSnapshot, MessagePage, RoomSnapshot} from "./types";

class FakeSource implements EventSourceLike {
  onopen: (() => void) | null = null;
  onerror: (() => void) | null = null;
  onmessage: (() => void) | null = null;
  closed = false;
  private readonly listeners = new Map<string, Array<(event: MessageEvent<string>) => void>>();
  addEventListener(type: string, listener: (event: MessageEvent<string>) => void): void {
    this.listeners.set(type, [...(this.listeners.get(type) ?? []), listener]);
  }
  close(): void { this.closed = true; }
  emit(type: string, value: unknown): void {
    const event = {data: JSON.stringify(value)} as MessageEvent<string>;
    for (const listener of this.listeners.get(type) ?? []) listener(event);
  }
}

class FakeTransport implements RoomTransport {
  readonly requests: string[] = [];
  readonly sources: FakeSource[] = [];
  readonly timers: Array<{callback: () => void; cancelled: boolean; delay: number}> = [];
  responses: unknown[] = [];
  async fetchJSON<T>(path: string): Promise<T> {
    this.requests.push(path);
    if (this.responses.length === 0) throw new Error("unexpected fetch");
    const value = this.responses.shift();
    if (value instanceof Error) throw value;
    return value as T;
  }
  events(path: string): FakeSource {
    this.requests.push(path);
    const source = new FakeSource();
    this.sources.push(source);
    return source;
  }
  later(callback: () => void, delay: number): number {
    this.timers.push({callback, cancelled: false, delay});
    return this.timers.length - 1;
  }
  cancelLater(handle: number): void { this.timers[handle].cancelled = true; }
  runTimer(index: number): void { if (!this.timers[index].cancelled) this.timers[index].callback(); }
}

const live = (state = "ready"): LiveSnapshot => ({members: [], runtime: {state, idle_grace_active: false}});
const snapshot = (through: number, liveState = "ready"): RoomSnapshot => ({
  project: {project_id: "prj_test"}, through_sequence: through,
  members: [{id: "mem_human", kind: "human", display_name: "Boss", status: "active", revision: 1, created_at: "2026-01-01T00:00:00Z", updated_at: "2026-01-01T00:00:00Z", online: true}],
  channels: [
    {id: "chn_global", name: "global", global: true, status: "active", revision: 1, created_at: "2026-01-01T00:00:00Z", updated_at: "2026-01-01T00:00:00Z"},
    {id: "chn_build", name: "build", global: false, status: "active", revision: 1, created_at: "2026-01-01T00:00:00Z", updated_at: "2026-01-01T00:00:00Z"}
  ], cohorts: [], instructions: [], caller: {role: "operator", member_id: "mem_human"}, live: live(liveState)
});
const page = (sequence: number, hasMore = false, next?: number): MessagePage => ({
  messages: [{id: `msg_${sequence}`, accepted_sequence: sequence, sender_member_id: "mem_human", channel_id: "chn_global", recipient_member_ids: [], content: {format: "text/plain", text: String(sequence)}, importance: "normal", created_at: "2026-01-01T00:00:00Z"}],
  has_more: hasMore, next_at_or_before_sequence: next
});
const settle = async () => { await Promise.resolve(); await Promise.resolve(); await Promise.resolve(); };

function deferred<T>() {
  let resolve!: (value: T) => void;
  let reject!: (reason: unknown) => void;
  const promise = new Promise<T>((accept, decline) => { resolve = accept; reject = decline; });
  return {promise, resolve, reject};
}

describe("RoomController synchronization", () => {
  it("loads global history at the snapshot watermark and requires live.snapshot before connected", async () => {
    const transport = new FakeTransport();
    transport.responses = [snapshot(9), page(8, true, 7)];
    const controller = new RoomController(transport);
    await controller.start();
    expect(transport.requests).toEqual([
      "/api/v1/snapshot",
      "/api/v1/messages?channel_id=chn_global&at_or_before_sequence=9&limit=40",
      "/api/v1/events?after_sequence=9"
    ]);
    expect(controller.current().connection).toBe("connecting");
    transport.sources[0].onopen?.();
    expect(controller.current().connection).toBe("reconnecting");
    transport.sources[0].emit("live.snapshot", live("working"));
    expect(controller.current().connection).toBe("connected");
    expect(controller.current().live?.runtime.state).toBe("working");
    expect(controller.current().hasMore).toBe(true);
  });

  it("fully resynchronizes on an EventSource error and fences the old stream", async () => {
    const transport = new FakeTransport();
    transport.responses = [snapshot(2, "old"), page(1), snapshot(5, "durable-new"), page(4)];
    const controller = new RoomController(transport);
    await controller.start();
    const old = transport.sources[0];
    old.emit("live.snapshot", live("live-old"));
    old.onerror?.();
    expect(controller.current().connection).toBe("disconnected");
    expect(transport.timers[0].delay).toBe(250);
    transport.runTimer(0);
    await settle();
    expect(old.closed).toBe(true);
    expect(transport.requests).toContain("/api/v1/events?after_sequence=5");
    const current = transport.sources[1];
    old.emit("live.snapshot", live("stale-callback"));
    expect(controller.current().live?.runtime.state).toBe("durable-new");
    current.emit("live.snapshot", live("fresh-stream"));
    expect(controller.current().live?.runtime.state).toBe("fresh-stream");
  });

  it("advances cursor-only events and coalesces durable invalidations into an authoritative refetch", async () => {
    const transport = new FakeTransport();
    transport.responses = [snapshot(3), page(2), snapshot(8), page(7)];
    const controller = new RoomController(transport);
    await controller.start();
    const source = transport.sources[0];
    source.emit("live.snapshot", live());
    source.emit("durable.cursor", {through_sequence: 6});
    expect(transport.timers).toHaveLength(0);
    source.emit("durable.event", {sequence: 6, event_type: "duplicate"});
    expect(transport.timers).toHaveLength(0);
    source.emit("durable.event", {sequence: 7, event_type: "message.accepted"});
    source.emit("durable.event", {sequence: 8, event_type: "message.accepted"});
    expect(transport.timers).toHaveLength(1);
    transport.runTimer(0);
    await settle();
    expect(transport.requests.filter((request) => request === "/api/v1/snapshot")).toHaveLength(2);
    expect(controller.current().messages[0].id).toBe("msg_7");
  });

  it("uses channel-scoped cursors for navigation and bounded older history", async () => {
    const transport = new FakeTransport();
    transport.responses = [snapshot(12), page(10), {...page(11, true, 6), messages: []}, page(4, false)];
    const controller = new RoomController(transport);
    await controller.start();
    await controller.selectChannel("chn_build");
    expect(transport.requests).toContain("/api/v1/messages?channel_id=chn_build&at_or_before_sequence=12&limit=40");
    await controller.loadOlder();
    expect(transport.requests).toContain("/api/v1/messages?channel_id=chn_build&at_or_before_sequence=6&limit=40");
    expect(controller.current().hasMore).toBe(false);
  });

  it("rejects a known non-snapshot first event and recovers through full resync", async () => {
    const transport = new FakeTransport();
    transport.responses = [snapshot(1), page(1)];
    const controller = new RoomController(transport);
    await controller.start();
    transport.sources[0].emit("live.member", {member_id: "mem_human", online: true});
    expect(controller.current().connection).toBe("disconnected");
    expect(controller.current().error).toContain("did not begin");
    expect(transport.timers).toHaveLength(1);
  });

  it("cancels a stale stream retry when an invalidation resync starts", async () => {
    const transport = new FakeTransport();
    transport.responses = [snapshot(3), page(2), new Error("room down")];
    const controller = new RoomController(transport);
    await controller.start();
    const source = transport.sources[0];
    source.emit("live.snapshot", live());
    source.emit("durable.event", {sequence: 4, event_type: "message.accepted"});
    source.onerror?.();
    expect(transport.timers).toHaveLength(2);

    transport.runTimer(0);
    await settle();
    expect(transport.timers[1].cancelled).toBe(true);
    expect(transport.timers).toHaveLength(3);
    expect(controller.current().connection).toBe("disconnected");

    transport.responses = [snapshot(5), page(4)];
    transport.runTimer(2);
    await settle();
    expect(transport.requests).toContain("/api/v1/events?after_sequence=5");
  });

  it("ignores a failed older-page request after channel navigation", async () => {
    const older = deferred<MessagePage>();
    const transport = new FakeTransport();
    transport.responses = [snapshot(12), page(10, true, 6), older.promise, {...page(11), messages: []}];
    const controller = new RoomController(transport);
    await controller.start();
    const loading = controller.loadOlder();
    await controller.selectChannel("chn_build");
    older.reject(new Error("stale page failed"));
    await loading;
    expect(controller.current().selectedChannelID).toBe("chn_build");
    expect(controller.current().error).toBeUndefined();
    expect(controller.current().loadingOlder).toBe(false);
  });

  it("does not let resync history overwrite a newer channel selection", async () => {
    const resyncHistory = deferred<MessagePage>();
    const transport = new FakeTransport();
    transport.responses = [
      snapshot(1), page(1),
      snapshot(2), resyncHistory.promise,
      {...page(1), messages: []},
      snapshot(3), {...page(3), messages: []}
    ];
    const controller = new RoomController(transport);
    await controller.start();
    transport.sources[0].emit("live.snapshot", live());
    transport.sources[0].onerror?.();
    transport.runTimer(0);
    await settle();

    await controller.selectChannel("chn_build");
    expect(controller.current().selectedChannelID).toBe("chn_build");
    resyncHistory.resolve(page(2));
    await settle();
    await settle();

    expect(controller.current().selectedChannelID).toBe("chn_build");
    expect(transport.requests).toContain("/api/v1/messages?channel_id=chn_build&at_or_before_sequence=3&limit=40");
    expect(transport.requests).toContain("/api/v1/events?after_sequence=3");
  });
});

describe("browser transport", () => {
  it("retains CSRF only in memory and injects it only for mutations", async () => {
    const fetchMock = vi.fn(async (_input: RequestInfo | URL, _init?: RequestInit) => new Response(`{"ok":true}`, {
      status: 200, headers: {"Content-Type": "application/json"}
    }));
    vi.stubGlobal("fetch", fetchMock);
    const transport = createBrowserTransport({csrfToken: "memory-only-token"});
    await transport.fetchJSON("/api/v1/snapshot");
    await transport.fetchJSON("/api/v1/messages", {method: "POST", headers: {"Content-Type": "application/json"}});

    const getHeaders = new Headers((fetchMock.mock.calls[0][1] as RequestInit).headers);
    const postHeaders = new Headers((fetchMock.mock.calls[1][1] as RequestInit).headers);
    expect(getHeaders.has("X-Teamup-CSRF")).toBe(false);
    expect(postHeaders.get("X-Teamup-CSRF")).toBe("memory-only-token");
    vi.unstubAllGlobals();
  });
});
