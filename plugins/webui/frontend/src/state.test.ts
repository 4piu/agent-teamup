import {describe, expect, it, vi} from "vitest";
import {createBrowserTransport, HTTPError, RoomController, TransportResponseLostError, type EventSourceLike, type RoomTransport} from "./state";
import type {Delivery, LiveSnapshot, Message, MessageAdmissionResponse, MessageCreateRequest, MessagePage, RoomSnapshot} from "./types";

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
  readonly calls: Array<{path: string; init?: RequestInit}> = [];
  readonly sources: FakeSource[] = [];
  readonly timers: Array<{callback: () => void; cancelled: boolean; delay: number}> = [];
  responses: unknown[] = [];
  messageResponses: unknown[] = [];
  redeliveryResponses: unknown[] = [];
  deliveryPageResponses: unknown[] = [];
  deliveriesByID = new Map<string, Delivery>();
  async fetchJSON<T>(path: string, init?: RequestInit): Promise<T> {
    this.requests.push(path);
    this.calls.push({path, init});
    if (path.startsWith("/api/v1/deliveries?") && (init?.method ?? "GET") === "GET") {
      if (this.deliveryPageResponses.length > 0) {
        const value = this.deliveryPageResponses.shift();
        if (value instanceof Error) throw value;
        return value as T;
      }
      return {deliveries: [], through_creation_sequence: 0, next_after_creation_sequence: null} as T;
    }
    if (path === "/api/v1/messages" && init?.method === "POST") {
      if (this.messageResponses.length === 0) throw new Error("unexpected message mutation");
      const value = this.messageResponses.shift();
      if (value instanceof Error) throw value;
      return value as T;
    }
    if (/^\/api\/v1\/messages\/[^/]+\/deliveries$/.test(path) && init?.method === "POST") {
      if (this.redeliveryResponses.length === 0) throw new Error("unexpected redelivery mutation");
      const value = this.redeliveryResponses.shift();
      if (value instanceof Error) throw value;
      return value as T;
    }
    if (path.startsWith("/api/v1/deliveries/") && !path.includes(":")) {
      const value = this.deliveriesByID.get(path.slice("/api/v1/deliveries/".length));
      if (!value) throw new Error("unexpected delivery lookup");
      return value as T;
    }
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
const settle = async () => { for (let index = 0; index < 12; index++) await Promise.resolve(); };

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
      "/api/v1/deliveries?message_id=msg_8&limit=100",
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

describe("message admission", () => {
  const request: MessageCreateRequest = {
    channel_id: "chn_global",
    recipient_member_ids: ["mem_human", "mem_agent"],
    importance: "high",
    content: {format: "text/plain", text: "mixed recipients"},
    agent_delivery: {method_id: "codex/steer", contract_version: 2, arguments: {priority: "now"}}
  };
  const admitted = (): MessageAdmissionResponse => ({
    message: {id: "msg_new", accepted_sequence: 3, sender_member_id: "mem_human", channel_id: "chn_global", recipient_member_ids: ["mem_human", "mem_agent"], content: {format: "text/plain", text: "mixed recipients"}, importance: "high", created_at: "2026-01-01T00:00:00Z"},
    initial_deliveries: [], idempotency_replayed: false
  });

  it("posts one mixed-recipient body with a fresh idempotency key", async () => {
    const transport = new FakeTransport();
    transport.messageResponses = [admitted()];
    const controller = new RoomController(transport);
    await controller.submitMessage(request);
    const call = transport.calls.find((item) => item.path === "/api/v1/messages" && item.init?.method === "POST");
    expect(JSON.parse(String(call?.init?.body))).toEqual(request);
    expect(new Headers(call?.init?.headers).get("Idempotency-Key")).toMatch(/^[0-9a-f-]{36}$/);
  });

  it("reuses the exact body and key only after transport response loss", async () => {
    const transport = new FakeTransport();
    transport.messageResponses = [new TransportResponseLostError(), admitted()];
    const controller = new RoomController(transport);
    await expect(controller.submitMessage(request)).rejects.toBeInstanceOf(TransportResponseLostError);
    expect(controller.current().submission?.state).toBe("uncertain");
    await expect(controller.submitMessage({...request, content: {format: "text/plain", text: "different"}})).rejects.toThrow("Resolve the previous exact message");
    expect(transport.calls.filter((item) => item.path === "/api/v1/messages" && item.init?.method === "POST")).toHaveLength(1);
    await controller.retryUncertainMessage();
    const posts = transport.calls.filter((item) => item.path === "/api/v1/messages" && item.init?.method === "POST");
    expect(posts).toHaveLength(2);
    expect(posts[1].init?.body).toBe(posts[0].init?.body);
    expect(new Headers(posts[1].init?.headers).get("Idempotency-Key")).toBe(new Headers(posts[0].init?.headers).get("Idempotency-Key"));
    expect(controller.current().submission).toBeUndefined();
  });

  it("does not retain a retry token after a definite server rejection", async () => {
    const transport = new FakeTransport();
    transport.messageResponses = [new HTTPError(400, {error: {code: "invalid_request", message: "bad", details: {}}})];
    const controller = new RoomController(transport);
    await expect(controller.submitMessage(request)).rejects.toMatchObject({status: 400});
    expect(controller.current().submission).toBeUndefined();
    await expect(controller.retryUncertainMessage()).rejects.toThrow("no uncertain");
    expect(transport.calls.filter((item) => item.path === "/api/v1/messages")).toHaveLength(1);
  });
});

describe("room administration synchronization", () => {
  it("uses only the frozen public routes with exact revision-bearing bodies", async () => {
    const transport = new FakeTransport();
    transport.responses = [snapshot(2), page(1)];
    const controller = new RoomController(transport);
    await controller.start();
    const invoke = async (action: () => Promise<void>) => {
      transport.responses.push({}, snapshot(3), page(2));
      await action();
    };
    await invoke(() => controller.createChannel({name: "design", description: "Design work"}));
    await invoke(() => controller.updateChannel("chn_build", {expected_revision: 3, name: "engineering", description: "Build work"}));
    await invoke(() => controller.archiveChannel("chn_build", {expected_revision: 4}));
    await invoke(() => controller.deleteChannel("chn_build", {expected_revision: 4}));
    await invoke(() => controller.updateCohort("chn_build", {expected_revision: 5, member_ids: ["mem_agent"]}));
    await invoke(() => controller.updateInstruction("chn_build", {expected_revision: 6, text: "Review first"}));
    await invoke(() => controller.updateMember("mem_agent", {expected_revision: 7, display_name: "Builder", description: "Implementation"}));
    await invoke(() => controller.dismissMember("mem_agent"));
    await invoke(() => controller.restoreMember("mem_agent"));
    await invoke(() => controller.updateMemberProfile("mem_agent", {expected_revision: 8, profile: "coordinator"}));

    const mutations = transport.calls.filter((call) => call.init?.method).map((call) => ({
      path: call.path,
      method: call.init!.method,
      body: call.init!.body ? JSON.parse(String(call.init!.body)) : undefined
    }));
    expect(mutations).toEqual([
      {path: "/api/v1/channels", method: "POST", body: {name: "design", description: "Design work"}},
      {path: "/api/v1/channels/chn_build", method: "PATCH", body: {expected_revision: 3, name: "engineering", description: "Build work"}},
      {path: "/api/v1/channels/chn_build:archive", method: "POST", body: {expected_revision: 4}},
      {path: "/api/v1/channels/chn_build:delete", method: "POST", body: {expected_revision: 4}},
      {path: "/api/v1/channels/chn_build/cohort", method: "PUT", body: {expected_revision: 5, member_ids: ["mem_agent"]}},
      {path: "/api/v1/channels/chn_build/instructions", method: "PUT", body: {expected_revision: 6, text: "Review first"}},
      {path: "/api/v1/members/mem_agent", method: "PATCH", body: {expected_revision: 7, display_name: "Builder", description: "Implementation"}},
      {path: "/api/v1/members/mem_agent:dismiss", method: "POST", body: undefined},
      {path: "/api/v1/members/mem_agent:restore", method: "POST", body: undefined},
      {path: "/api/v1/members/mem_agent/profile", method: "PUT", body: {expected_revision: 8, profile: "coordinator"}}
    ]);
    const create = transport.calls.find((call) => call.path === "/api/v1/channels" && call.init?.method === "POST");
    expect(new Headers(create?.init?.headers).get("Idempotency-Key")).toMatch(/^[0-9a-f-]{36}$/);
  });

  it("refreshes authoritative revisions after a definitive conflict while preserving the original error", async () => {
    const transport = new FakeTransport();
    const newer = snapshot(6);
    newer.members[0] = {...newer.members[0], revision: 4, display_name: "Already changed"};
    transport.responses = [snapshot(2), page(1), new HTTPError(409, {error: {code: "revision_conflict", message: "stale revision", details: {}}}), newer, page(5)];
    const controller = new RoomController(transport);
    await controller.start();
    await expect(controller.updateMember("mem_human", {expected_revision: 1, display_name: "Mine", description: ""})).rejects.toMatchObject({status: 409});
    expect(controller.current().snapshot?.members[0]).toMatchObject({revision: 4, display_name: "Already changed"});
    expect(transport.requests.filter((path) => path === "/api/v1/snapshot")).toHaveLength(2);
  });
});

describe("redelivery", () => {
  it("resolves a 409 race to the server-named latest successor", async () => {
    const predecessor: Delivery = {id: "del_failed", creation_sequence: 1, message_id: "msg_1", recipient_member_id: "mem_agent", method_id: "codex/steer", contract_version: 1, arguments: {}, state: "failed", revision: 1, created_at: "2026-01-01T00:00:00Z", updated_at: "2026-01-01T00:00:00Z"};
    const successor: Delivery = {...predecessor, id: "del_successor", creation_sequence: 2, predecessor_delivery_id: predecessor.id, state: "pending"};
    const message: Message = {id: "msg_1", accepted_sequence: 1, sender_member_id: "mem_human", channel_id: "chn_global", recipient_member_ids: ["mem_agent"], content: {format: "text/plain", text: "work"}, importance: "normal", created_at: "2026-01-01T00:00:00Z"};
    const transport = new FakeTransport();
    transport.redeliveryResponses = [new HTTPError(409, {error: {code: "delivery_not_latest", message: "lost race", details: {latest_delivery_id: successor.id}}})];
    transport.deliveriesByID.set(successor.id, successor);
    const controller = new RoomController(transport);
    const result = await controller.redeliver(message, predecessor, {method_id: "codex/steer", contract_version: 1, arguments: {}});
    expect(result).toEqual({delivery: successor, raced: true});
    expect(controller.current().deliveries.msg_1).toEqual([successor]);
    expect(controller.current().deliveryNotice).toContain("already created");
  });

  it("never automatically resubmits after response loss and supports an authoritative refresh", async () => {
    const predecessor: Delivery = {id: "del_failed", creation_sequence: 1, message_id: "msg_1", recipient_member_id: "mem_agent", method_id: "codex/steer", contract_version: 1, arguments: {}, state: "failed", revision: 1, created_at: "2026-01-01T00:00:00Z", updated_at: "2026-01-01T00:00:00Z"};
    const message: Message = {id: "msg_1", accepted_sequence: 1, sender_member_id: "mem_human", channel_id: "chn_global", recipient_member_ids: ["mem_agent"], content: {format: "text/plain", text: "work"}, importance: "normal", created_at: "2026-01-01T00:00:00Z"};
    const transport = new FakeTransport();
    transport.redeliveryResponses = [new TransportResponseLostError()];
    transport.deliveryPageResponses = [{deliveries: [predecessor], through_creation_sequence: 1, next_after_creation_sequence: null}];
    const controller = new RoomController(transport);
    await expect(controller.redeliver(message, predecessor, {method_id: "codex/steer", contract_version: 1, arguments: {}})).rejects.toBeInstanceOf(TransportResponseLostError);
    expect(transport.calls.filter((item) => item.init?.method === "POST")).toHaveLength(1);
    expect(await controller.refreshDeliveries(message.id)).toEqual([predecessor]);
    expect(transport.calls.filter((item) => item.init?.method === "POST")).toHaveLength(1);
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

  it("distinguishes transport response loss from a definite HTTP rejection", async () => {
    vi.stubGlobal("fetch", vi.fn(async () => { throw new TypeError("network lost"); }));
    const transport = createBrowserTransport({csrfToken: "memory-only-token"});
    await expect(transport.fetchJSON("/api/v1/messages", {method: "POST"})).rejects.toBeInstanceOf(TransportResponseLostError);
    vi.stubGlobal("fetch", vi.fn(async () => new Response(`{"error":{"code":"invalid_request","message":"bad","details":{}}}`, {
      status: 400, headers: {"Content-Type": "application/json"}
    })));
    await expect(transport.fetchJSON("/api/v1/messages", {method: "POST"})).rejects.toMatchObject({status: 400});
    vi.unstubAllGlobals();
  });

  it("keeps mutation identity on ambiguous 5xx but accepts an explicit pre-send proof", async () => {
    const transport = createBrowserTransport({csrfToken: "memory-only-token"});
    vi.stubGlobal("fetch", vi.fn(async () => new Response(`{"error":{"code":"upstream_unavailable"}}`, {
      status: 502, headers: {"X-Teamup-Proxy-Admission": "unknown"}
    })));
    await expect(transport.fetchJSON("/api/v1/messages", {method: "POST"})).rejects.toBeInstanceOf(TransportResponseLostError);
    vi.stubGlobal("fetch", vi.fn(async () => new Response(`{"error":{"code":"upstream_unavailable"}}`, {
      status: 502, headers: {"X-Teamup-Proxy-Admission": "not-sent"}
    })));
    await expect(transport.fetchJSON("/api/v1/messages", {method: "POST"})).rejects.toMatchObject({status: 502});
    vi.stubGlobal("fetch", vi.fn(async () => new Response(`{"error":{"code":"core_failure"}}`, {status: 503})));
    await expect(transport.fetchJSON("/api/v1/messages", {method: "POST"})).rejects.toBeInstanceOf(TransportResponseLostError);
    await expect(transport.fetchJSON("/api/v1/snapshot", {method: "GET"})).rejects.toMatchObject({status: 503});
    vi.unstubAllGlobals();
  });
});
