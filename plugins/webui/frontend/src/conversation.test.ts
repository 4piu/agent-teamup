import {describe, expect, it, vi} from "vitest";
import {ago, badgeOf, canCancel, canSettleUncertain, conversationAccess, controlEventLabel, ConversationController, decodePage, entryKey, fetchRoomActions, historyNotice, isRunning, LastTurnStore, lastTurnFact, LostReply, ManagerFailure,
  noteLabel, resultOf, roomActionText, steerMissedNotice, steerUnavailableNotice, triggerLabel, type Clock, type Entry, type LogTurn, type ManagerPort, type NativeTurn} from "./conversation";
import {managerArguments, type ManagerOperationID} from "./runtime";
import {TransportResponseLostError, type RoomTransport} from "./transport";
import type {ServiceCommand, WorkerBindingSummary} from "./types";

const T0 = "2026-10-18T10:00:00Z";
const turn = (id: string, extra: Partial<LogTurn> = {}): LogTurn => ({turn_id: id, trigger: "wake", state: "ended", disposition: "completed", control_events: [], text_bytes: 10, created_at: T0, started_at: T0, ended_at: "2026-10-18T10:01:00Z", ...extra});
const native = (key: string, extra: Partial<NativeTurn> = {}): NativeTurn => ({key, inputs: [], items: [], running: false, started_at: T0, ended_at: "2026-10-18T10:01:00Z", ...extra});
const entry = (at: string, extra: Partial<Entry> = {}): Entry => ({source: "joined", trigger: "wake", turns: [turn("trn_a")], native: native("n1"), disposition: "completed", at, ...extra});
const command = (operation: string, result: Record<string, unknown>, extra: Partial<ServiceCommand> = {}): ServiceCommand => ({creation_sequence: 1, command_id: "cmd_1", service_id: "svc", operation_id: operation, operation_version: 1,
  destructive: false, arguments: {}, requester_role: "operator", state: "succeeded", revision: 2, created_at: T0, updated_at: T0, result, ...extra});
const page = (entries: Entry[], next: string | null = null, history: Record<string, unknown> = {available: true}) => ({entries, history, next_cursor: next});

class FakePort implements ManagerPort {
  calls: Array<{operation: ManagerOperationID; fields: Record<string, string | number | undefined>}> = [];
  replies: Array<(() => ServiceCommand | Promise<ServiceCommand>) | Error> = [];
  retried = 0;
  discarded = 0;
  retryReply?: ServiceCommand;
  async call(operation: ManagerOperationID, fields: Record<string, string | number | undefined>) {
    this.calls.push({operation, fields});
    const next = this.replies.shift();
    if (!next) throw new Error(`unscripted ${operation}`);
    if (next instanceof Error) throw next;
    return next();
  }
  async retryUncertain() { this.retried++; if (!this.retryReply) throw new Error("no retry"); return this.retryReply; }
  discardUncertain() { this.discarded++; }
}
class FakeClock implements Clock {
  time = Date.parse("2026-10-18T10:05:00Z");
  timers: Array<{run: () => void; ms: number; cancelled: boolean}> = [];
  now() { return this.time; }
  later(run: () => void, ms: number) { this.timers.push({run, ms, cancelled: false}); return this.timers.length - 1; }
  cancel(handle: unknown) { this.timers[handle as number].cancelled = true; }
  fire() { const timer = this.timers.find((item) => !item.cancelled); if (!timer) throw new Error("no timer"); timer.cancelled = true; timer.run(); }
  get active() { return this.timers.filter((item) => !item.cancelled); }
}
const BINDING = "bnd_01JWORKER1OPENCODE000000000";
const make = (port = new FakePort(), clock = new FakeClock()) => {
  let key = 0;
  return {port, clock, controller: new ConversationController(port, BINDING, clock, () => `key-${++key}`)};
};
const settle = () => new Promise((resolve) => setTimeout(resolve, 0));

describe("the manager arguments the panel sends", () => {
  it("names the turn, not the binding, for cancel, discard and resend", () => {
    expect(managerArguments("worker.message-cancel", {binding_id: BINDING, turn_id: "trn_x"})).toEqual({turn_id: "trn_x"});
    expect(managerArguments("worker.message-discard", {binding_id: BINDING, turn_id: "trn_x"})).toEqual({turn_id: "trn_x"});
    expect(managerArguments("worker.message-resend", {binding_id: BINDING, turn_id: "trn_x", idempotency_key: "k"})).toEqual({turn_id: "trn_x", idempotency_key: "k"});
    expect(() => managerArguments("worker.message-resend", {turn_id: "trn_x"})).toThrow(/idempotency key/);
    expect(() => managerArguments("worker.message-cancel", {})).toThrow(/turn ID/);
  });
  it("sends a message with its binding and key, and pages with a limit and cursor", () => {
    expect(managerArguments("worker.message", {binding_id: BINDING, text: "hi", idempotency_key: "k"})).toEqual({binding_id: BINDING, text: "hi", idempotency_key: "k"});
    expect(managerArguments("worker.conversation", {binding_id: BINDING, limit: 20, cursor: "c"})).toEqual({binding_id: BINDING, limit: 20, cursor: "c"});
    expect(managerArguments("worker.turns", {binding_id: BINDING, limit: 1})).toEqual({binding_id: BINDING, limit: 1});
    expect(managerArguments("worker.conversation-item", {binding_id: BINDING, turn_key: "t", item_id: "i"})).toEqual({binding_id: BINDING, turn_key: "t", item_id: "i"});
  });
});

describe("who may open the conversation", () => {
  const operation = (id: string, callers: string[]) => ({id, version: 1, description: id, destructive: false, allowed_callers: callers, input_schema: {}, result_schema: {}});
  const binding = {binding_id: BINDING, member_id: "mem_w", binding_state: "managed"} as WorkerBindingSummary;
  const runtime = (callers: string[], ids = ["worker.list", "worker.conversation", "worker.message", "worker.turns"]) => ({
    plugins: [{plugin_id: "teamup.session-manager", enabled: true, service_id: "svc", enablement_revision: 1}] as never,
    services: [{service_id: "svc", plugin_id: "teamup.session-manager", enablement_revision: 1, fresh: true, availability: "ready", operations: ids.map((id) => operation(id, id === "worker.list" ? ["operator"] : callers))}] as never,
    bindings: [binding], provenanceKnown: true});
  it("is offered to the owner for a managed worker", () => {
    expect(conversationAccess(runtime(["operator", "coordinator"]), "mem_w")).toMatchObject({canSend: true, canTurns: true, binding: {binding_id: BINDING}});
  });
  it("is not offered when the manager lists only coordinators, lacks the read, or the member has no managed binding", () => {
    expect(conversationAccess(runtime(["coordinator"]), "mem_w")).toBeUndefined();
    expect(conversationAccess(runtime(["operator"], ["worker.list"]), "mem_w")).toBeUndefined();
    expect(conversationAccess(runtime(["operator"]), "mem_other")).toBeUndefined();
  });
  it("reads without sending when the manager offers no message operation", () => {
    expect(conversationAccess(runtime(["operator"], ["worker.list", "worker.conversation"]), "mem_w")).toMatchObject({canSend: false, canTurns: false});
  });
});

describe("who may steer", () => {
  const operation = (id: string) => ({id, version: 1, description: id, destructive: false, allowed_callers: ["operator"], input_schema: {}, result_schema: {}});
  const runtime = (steer: boolean | undefined, ids: string[]) => ({
    plugins: [{plugin_id: "teamup.session-manager", enabled: true, service_id: "svc", enablement_revision: 1}] as never,
    services: [{service_id: "svc", plugin_id: "teamup.session-manager", enablement_revision: 1, fresh: true, availability: "ready", operations: ids.map(operation)}] as never,
    bindings: [{binding_id: BINDING, member_id: "mem_w", binding_state: "managed", ...(steer === undefined ? {} : {conversation_capabilities: {steer}})} as WorkerBindingSummary], provenanceKnown: true});
  const all = ["worker.list", "worker.conversation", "worker.message", "worker.message-steer"];
  it("offers Steer only when the binding's capability is true and the operation is published", () => {
    expect(conversationAccess(runtime(true, all), "mem_w")?.canSteer).toBe(true);
    expect(conversationAccess(runtime(false, all), "mem_w")?.canSteer).toBe(false);
    expect(conversationAccess(runtime(undefined, all), "mem_w")?.canSteer).toBe(false);
    expect(conversationAccess(runtime(true, all.slice(0, 3)), "mem_w")?.canSteer).toBe(false);
  });
  it("names the turn and a key, and nothing else", () => {
    expect(managerArguments("worker.message-steer", {binding_id: BINDING, turn_id: "trn_x", idempotency_key: "k"})).toEqual({turn_id: "trn_x", idempotency_key: "k"});
    expect(() => managerArguments("worker.message-steer", {turn_id: "trn_x"})).toThrow(/idempotency key/);
  });
});

describe("labels", () => {
  const names = (id: string) => ({mem_o: "Hooman"} as Record<string, string>)[id];
  it("names the trigger", () => {
    expect(triggerLabel(entry(T0), names)).toBe("Wake");
    expect(triggerLabel(entry(T0, {trigger: "direct", turns: [turn("trn_d", {trigger: "direct", author_member_id: "mem_o"})]}), names)).toBe("Direct · Hooman");
    expect(triggerLabel(entry(T0, {trigger: "direct", turns: [turn("trn_d", {author_member_id: "mem_gone"})]}), names)).toBe("Direct · unknown member");
    expect(triggerLabel(entry(T0, {trigger: "self"}), names)).toBe("Self-started");
    expect(triggerLabel(entry(T0, {trigger: "onboarding"}), names)).toBe("Onboarding");
  });
  it("writes control events with their time", () => {
    const time = (value: string) => value.slice(11, 16);
    expect(controlEventLabel({kind: "stop_task", at: "2026-10-18T14:02:00Z", result: ""}, time)).toBe("Stop requested 14:02");
    expect(controlEventLabel({kind: "pause", at: "2026-10-18T14:02:00Z", result: "not_supported"}, time)).toBe("Pause requested 14:02 (not supported)");
    expect(controlEventLabel({kind: "future_kind", at: "2026-10-18T14:02:00Z", result: ""}, time)).toBe("future kind 14:02");
  });
  it("badges every disposition, with the raw value for unmapped", () => {
    expect(badgeOf(entry(T0))).toMatchObject({label: "Completed", tone: "ok"});
    for (const [disposition, label, tone] of [["failed", "Failed", "warn"], ["timed_out", "Timed out", "warn"], ["connection_lost", "Connection lost", "warn"], ["cancelled", "Cancelled", "neutral"]]) {
      expect(badgeOf(entry(T0, {disposition})), disposition).toMatchObject({label, tone});
    }
    expect(badgeOf(entry(T0, {disposition: "unmapped", turns: [turn("trn_u", {disposition: "unmapped", native_terminal: "error_max_turns/odd"})]}))).toMatchObject({label: "error_max_turns/odd", tone: "neutral"});
    expect(badgeOf(entry(T0, {disposition: "unmapped", turns: [], native: native("n", {native_terminal: "weird"})}))).toMatchObject({label: "weird"});
  });
  it("badges running, waiting, uncertain, rejected and history-only turns", () => {
    expect(badgeOf(entry(T0, {disposition: undefined, native: native("n", {running: true}), turns: []}))).toMatchObject({label: "Running", tone: "live"});
    expect(badgeOf(entry(T0, {source: "log_only", native: null, disposition: undefined, turns: [turn("trn_p", {state: "pending", disposition: undefined})]}))).toMatchObject({label: "Waiting for the current turn"});
    expect(badgeOf(entry(T0, {source: "log_only", native: null, disposition: undefined, turns: [turn("trn_s", {state: "submitted", disposition: undefined})]}))).toMatchObject({label: "Running", tone: "live"});
    expect(badgeOf(entry(T0, {source: "log_only", native: null, disposition: undefined, turns: [turn("trn_u", {state: "ended", error: "delivery_uncertain", delivery: "uncertain"})]}))).toMatchObject({label: "Delivery uncertain", tone: "warn"});
    expect(badgeOf(entry(T0, {source: "log_only", native: null, disposition: undefined, turns: [turn("trn_r", {state: "rejected", reject_reason: "native_busy"})]}))).toMatchObject({label: "Not delivered", detail: "native busy"});
    expect(badgeOf(entry(T0, {source: "log_only", native: null, disposition: undefined, turns: [turn("trn_c", {state: "cancelled_before_submit", reject_reason: "worker_removed"})]}))).toMatchObject({label: "Cancelled before sending", detail: "worker removed"});
    expect(badgeOf(entry(T0, {source: "native_only", disposition: undefined, turns: []}))).toMatchObject({label: "Ended"});
  });
  it("offers Cancel only to a waiting message, and Send again or Discard only to an uncertain one", () => {
    expect(canCancel(turn("a", {state: "pending"}))).toBe(true);
    for (const state of ["submitted", "ended", "rejected", "cancelled_before_submit"] as const) expect(canCancel(turn("a", {state}))).toBe(false);
    expect(canSettleUncertain(turn("a", {delivery: "uncertain"}))).toBe(true);
    expect(canSettleUncertain(turn("a", {delivery: "queued"}))).toBe(false);
    expect(canSettleUncertain(turn("a"))).toBe(false);
  });
  it("words history notes, unavailable history and relative times", () => {
    expect(noteLabel("derived_boundary")).toMatch(/^derived/);
    expect(noteLabel("something_new")).toBe("something new");
    expect(historyNotice({available: true})).toBeUndefined();
    expect(historyNotice({available: false, unavailable: {code: "not_loaded", summary: "the Codex thread is not loaded"}})).toBe("History unavailable: the Codex thread is not loaded");
    expect(historyNotice({available: false})).toMatch(/could not be read/);
    const now = Date.parse("2026-10-18T10:05:00Z");
    expect(ago("2026-10-18T10:04:40Z", now)).toBe("just now");
    expect(ago("2026-10-18T10:03:00Z", now)).toBe("2 min ago");
    expect(ago("2026-10-18T07:05:00Z", now)).toBe("3 h ago");
    expect(ago("2026-10-15T10:05:00Z", now)).toBe("3 d ago");
    expect(roomActionText(undefined)).toBeUndefined();
    expect(roomActionText({sent: [], acknowledged: []})).toBe("no room action");
    expect(roomActionText({sent: [{messageID:"m1",channelID:"c"}], acknowledged: [{messageID:"m2"},{messageID:"m3"},{messageID:"m4"}]})).toBe("sent 1, acknowledged 3");
  });
});

describe("decoding", () => {
  it("accepts a page and defaults missing control events", () => {
    const decoded = decodePage({...page([{...entry(T0), turns: [{...turn("trn_a"), control_events: undefined as never}]}], "next")});
    expect(decoded.entries[0].turns[0].control_events).toEqual([]);
    expect(decoded.next_cursor).toBe("next");
  });
  it("refuses a reply of the wrong shape", () => {
    expect(() => decodePage({entries: "x", history: {available: true}, next_cursor: null})).toThrow(ManagerFailure);
    expect(() => decodePage({entries: [{trigger: "wake"}], history: {available: true}, next_cursor: null})).toThrow(/not in a form/);
    expect(() => decodePage({entries: [], history: {}, next_cursor: null})).toThrow(ManagerFailure);
    expect(() => resultOf(command("x", {}, {state: "failed", terminal_code: "conversation_unavailable", terminal_summary: "no managed conversation"}))).toThrow("no managed conversation");
    expect(() => resultOf(command("x", {}, {state: "outcome_unknown"}))).toThrow(/did not say/);
  });
  it("keys an entry by its native turn, else its first Teamup record", () => {
    expect(entryKey(entry(T0))).toBe("n:n1");
    expect(entryKey(entry(T0, {native: null, turns: [turn("trn_z")]}))).toBe("t:trn_z");
  });
});

describe("loading the conversation", () => {
  it("starts loading, then shows the newest page", async () => {
    const {controller, port} = make();
    port.replies.push(() => command("worker.conversation", page([entry("2026-10-18T10:00:00Z")])));
    expect(controller.current().status).toBe("loading");
    controller.start();
    await settle();
    expect(controller.current()).toMatchObject({status: "ready", entries: [{at: "2026-10-18T10:00:00Z"}], nextCursor: null});
    expect(port.calls).toEqual([{operation: "worker.conversation", fields: {binding_id: BINDING, limit: 20}}]);
  });
  it("shows an empty conversation as ready with no entries", async () => {
    const {controller, port} = make();
    port.replies.push(() => command("worker.conversation", page([])));
    controller.start(); await settle();
    expect(controller.current()).toMatchObject({status: "ready", entries: []});
  });
  it("reports a failed first load, and a later failed refresh keeps what was shown", async () => {
    const {controller, port} = make();
    port.replies.push(() => command("worker.conversation", {}, {state: "failed", terminal_code: "internal_error", terminal_summary: "the conversation could not be read", result: undefined}));
    controller.start(); await settle();
    expect(controller.current()).toMatchObject({status: "error", error: "the conversation could not be read"});
    port.replies.push(() => command("worker.conversation", page([entry(T0)])));
    await controller.refresh();
    expect(controller.current().status).toBe("ready");
    port.replies.push(new TransportResponseLostError(new TypeError("offline"), true));
    await controller.refresh();
    expect(controller.current()).toMatchObject({status: "ready", refreshError: "Can't reach the room. Check your connection and try again.", entries: [{at: T0}]});
  });
  it("carries the history-unavailable reason and still shows the Teamup log", async () => {
    const {controller, port} = make();
    port.replies.push(() => command("worker.conversation", page([entry(T0, {source: "log_only", native: null})], null, {available: false, unavailable: {code: "not_loaded", summary: "the thread is not loaded"}})));
    controller.start(); await settle();
    expect(controller.current().history).toEqual({available: false, unavailable: {code: "not_loaded", summary: "the thread is not loaded"}});
    expect(controller.current().entries).toHaveLength(1);
  });
  it("drops the discarded lost reply and reports the error", async () => {
    const {controller, port} = make();
    port.replies.push(new TransportResponseLostError(new Error("x")));
    controller.start(); await settle();
    expect(port.discarded).toBe(1);
    expect(controller.current().status).toBe("error");
  });
});

describe("paging", () => {
  it("loads older pages with the cursor and does not repeat an entry", async () => {
    const {controller, port} = make();
    port.replies.push(() => command("c", page([entry("2026-10-18T10:00:00Z", {native: native("n2")}), entry("2026-10-18T09:00:00Z", {native: native("n1")})], "cursor-1")));
    controller.start(); await settle();
    port.replies.push(() => command("c", page([entry("2026-10-18T09:00:00Z", {native: native("n1")}), entry("2026-10-18T08:00:00Z", {native: native("n0")})], null)));
    await controller.loadOlder();
    expect(port.calls[1]).toEqual({operation: "worker.conversation", fields: {binding_id: BINDING, limit: 20, cursor: "cursor-1"}});
    expect(controller.current().entries.map(entryKey)).toEqual(["n:n2", "n:n1", "n:n0"]);
    expect(controller.current().nextCursor).toBeNull();
    await controller.loadOlder();
    expect(port.calls).toHaveLength(2);
  });
  it("keeps older pages when the newest page is refreshed", async () => {
    const {controller, port} = make();
    port.replies.push(() => command("c", page([entry("2026-10-18T10:00:00Z", {native: native("n2")})], "cursor-1")));
    controller.start(); await settle();
    port.replies.push(() => command("c", page([entry("2026-10-18T08:00:00Z", {native: native("n0")})], null)));
    await controller.loadOlder();
    port.replies.push(() => command("c", page([entry("2026-10-18T10:30:00Z", {native: native("n3")}), entry("2026-10-18T10:00:00Z", {native: native("n2"), disposition: "failed"})], "cursor-1")));
    await controller.refresh();
    expect(controller.current().entries.map(entryKey)).toEqual(["n:n3", "n:n2", "n:n0"]);
    expect(controller.current().entries[1].disposition).toBe("failed");
  });
  it("shows a paging failure without losing the page", async () => {
    const {controller, port} = make();
    port.replies.push(() => command("c", page([entry(T0)], "c1")));
    controller.start(); await settle();
    port.replies.push(new TransportResponseLostError(new TypeError("offline"), true));
    await controller.loadOlder();
    expect(controller.current()).toMatchObject({loadingOlder: false, olderError: "Can't reach the room. Check your connection and try again.", nextCursor: "c1", entries: [{at: T0}]});
  });
});

describe("refreshing while a turn runs", () => {
  it("refreshes every 5 s while running, and stops when idle or closed", async () => {
    const {controller, port, clock} = make();
    port.replies.push(() => command("c", page([entry(T0, {native: native("n1", {running: true}), disposition: undefined})])));
    controller.start(); await settle();
    expect(isRunning(controller.current().entries)).toBe(true);
    expect(clock.active.map((timer) => timer.ms)).toEqual([5000]);
    port.replies.push(() => command("c", page([entry(T0)])));
    clock.fire(); await settle();
    expect(port.calls).toHaveLength(2);
    expect(clock.active).toHaveLength(0);
    port.replies.push(() => command("c", page([entry(T0, {native: native("n1", {running: true}), disposition: undefined})])));
    await controller.refresh();
    expect(clock.active).toHaveLength(1);
    controller.stop();
    expect(clock.active).toHaveLength(0);
  });
  it("ignores a reply that arrives after the panel closed", async () => {
    const {controller, port} = make();
    let release!: () => void;
    port.replies.push(() => new Promise<ServiceCommand>((resolve) => { release = () => resolve(command("c", page([entry(T0)]))); }));
    controller.start();
    controller.stop();
    release(); await settle();
    expect(controller.current().status).toBe("loading");
  });
  it("reads once more after a read in flight when a room event nudges it", async () => {
    const {controller, port} = make();
    port.replies.push(() => command("c", page([entry(T0)])));
    controller.start(); await settle();
    port.replies.push(() => command("c", page([entry(T0), entry("2026-10-18T10:02:00Z", {native: native("n9")})])));
    controller.nudge(); await settle();
    expect(controller.current().entries).toHaveLength(2);
  });
});

describe("Show full", () => {
  const long = (): Entry => entry(T0, {native: native("n1", {items: [{id: "i1", kind: "assistant", text: {text: "cut", truncated: true, bytes: 900}}, {id: "i2", kind: "tool", tool: {name: "bash", status: "completed", result: {text: "r", truncated: true, bytes: 900}}}]})});
  const started = async () => {
    const made = make();
    made.port.replies.push(() => command("c", page([long()])));
    made.controller.start(); await settle();
    return made;
  };
  it("reads the whole item by its native turn and item ID", async () => {
    const {controller, port} = await started();
    port.replies.push(() => command("i", {binding_id: BINDING, turn_key: "n1", item: {id: "i1", kind: "assistant", text: {text: "the whole reply", truncated: false, bytes: 15}}, too_large: null, unavailable: null}));
    await controller.showFull(controller.current().entries[0], controller.current().entries[0].native!.items[0]);
    expect(port.calls.at(-1)).toEqual({operation: "worker.conversation-item", fields: {binding_id: BINDING, turn_key: "n1", item_id: "i1"}});
    expect(Object.values(controller.current().full)).toEqual([{state: "ready", text: "the whole reply"}]);
  });
  it("reads a tool result part", async () => {
    const {controller, port} = await started();
    port.replies.push(() => command("i", {item: {id: "i2", kind: "tool", tool: {name: "bash", status: "completed", result: {text: "whole output", truncated: false, bytes: 12}}}, too_large: null, unavailable: null}));
    const target = controller.current().entries[0];
    await controller.showFull(target, target.native!.items[1], "result");
    expect(Object.values(controller.current().full)).toEqual([{state: "ready", text: "whole output"}]);
  });
  it("says so when the item is too large, unavailable or gone, or the read fails", async () => {
    const {controller, port} = await started();
    const target = controller.current().entries[0], item = target.native!.items[0];
    port.replies.push(() => command("i", {item: null, too_large: {bytes: 400000, budget: 196608}, unavailable: null}));
    await controller.showFull(target, item);
    expect(Object.values(controller.current().full)[0]).toEqual({state: "too_large", bytes: 400000, budget: 196608});
    port.replies.push(() => command("i", {item: null, too_large: null, unavailable: {code: "read_failed", summary: "the history file is gone"}}));
    await controller.showFull(target, item);
    expect(Object.values(controller.current().full)[0]).toEqual({state: "unavailable", summary: "the history file is gone"});
    port.replies.push(() => command("i", {}, {state: "failed", terminal_code: "item_not_found", terminal_summary: "the item is not in the native history", result: undefined}));
    await controller.showFull(target, item);
    expect(Object.values(controller.current().full)[0]).toEqual({state: "failed", message: "the item is not in the native history"});
  });
});

describe("direct messages", () => {
  const started = async () => {
    const made = make();
    made.port.replies.push(() => command("c", page([])));
    made.controller.start(); await settle();
    return made;
  };
  it("sends with a fresh key, then shows the new turn from a refresh", async () => {
    const {controller, port} = await started();
    port.replies.push(() => command("m", {binding_id: BINDING, turn: turn("trn_new", {state: "pending"}), replayed: false}));
    port.replies.push(() => command("c", page([entry(T0, {source: "log_only", native: null, trigger: "direct", disposition: undefined, turns: [turn("trn_new", {state: "pending", disposition: undefined, trigger: "direct"})]})])));
    expect(await controller.send("please look")).toBe(true);
    expect(port.calls[1]).toEqual({operation: "worker.message", fields: {binding_id: BINDING, text: "please look", idempotency_key: "key-1"}});
    expect(controller.current().composer).toEqual({sending: false});
    expect(badgeOf(controller.current().entries[0]).label).toBe("Waiting for the current turn");
  });
  it("keeps the failure in the composer and sends nothing twice", async () => {
    const {controller, port} = await started();
    port.replies.push(() => command("m", {}, {state: "failed", terminal_code: "conversation_unavailable", terminal_summary: "the worker has no managed conversation to message", result: undefined}));
    expect(await controller.send("hi")).toBe(false);
    expect(controller.current().composer).toEqual({sending: false, error: "the worker has no managed conversation to message"});
    expect(port.calls.filter((call) => call.operation === "worker.message")).toHaveLength(1);
  });
  it("refuses a second send while one is in flight", async () => {
    const {controller, port} = await started();
    let release!: () => void;
    port.replies.push(() => new Promise<ServiceCommand>((resolve) => { release = () => resolve(command("m", {turn: turn("t"), replayed: false})); }));
    port.replies.push(() => command("c", page([])));
    const first = controller.send("one");
    expect(await controller.send("two")).toBe(false);
    release(); await first;
    expect(port.calls.filter((call) => call.operation === "worker.message")).toHaveLength(1);
  });
  it("after a lost reply retries the exact request, or lets it go and looks at the conversation", async () => {
    const {controller, port} = await started();
    port.replies.push(new TransportResponseLostError(new Error("x")));
    expect(await controller.send("hi")).toBe(false);
    expect(controller.current().composer).toMatchObject({sending: false, uncertain: true});
    port.retryReply = command("m", {turn: turn("t", {state: "pending"}), replayed: true});
    port.replies.push(() => command("c", page([])));
    expect(await controller.retrySend()).toBe(true);
    expect(port.retried).toBe(1);
    expect(port.calls.filter((call) => call.operation === "worker.message")).toHaveLength(1);
    expect(controller.current().composer).toEqual({sending: false});
    port.replies.push(new LostReply());
    expect(await controller.send("again")).toBe(false);
    port.replies.push(() => command("c", page([])));
    controller.forgetSend(); await settle();
    expect(port.discarded).toBe(1);
    expect(controller.current().composer).toEqual({sending: false});
  });
  it("cancels a waiting message by its turn", async () => {
    const {controller, port} = await started();
    port.replies.push(() => command("x", {turn: turn("trn_p", {state: "cancelled_before_submit"})}));
    port.replies.push(() => command("c", page([])));
    expect(await controller.cancel("trn_p")).toBe(true);
    expect(port.calls[1]).toEqual({operation: "worker.message-cancel", fields: {turn_id: "trn_p"}});
    expect(controller.current().actions).toEqual({});
  });
  it("sends an uncertain message again with a new key, or discards it", async () => {
    const {controller, port} = await started();
    port.replies.push(() => command("x", {turn: turn("trn_new")}));
    port.replies.push(() => command("c", page([])));
    expect(await controller.resend("trn_u")).toBe(true);
    expect(port.calls[1]).toEqual({operation: "worker.message-resend", fields: {turn_id: "trn_u", idempotency_key: "key-1"}});
    port.replies.push(() => command("x", {turn: turn("trn_u")}));
    port.replies.push(() => command("c", page([])));
    expect(await controller.discard("trn_u")).toBe(true);
    expect(port.calls.at(-2)).toEqual({operation: "worker.message-discard", fields: {turn_id: "trn_u"}});
  });
  describe("steering the head message", () => {
    const refused = (code: string, summary = "manager's words") => () => command("x", {}, {state: "failed", terminal_code: code, terminal_summary: summary, result: undefined});
    it("sends the turn with a fresh key each attempt and refreshes when it is accepted", async () => {
      const {controller, port} = await started();
      port.replies.push(() => command("x", {turn: turn("trn_p", {state: "submitted", delivery: "admitted", steered_into: "n1"}), steered_into: "n1"}));
      port.replies.push(() => command("c", page([])));
      expect(await controller.steer("trn_p")).toBe("accepted");
      expect(port.calls[1]).toEqual({operation: "worker.message-steer", fields: {turn_id: "trn_p", idempotency_key: "key-1"}});
      expect(controller.current().actions).toEqual({});
      port.replies.push(refused("steer_missed")); port.replies.push(() => command("c", page([])));
      await controller.steer("trn_p");
      expect(port.calls.filter((call) => call.operation === "worker.message-steer").map((call) => call.fields.idempotency_key)).toEqual(["key-1", "key-2"]);
    });
    it("a missed steer shows the exact notice and the message stays to run next", async () => {
      const {controller, port} = await started();
      port.replies.push(refused("steer_missed", "something else")); port.replies.push(() => command("c", page([])));
      expect(await controller.steer("trn_p")).toBe("missed");
      expect(controller.current().actions.trn_p).toEqual({busy: false, error: steerMissedNotice});
      expect(steerMissedNotice).toBe("The turn ended first; it will run next");
    });
    it("a stale capability or a non-head message says Steer isn't available now and asks for a fresh summary", async () => {
      for (const code of ["steer_not_offered", "not_steerable"]) {
        const {controller, port} = await started();
        port.replies.push(refused(code)); port.replies.push(() => command("c", page([])));
        expect(await controller.steer("trn_p")).toBe("stale");
        expect(controller.current().actions.trn_p).toEqual({busy: false, error: steerUnavailableNotice});
      }
      expect(steerUnavailableNotice).toBe("Steer isn't available now");
    });
    it("reports a claim by the pump and a lost reply without sending twice", async () => {
      const {controller, port} = await started();
      port.replies.push(refused("delivering")); port.replies.push(() => command("c", page([])));
      expect(await controller.steer("trn_p")).toBe("failed");
      expect(controller.current().actions.trn_p?.error).toBe("This message is already being delivered.");
      port.replies.push(new TransportResponseLostError(new Error("x"))); port.replies.push(() => command("c", page([])));
      expect(await controller.steer("trn_q")).toBe("failed");
      expect(port.discarded).toBe(1);
      expect(controller.current().actions.trn_q?.error).toMatch(/Check the conversation/);
    });
    it("refuses a second steer of the same message while one is in flight", async () => {
      const {controller, port} = await started();
      let release!: () => void;
      port.replies.push(() => new Promise<ServiceCommand>((resolve) => { release = () => resolve(command("x", {turn: turn("trn_p")})); }));
      const first = controller.steer("trn_p");
      expect(await controller.steer("trn_p")).toBe("busy");
      port.replies.push(() => command("c", page([])));
      release(); expect(await first).toBe("accepted");
    });
  });
  it("shows the manager's refusal on the message and refreshes to the truth", async () => {
    const {controller, port} = await started();
    port.replies.push(() => command("x", {}, {state: "failed", terminal_code: "not_cancellable", terminal_summary: "only a message that is still waiting can be cancelled", result: undefined}));
    port.replies.push(() => command("c", page([])));
    expect(await controller.cancel("trn_p")).toBe(false); await settle();
    expect(controller.current().actions.trn_p).toEqual({busy: false, error: "only a message that is still waiting can be cancelled"});
    controller.dismissActionError("trn_p");
    expect(controller.current().actions).toEqual({});
  });
  it("tells the owner to check the conversation when an action's reply is lost", async () => {
    const {controller, port} = await started();
    port.replies.push(new TransportResponseLostError(new Error("x")));
    port.replies.push(() => command("c", page([])));
    expect(await controller.discard("trn_u")).toBe(false); await settle();
    expect(port.discarded).toBe(1);
    expect(controller.current().actions.trn_u?.error).toMatch(/Check the conversation/);
  });
});

describe("the last-turn fact", () => {
  const now = Date.parse("2026-10-18T10:05:00Z");
  const ended = (disposition: string, extra: Partial<LogTurn> = {}) => ({turn: turn("trn_l", {disposition, ended_at: "2026-10-18T10:03:00Z", ...extra})});
  it("tells an ended turn with its room actions and age", () => {
    expect(lastTurnFact({...ended("completed"), actions: {sent: [], acknowledged: []}}, now)).toEqual({text: "Last turn ended · no room action · 2 min ago", warn: false});
    expect(lastTurnFact({...ended("completed"), actions: {sent: [{messageID:"m1",channelID:"c"}], acknowledged: [{messageID:"m2"},{messageID:"m3"},{messageID:"m4"}]}}, now)?.text).toBe("Last turn ended · sent 1, acknowledged 3 · 2 min ago");
  });
  it("still tells the turn when room actions could not be read", () => {
    expect(lastTurnFact(ended("completed"), now)?.text).toBe("Last turn ended · 2 min ago");
  });
  it("warns for failed, timed out and connection lost, and words the rest", () => {
    for (const [disposition, word] of [["failed", "failed"], ["timed_out", "timed out"], ["connection_lost", "lost its connection"]]) {
      expect(lastTurnFact(ended(disposition), now), disposition).toEqual({text: `Last turn ${word} · 2 min ago`, warn: true});
    }
    expect(lastTurnFact(ended("cancelled"), now)).toMatchObject({text: "Last turn cancelled · 2 min ago", warn: false});
    expect(lastTurnFact(ended("unmapped"), now)).toMatchObject({warn: false});
  });
  it("says nothing for a running, waiting or missing turn", () => {
    expect(lastTurnFact(undefined, now)).toBeUndefined();
    expect(lastTurnFact({turn: turn("t", {state: "submitted", ended_at: undefined})}, now)).toBeUndefined();
    expect(lastTurnFact({turn: turn("t", {state: "pending", ended_at: undefined})}, now)).toBeUndefined();
  });
  const bindingOf = (extra: Partial<WorkerBindingSummary> = {}) => ({binding_id: BINDING, member_id: "mem_w", revision: 1, updated_at: T0, turn_state: "idle", ...extra}) as WorkerBindingSummary;
  const roomActionsTransport = (pages: Array<unknown | Error>) => {
    const paths: string[] = [];
    const transport = {async fetchJSON(path: string) { paths.push(path); const next = pages.shift(); if (next instanceof Error) throw next; return next; }} as unknown as RoomTransport;
    return {transport, paths};
  };
  it("pages room actions to completion and preserves message identities", async () => {
    const {transport, paths} = roomActionsTransport([
      {sent:[{message_id:"m1",channel_id:"c1"}],acknowledged:[{message_id:"m2"}],has_more:true,next_cursor:"next page"},
      {sent:[{message_id:"m3",channel_id:"c2"}],acknowledged:[],has_more:false,next_cursor:null}
    ]);
    await expect(fetchRoomActions(transport,"mem_w",T0,"2026-10-18T10:01:00Z")).resolves.toEqual({
      sent:[{messageID:"m1",channelID:"c1"},{messageID:"m3",channelID:"c2"}],acknowledged:[{messageID:"m2"}]
    });
    expect(paths[1]).toContain("&cursor=next%20page");
  });
  it("retries a failed room-action read on the next pass only, and never re-reads a success", async () => {
    const port = new FakePort();
    const {transport, paths} = roomActionsTransport([new Error("offline"), {sent: [{message_id: "m1", channel_id: "c1"}], acknowledged: [], has_more: false, next_cursor: null}]);
    const controller = new ConversationController(port, BINDING, new FakeClock(), () => "key", "mem_w", transport);
    for (let index = 0; index < 4; index++) port.replies.push(() => command("c", page([entry(T0)])));
    const key = entryKey(entry(T0));
    await controller.refresh(); await settle();
    expect(paths).toHaveLength(1);
    expect(controller.current().roomActions).toEqual({});
    await controller.refresh(); await settle();
    expect(paths).toHaveLength(2);
    expect(controller.current().roomActions[key]).toEqual({sent: [{messageID: "m1", channelID: "c1"}], acknowledged: []});
    await controller.refresh(); await settle();
    expect(paths).toHaveLength(2);
  });
  it("flags a turn whose room actions could not be read, and Retry reads that turn's window once more (AT-144 D2 #9)", async () => {
    const warn = vi.spyOn(console, "warn").mockImplementation(() => undefined);
    const port = new FakePort();
    const {transport, paths} = roomActionsTransport([new Error("offline"), {sent: [], acknowledged: [{message_id: "m1"}], has_more: false, next_cursor: null}]);
    const controller = new ConversationController(port, BINDING, new FakeClock(), () => "key", "mem_w", transport);
    port.replies.push(() => command("c", page([entry(T0)])));
    const key = entryKey(entry(T0));
    await controller.refresh(); await settle();
    expect(controller.current().roomActionFailures).toEqual({[key]: true});
    expect(controller.current().roomActions).toEqual({});
    await controller.retryRoomActions(key);
    expect(paths).toHaveLength(2);
    expect(controller.current().roomActions[key]).toEqual({sent: [], acknowledged: [{messageID: "m1"}]});
    expect(controller.current().roomActionFailures).toEqual({});
    warn.mockRestore();
  });
  it("never has two reads in flight for one entry", async () => {
    const port = new FakePort();
    let release!: (value: unknown) => void;
    const paths: string[] = [];
    const transport = {fetchJSON(path: string) { paths.push(path); return new Promise((resolve) => { release = resolve; }); }} as unknown as RoomTransport;
    const controller = new ConversationController(port, BINDING, new FakeClock(), () => "key", "mem_w", transport);
    for (let index = 0; index < 2; index++) port.replies.push(() => command("c", page([entry(T0)])));
    await controller.refresh(); await settle();
    await controller.refresh(); await settle();
    expect(paths).toHaveLength(1);
    release({sent: [], acknowledged: [], has_more: false, next_cursor: null});
    await settle();
    expect(controller.current().roomActions[entryKey(entry(T0))]).toEqual({sent: [], acknowledged: []});
  });
  it("reads the newest turn once per binding change, with its room actions", async () => {
    const port = new FakePort();
    const {transport, paths} = roomActionsTransport([{sent: [], acknowledged: [{message_id:"m1"},{message_id:"m2"}], has_more: false, next_cursor: null}]);
    const store = new LastTurnStore(port, transport);
    port.replies.push(() => command("t", {binding_id: BINDING, turns: [turn("trn_l")], next_cursor: null}));
    store.observe(bindingOf()); store.observe(bindingOf());
    await settle(); await settle();
    expect(port.calls).toEqual([{operation: "worker.turns", fields: {binding_id: BINDING, limit: 1}}]);
    expect(paths).toEqual([`/api/v1/members/mem_w/room-actions?from_us=${Date.parse(T0) * 1000}&to_us=${Date.parse("2026-10-18T10:01:00Z") * 1000}&limit=100`]);
    expect(store.get(BINDING)?.actions).toEqual({sent: [], acknowledged: [{messageID:"m1"},{messageID:"m2"}]});
    port.replies.push(() => command("t", {turns: [turn("trn_m", {state: "submitted", ended_at: undefined})], next_cursor: null}));
    store.observe(bindingOf({revision: 2, turn_state: "working"}));
    await settle(); await settle();
    expect(store.get(BINDING)?.turn.turn_id).toBe("trn_m");
  });
  it("coalesces 100 rapid triggers into one in-flight read and one deferred read at ten seconds",async()=>{const port=new FakePort();const first=(()=>{let resolve!:(value:ServiceCommand)=>void;const promise=new Promise<ServiceCommand>(accept=>resolve=accept);return{promise,resolve};})();const timers:Array<{run:()=>void;delay:number;cancelled:boolean}>=[];const transport={fetchJSON:async()=>({sent:[],acknowledged:[],has_more:false,next_cursor:null}),later(run:()=>void,delay:number){timers.push({run,delay,cancelled:false});return timers.length-1;},cancelLater(handle:number){timers[handle].cancelled=true;}} as unknown as RoomTransport;const now=vi.spyOn(Date,"now").mockReturnValue(1_000_000);const store=new LastTurnStore(port,transport);port.replies.push(()=>first.promise,()=>command("t",{turns:[turn("second",{state:"submitted",ended_at:undefined})],next_cursor:null}));store.observe(bindingOf());for(let index=0;index<100;index++)store.trigger(BINDING);expect(port.calls).toHaveLength(1);first.resolve(command("t",{turns:[turn("first",{state:"submitted",ended_at:undefined})],next_cursor:null}));for(let index=0;index<12;index++)await Promise.resolve();const timer=timers.find((candidate)=>!candidate.cancelled)!;expect(timer.delay).toBe(10_000);now.mockReturnValue(1_010_000);timer.run();for(let index=0;index<12;index++)await Promise.resolve();expect(port.calls).toHaveLength(2);expect(store.get(BINDING)?.turn.turn_id).toBe("second");now.mockRestore();});
  it("stop cancels deferred work and retire rejects an older completion after the binding returns",async()=>{const port=new FakePort();const timers:Array<{run:()=>void;cancelled:boolean}>=[];const transport={later(run:()=>void){timers.push({run,cancelled:false});return timers.length-1;},cancelLater(handle:number){timers[handle].cancelled=true;},fetchJSON:async()=>({sent:[],acknowledged:[],has_more:false,next_cursor:null})} as unknown as RoomTransport;const late=(()=>{let resolve!:(value:ServiceCommand)=>void;const promise=new Promise<ServiceCommand>(accept=>resolve=accept);return{promise,resolve};})();port.replies.push(()=>late.promise,()=>command("t",{turns:[turn("new",{state:"submitted",ended_at:undefined})],next_cursor:null}));const store=new LastTurnStore(port,transport);store.observe(bindingOf());store.retire(BINDING);store.observe(bindingOf({revision:2}));await Promise.resolve();await Promise.resolve();late.resolve(command("t",{turns:[turn("old",{state:"submitted",ended_at:undefined})],next_cursor:null}));await Promise.resolve();await Promise.resolve();expect(store.get(BINDING)?.turn.turn_id).toBe("new");store.trigger(BINDING);store.stop();for(const timer of timers.filter(item=>!item.cancelled))timer.run();expect(port.calls).toHaveLength(2);expect(store.get(BINDING)).toBeUndefined();});
  it("keeps the earlier fact when a read fails, and shows no room action fact when that read fails", async () => {
    const port = new FakePort();
    const {transport} = roomActionsTransport([new Error("offline")]);
    const store = new LastTurnStore(port, transport);
    port.replies.push(() => command("t", {turns: [turn("trn_l")], next_cursor: null}));
    store.observe(bindingOf());
    await settle(); await settle();
    expect(store.get(BINDING)).toMatchObject({turn: {turn_id: "trn_l"}, actions: undefined});
    port.replies.push(new TransportResponseLostError(new TypeError("offline"), true));
    store.observe(bindingOf({revision: 2}));
    await settle(); await settle();
    expect(store.get(BINDING)?.turn.turn_id).toBe("trn_l");
  });
});
