import {renderToStaticMarkup} from "react-dom/server";
import {describe, expect, it} from "vitest";
import {correlateBindings, decodeBindingSummary, inspectedPauseAdapter, managerArguments, managerConfirmation, managerOperation, managerOperationIDs, managerOutdated, managerService, mergeCommands, RuntimeController, synchronizeBindingFields} from "./runtime";
import {canAttemptWorkerLaunch, CommandHistory, RuntimeSections, supportedWorkerHarnesses} from "./runtime-ui";
import type {RoomController} from "./state";
import {TransportResponseLostError, type EventSourceLike, type RoomTransport} from "./transport";
import type {PluginStatus, ServiceCommand, ServiceOperation, ServiceView, WorkerBindingSummary} from "./types";

class RuntimeTransport implements RoomTransport {
  calls: Array<{path: string; init?: RequestInit}> = [];
  timers: Array<{callback: () => void; delay: number; cancelled: boolean}> = [];
  postResults: unknown[] = [];
  commandResults = new Map<string, Array<ServiceCommand|Promise<ServiceCommand>>>();
  visibleCommands: ServiceCommand[] = [];
  nextBefore: number|null = null;
  constructor(public plugins: PluginStatus[], public services: ServiceView[]) {}
  async fetchJSON<T>(path: string, init?: RequestInit): Promise<T> {
    this.calls.push({path, init});
    if (path === "/api/v1/plugins") return {plugins: this.plugins} as T;
    if (path === "/api/v1/services") return {services: this.services} as T;
    if (path.startsWith("/api/v1/service-commands?") ) return {commands: this.visibleCommands, through_creation_sequence: 0, has_more: this.nextBefore!==null, next_before_creation_sequence:this.nextBefore} as T;
    if (/^\/api\/v1\/services\/[^/]+\/commands$/.test(path) && init?.method === "POST") {
      const result = this.postResults.shift(); if (result instanceof Error) throw result; if (!result) throw new Error("unexpected command post"); return result as T;
    }
    if (path.startsWith("/api/v1/service-commands/")) {
      const id = path.slice("/api/v1/service-commands/".length); const values = this.commandResults.get(id) ?? []; const command = values.shift(); if (!command) throw new Error(`missing ${id}`); return {command:await command} as T;
    }
    if (path.startsWith("/api/v1/plugins/") && (init?.method === "POST" || init?.method === "PUT")) return {} as T;
    throw new Error(`unexpected ${path}`);
  }
  events(): EventSourceLike { throw new Error("unused"); }
  later(callback: () => void, delay: number): number { this.timers.push({callback, delay, cancelled: false}); return this.timers.length - 1; }
  cancelLater(handle: number): void { this.timers[handle].cancelled = true; }
  run(delay: number): void { const item = this.timers.find((timer) => timer.delay === delay && !timer.cancelled); if (!item) throw new Error(`no ${delay} timer`); item.cancelled = true; item.callback(); }
}

const now = "2026-01-01T00:00:00Z";
const operation = (id: string, destructive = false): ServiceOperation => ({id, version: 1, description: id, destructive, allowed_callers: ["operator"], input_schema: {type: "object"}, result_schema: {type: "object"}});
const plugin = (enabled = true): PluginStatus => ({state: enabled ? "active" : "registered", plugin_id: "teamup.session-manager", component_kind: "service", service_id: "svc_manager", enabled, enablement_revision: enabled ? 1 : undefined, restart_needed: false, managed_adapters: []});
const service = (overrides: Partial<ServiceView> = {}): ServiceView => ({service_id: "svc_manager", plugin_id: "teamup.session-manager", enablement_revision: 1, runtime_state: "running", availability: "ready", fresh: true, operations: managerOperationIDs.map((id) => ({...operation(id, ["worker.spawn", "worker.enroll", "worker.configure", "worker.clear", "worker.compact", "controller.acquire", "controller.release", "controller.pause", "controller.stop-task"].includes(id)), version: id === "worker.enroll" ? 4 : id === "worker.spawn" ? 3 : 1})), ...overrides});
const command = (id: string, state: ServiceCommand["state"], result?: Record<string, unknown>): ServiceCommand => ({creation_sequence: Number(id.replace(/\D/g, "")) || 1, command_id: id, service_id: "svc_manager", operation_id: "worker.list", operation_version: 1, destructive: false, arguments: {}, requester_role: "operator", state, revision: state === "accepted" ? 1 : 2, created_at: now, updated_at: now, ...(result ? {result} : {})});
const binding = (id: string, memberID: string): WorkerBindingSummary => ({binding_id: id, origin_command_id: "cmd_origin", revision: 1, binding_state: "managed", pause_state: "none", profile_id: "default", member_id: memberID, conversation_state: "available", controller_state: "ready", turn_state: "idle", attachment_state: "online", availability_code: "ready", availability_observed_at: now, created_at: now, updated_at: now, last_acquired_at: null, last_released_at: null, last_online_at: now, last_failure_at: null});
const settle = async () => { for (let index = 0; index < 16; index++) await Promise.resolve(); };
function deferred<T>() { let resolve!: (value: T) => void; const promise = new Promise<T>((accept) => { resolve = accept; }); return {promise, resolve}; }

it("caps command memory at the newest 500 while retaining referenced rows",()=>{const rows=Array.from({length:600},(_,index)=>({...command(`cmd_${index+1}`,"succeeded"),creation_sequence:index+1}));const merged=mergeCommands([],rows,new Set(["cmd_1"]));expect(merged).toHaveLength(501);expect(merged[0].creation_sequence).toBe(600);expect(merged.some(value=>value.command_id==="cmd_1")).toBe(true);});

it("loads one newest descending page, then refreshes forward from the highest held sequence",async()=>{const transport=new RuntimeTransport([],[]);transport.visibleCommands=[{...command("cmd_9","succeeded"),creation_sequence:9}];const controller=new RuntimeController(transport);await controller.open();expect(transport.calls.some(call=>call.path==="/api/v1/service-commands?order=desc&limit=200")).toBe(true);await controller.refresh();expect(transport.calls.some(call=>call.path==="/api/v1/service-commands?after_creation_sequence=9&limit=100")).toBe(true);controller.close();});

it("starts every reopen with one descending page and pages Diagnostics backward",async()=>{const transport=new RuntimeTransport([],[]);transport.visibleCommands=[{...command("cmd_9","succeeded"),creation_sequence:9}];transport.nextBefore=8;const controller=new RuntimeController(transport);await controller.open();await controller.loadOlderCommands();expect(transport.calls.some(call=>call.path==="/api/v1/service-commands?order=desc&before_creation_sequence=8&limit=200")).toBe(true);controller.close();await controller.open();expect(transport.calls.filter(call=>call.path==="/api/v1/service-commands?order=desc&limit=200")).toHaveLength(2);controller.close();});

describe("service command event reads",()=>{
  it("does one authoritative GET for terminal and unknown events",async()=>{const transport=new RuntimeTransport([],[]);transport.visibleCommands=[command("cmd_1","accepted")];const controller=new RuntimeController(transport);controller.setEventStreamConnected(true);await controller.open();transport.commandResults.set("cmd_1",[command("cmd_1","succeeded")]);transport.commandResults.set("cmd_2",[command("cmd_2","succeeded")]);controller.serviceCommandEvent("service.command.succeeded","cmd_1");controller.serviceCommandEvent("service.command.succeeded","cmd_2");await settle();expect(transport.calls.filter(call=>/^\/api\/v1\/service-commands\/cmd_[12]$/.test(call.path))).toHaveLength(2);controller.close();});
  it("a forced command is terminal: its event reads it once and the waiter sees the final state",async()=>{const transport=new RuntimeTransport([],[]);transport.visibleCommands=[command("cmd_1","accepted")];const controller=new RuntimeController(transport);controller.setEventStreamConnected(true);await controller.open();transport.commandResults.set("cmd_1",[command("cmd_1","forced")]);controller.serviceCommandEvent("service.command.forced","cmd_1");await settle();expect(transport.calls.filter(call=>/^\/api\/v1\/service-commands\/cmd_1$/.test(call.path))).toHaveLength(1);expect(controller.current().commands.find(item=>item.command_id==="cmd_1")?.state).toBe("forced");controller.close();});
  it("coalesces events during an exact GET into one dirty follow-up",async()=>{const transport=new RuntimeTransport([],[]);const held=deferred<ServiceCommand>();transport.visibleCommands=[command("cmd_1","accepted")];transport.commandResults.set("cmd_1",[held.promise,command("cmd_1","succeeded")]);const controller=new RuntimeController(transport);controller.setEventStreamConnected(true);await controller.open();controller.serviceCommandEvent("service.command.succeeded","cmd_1");controller.serviceCommandEvent("service.command.succeeded","cmd_1");controller.serviceCommandEvent("service.command.succeeded","cmd_1");expect(transport.calls.filter(call=>call.path.endsWith("/cmd_1"))).toHaveLength(1);held.resolve(command("cmd_1","dispatched"));await settle();expect(transport.calls.filter(call=>call.path.endsWith("/cmd_1"))).toHaveLength(2);controller.close();});
  it("has no command timer loop while connected, even with stuck commands",async()=>{const transport=new RuntimeTransport([],[]);transport.visibleCommands=Array.from({length:50},(_,index)=>command(`cmd_${index+1}`,"dispatched"));const controller=new RuntimeController(transport);controller.setEventStreamConnected(true);await controller.open();transport.run(30000);await settle();expect(transport.calls.filter(call=>/^\/api\/v1\/service-commands\/cmd_/.test(call.path))).toHaveLength(0);expect(transport.timers.filter(timer=>!timer.cancelled&&(timer.delay===5000||timer.delay===10000))).toHaveLength(0);controller.close();});
  it("limits disconnected fallback to four and cancels repeats on reconnect",async()=>{const transport=new RuntimeTransport([],[]);const held=Array.from({length:6},()=>deferred<ServiceCommand>());transport.visibleCommands=held.map((_,index)=>command(`cmd_${index+1}`,"dispatched"));held.forEach((read,index)=>transport.commandResults.set(`cmd_${index+1}`,[read.promise]));const controller=new RuntimeController(transport);controller.setEventStreamConnected(true);await controller.open();controller.setEventStreamConnected(false);for(let index=0;index<6;index++)transport.run(5000);await settle();expect(transport.calls.filter(call=>/^\/api\/v1\/service-commands\/cmd_/.test(call.path))).toHaveLength(4);controller.setEventStreamConnected(true);held.forEach((read,index)=>read.resolve(command(`cmd_${index+1}`,"dispatched")));await settle();expect(transport.timers.filter(timer=>!timer.cancelled&&timer.delay===5000)).toHaveLength(0);controller.close();});
  it("tracks a nonterminal command fetched while disconnected",async()=>{const transport=new RuntimeTransport([],[]);transport.visibleCommands=[command("cmd_1","succeeded")];const controller=new RuntimeController(transport);controller.setEventStreamConnected(true);await controller.open();controller.setEventStreamConnected(false);transport.visibleCommands=[command("cmd_1","succeeded"),command("cmd_2","dispatched")];transport.commandResults.set("cmd_2",[command("cmd_2","succeeded")]);await controller.refresh();transport.run(5000);await settle();expect(transport.calls.filter(call=>call.path.endsWith("/cmd_2"))).toHaveLength(1);controller.close();});
  it("tracks initial nonterminal commands when the page opens disconnected",async()=>{const transport=new RuntimeTransport([],[]);transport.visibleCommands=[command("cmd_1","dispatched")];transport.commandResults.set("cmd_1",[command("cmd_1","succeeded")]);const controller=new RuntimeController(transport);await controller.open();transport.run(5000);await settle();expect(transport.calls.filter(call=>call.path.endsWith("/cmd_1"))).toHaveLength(1);controller.close();});
});

it("keeps the steer capability only as a strict boolean, so anything else is not offered", () => {
  const worker = binding("bnd_1", "mem_a");
  expect(decodeBindingSummary({...worker, conversation_capabilities: {steer: true}})?.conversation_capabilities).toEqual({steer: true});
  expect(decodeBindingSummary({...worker, conversation_capabilities: {steer: false, extra: 1}})?.conversation_capabilities).toEqual({steer: false});
  for (const bad of [{steer: "true"}, {steer: 1}, {}, null, "yes", []]) expect(decodeBindingSummary({...worker, conversation_capabilities: bad})?.conversation_capabilities).toBeUndefined();
  expect(decodeBindingSummary(worker)?.conversation_capabilities).toBeUndefined();
});

it("decodes optional effective settings and drops malformed observations", () => {
  const worker = binding("bnd_1", "mem_a");
  expect(decodeBindingSummary(worker)?.effective_settings).toBeUndefined();
  expect(decodeBindingSummary({...worker, effective_settings: {model: "gpt-6.1", reasoning_effort: "high", observed_at: now}})?.effective_settings)
    .toEqual({model: "gpt-6.1", reasoning_effort: "high", observed_at: now});
  for (const effective_settings of [null, {}, {model: "", reasoning_effort: null, observed_at: now},
    {model: "gpt-6.1", reasoning_effort: null, observed_at: "not-a-time"},
    {model: "gpt-6.1", reasoning_effort: "high", observed_at: now, sandbox: "workspace-write"}]) {
    expect(decodeBindingSummary({...worker, effective_settings})?.effective_settings).toBeUndefined();
  }
});

it("decodes only bounded process summaries from worker.list",()=>{
 const worker=binding("bnd_1","mem_a"),summary={processes:2,unclassified:1,helpers:3,scanned_at:now,scan_age_seconds:31,stale_after_seconds:90,oldest_non_helper:{argv0:"node",elapsed_seconds:50}};
 expect(decodeBindingSummary({...worker,process_summary:summary})?.process_summary).toEqual(summary);
 expect(decodeBindingSummary({...worker,process_summary:{...summary,processes:-1}})?.process_summary).toBeUndefined();
});

describe("manager catalog and exact operation shapes", () => {
  it("requires enabled fresh ready operator worker.list and exact operation versions", () => {
    expect(managerService([plugin()], [service()])?.service_id).toBe("svc_manager");
    expect(managerService([plugin(false)], [service()])).toBeUndefined();
    expect(managerService([plugin()], [service({fresh: false})])).toBeUndefined();
    expect(managerService([plugin()], [service({availability: "stale"})])).toBeUndefined();
    expect(managerService([plugin()], [service({enablement_revision: 2})])).toBeUndefined();
    expect(managerOperation(service({operations: [{...operation("worker.spawn"), version: 1}]}), "worker.spawn")).toBeUndefined();
    expect(managerOperation(service(), "worker.enroll")?.version).toBe(4);
    expect(managerOperation(service({operations: [{...operation("worker.enroll"), version: 2}]}), "worker.enroll")).toBeUndefined();
  });

  it("builds worker spawn v2 and exact enrollment v3 arguments including inspect XOR", () => {
    expect(managerArguments("worker.spawn-options", {})).toEqual({});
    expect(managerArguments("worker.spawn", {harness_id: "codex", model: "luna"})).toEqual({harness_id: "codex", model: "luna"});
    expect(managerArguments("worker.enroll", {harness_id: "codex", profile_id: "default", native_conversation_id: "00000000-0000-7000-8000-000000000002"})).toEqual({harness_id: "codex", profile_id: "default", native_conversation_id: "00000000-0000-7000-8000-000000000002"});
    expect(managerArguments("worker.list", {limit: 100, cursor: "next"})).toEqual({limit: 100, cursor: "next"});
    expect(managerArguments("worker.processes", {binding_id:"bnd_x",fresh:true,limit:50,cursor:"scan-next"})).toEqual({binding_id:"bnd_x",fresh:true,limit:50,cursor:"scan-next"});
    expect(managerArguments("worker.inspect", {origin_command_id: "cmd_x"})).toEqual({origin_command_id: "cmd_x"});
    expect(() => managerArguments("worker.inspect", {binding_id: "bnd_x", origin_command_id: "cmd_x"})).toThrow("exactly one");
    expect(managerArguments("worker.configure-options", {binding_id: "bnd_x"})).toEqual({binding_id: "bnd_x"});
    expect(managerArguments("worker.configure", {binding_id: "bnd_x", expected_revision: 4, model: "luna", reasoning_effort: "low"})).toEqual({binding_id: "bnd_x", expected_revision: 4, model: "luna", reasoning_effort: "low"});
    expect(managerArguments("controller.acquire", {binding_id: "bnd_x", expected_revision: 4})).toEqual({binding_id: "bnd_x", expected_revision: 4});
    expect(managerArguments("controller.release", {binding_id: "bnd_x", expected_revision: 4})).toEqual({binding_id: "bnd_x", expected_revision: 4});
    expect(managerArguments("controller.pause", {binding_id: "bnd_x", expected_revision: 4})).toEqual({binding_id: "bnd_x", expected_revision: 4});
    expect(managerArguments("controller.stop-task", {binding_id: "bnd_x", expected_revision: 4})).toEqual({binding_id: "bnd_x", expected_revision: 4});
    for (const id of ["worker.clear", "worker.compact"] as const) {
      expect(managerOperation(service(), id)).toMatchObject({version: 1, destructive: true});
      expect(managerOperation(service({operations: [{...operation(id, true), version: 2}]}), id)).toBeUndefined();
      expect(managerOperation(service({operations: [operation(id, false)]}), id)).toBeUndefined();
      expect(managerArguments(id, {binding_id: "bnd_x", expected_revision: "4", model: "ignored"})).toEqual({binding_id: "bnd_x", expected_revision: 4});
      expect(() => managerArguments(id, {binding_id: "bnd_x", expected_revision: 0})).toThrow("positive binding revision");
    }
  });

  it("shows Claude for spawning but excludes it from exact enrollment", () => {
    const options = {observed_at: now, harnesses: ["codex", "claude", "copilot", "opencode"].map((harness_id) => ({harness_id, availability_code: "ready", reason: null, model_selection: "catalog" as const, default_model: null, default_reasoning_effort: null, models: []}))};
    const spawn = operation("worker.spawn");
    const enroll = {...operation("worker.enroll"), input_schema: {properties: {harness_id: {enum: ["codex", "copilot", "opencode"]}}}};
    expect(supportedWorkerHarnesses(spawn, options).map((entry) => entry.harness_id)).toContain("claude");
    expect(supportedWorkerHarnesses(enroll, options).map((entry) => entry.harness_id)).toEqual(["codex", "copilot", "opencode"]);
  });

  it("does not deadlock managed setup on a read-only catalog prerequisite", () => {
    const choice = {harness_id: "codex", availability_code: "setup_required", reason: "Teamup hook is not installed", model_selection: "catalog" as const,
      default_model: null, default_reasoning_effort: null, models: [{model: "gpt-5.6-luna", reasoning_efforts: ["low"]}]};
    expect(canAttemptWorkerLaunch(choice)).toBe(true);
    expect(canAttemptWorkerLaunch({...choice, model_selection: "unavailable", models: []})).toBe(false);
    expect(canAttemptWorkerLaunch({...choice, model_selection: "unavailable", availability_code: "unverified", models: []})).toBe(true);
  });

  it("names destructive effect and owner while preserving unknown provenance", () => {
    expect(managerConfirmation(operation("controller.release", true), service())).toContain("release the native conversation");
    expect(managerConfirmation(operation("controller.pause", true), service())).toContain("current task is not interrupted");
    expect(managerConfirmation(operation("controller.stop-task", true), service())).toContain("Codex to confirm");
    expect(managerConfirmation(operation("controller.release", true), service())).toContain("teamup.session-manager (svc_manager)");
    const correlated = correlateBindings([binding("bnd_1", "mem_a")], ["mem_a", "mem_b"]);
    expect(correlated.byMember.get("mem_a")?.binding_id).toBe("bnd_1");
    expect(correlated.unknownMemberIDs).toEqual(["mem_b"]);
  });

	it("advances operation fields to the latest binding revision without discarding edits", () => {
		expect(synchronizeBindingFields({binding_id: "bnd_old", expected_revision: "3", model: "luna"}, {...binding("bnd_1", "mem_a"), revision: 4}))
			.toEqual({binding_id: "bnd_1", expected_revision: "4", model: "luna"});
	});

  it("requires an exact current inspection before identifying a Pause adapter", () => {
    const current = binding("bnd_1", "mem_a");
    const inspected = {...command("cmd_8", "succeeded", {binding_id: current.binding_id, revision: current.revision, adapter_id: "codex-app-server"}), operation_id: "worker.inspect"};
    expect(inspectedPauseAdapter(current, [inspected], "svc_manager")).toBe("codex-app-server");
    expect(inspectedPauseAdapter({...current, revision: 2}, [inspected], "svc_manager")).toBeUndefined();
    expect(inspectedPauseAdapter(current, [{...inspected, service_id: "svc_old"}], "svc_manager")).toBeUndefined();
  });
});

describe("managed Pause controls", () => {
  const renderBinding = (worker: WorkerBindingSummary, inspections: ServiceCommand[] = [], manager = service()): string => {
    const runtime = {current: () => ({open: true, loading: false, loaded: true, plugins: [plugin()], services: [manager], commands: inspections, bindings: [worker], provenanceKnown: true, admissionBusy: false, listRefreshing: false, pluginPending: {}}), subscribe: () => () => undefined};
    const room = {current: () => ({snapshot: {caller: {role: "operator"}, members: [{id: worker.member_id, kind: "agent", display_name: "Worker", presence: "offline", last_online_at: "2026-10-12T10:00:00Z",
      activity: {status: "idle", reason: null, observed_at: "2026-10-12T10:00:00Z", historical: true}}]}}), runtime} as unknown as RoomController;
    return ((renderToStaticMarkup(<RuntimeSections controller={room} part="plugins" />) + renderToStaticMarkup(<RuntimeSections controller={room} part="diagnostics" />)));
  };
  const inspected = (adapterID: string, worker: WorkerBindingSummary): ServiceCommand => ({...command("cmd_10", "succeeded", {binding_id: worker.binding_id, revision: worker.revision, adapter_id: adapterID}), operation_id: "worker.inspect"});

  it("shows Pause only after current Codex or Claude inspection without internal acquire/release controls", () => {
    const idle = binding("bnd_1", "mem_a");
    expect(renderBinding(idle)).not.toContain("Pause worker");
    expect(renderBinding(idle)).toContain("Inspect this binding to check whether Pause is supported.");
    expect(renderBinding(idle)).not.toContain("<legend>Release controller</legend>");
    expect(renderBinding(idle)).not.toContain("<legend>Resume worker</legend>");
    expect(renderBinding(idle, [inspected("codex-app-server", idle)])).not.toContain("Pause worker");
    expect(renderBinding(idle, [inspected("claude-stream-json", idle)])).not.toContain("Pause worker");
    expect(renderBinding(idle, [inspected("copilot-acp", idle)])).not.toContain("Pause worker");
    expect(renderBinding(idle, [inspected("opencode-service", idle)])).not.toContain("Pause worker");
    const working = {...idle, turn_state: "working"};
    const markup = renderBinding(working, [inspected("codex-app-server", working)]);
    expect(markup).not.toContain("Pause worker");
    expect(markup).not.toContain("<legend>Release controller</legend>");
    expect(markup).not.toContain("Stop task");
  });

  it("shows room presence and historical activity beside, not instead of, the manager facts", () => {
    const markup = renderBinding({...binding("bnd_1", "mem_a"), turn_state: "idle"});
    expect(markup).toContain("<dt>Presence</dt><dd>Offline · last online");
    expect(markup).toContain('<dt>Activity</dt><dd data-historical="true" title="Last observed state of an earlier session.">Idle</dd>');
    expect(markup).toContain("Turn: idle");
  });

  it("shows the prompt and eventual Pause states without claiming task interruption", () => {
    const active = binding("bnd_1", "mem_a");
    const pausing = {...active, pause_state: "pausing" as const, revision: 2};
    const paused = {...active, pause_state: "paused" as const, revision: 3, controller_state: "none"};
    const errored = {...active, pause_state: "error" as const, revision: 3};
    // Diagnostics says only the badge word for each state (UI round 2, B.4), never the old explanatory lines.
    expect(renderBinding(pausing)).toContain("<p>Pausing</p>");
    expect(renderBinding({...pausing, pause_state: "fencing" as const})).toContain("<p>Pausing</p>");
    expect(renderBinding(pausing)).not.toContain("wake-ups are paused");
    expect(renderBinding(pausing)).not.toContain("Pause worker");
    expect(renderBinding(paused)).toContain("<p>Paused</p>");
    expect(renderBinding(paused)).not.toContain("managed controller is released");
    expect(renderBinding({...paused, pause_state: "resuming" as const})).toContain("<p>Resuming</p>");
    expect(renderBinding({...paused, pause_state: "resuming" as const})).not.toContain("native input remains paused");
    expect(renderBinding(paused)).not.toContain("<legend>Resume worker</legend>");
    expect(renderBinding(paused)).not.toContain("<legend>Release controller</legend>");
    expect(renderBinding(errored)).toContain("<p>Paused</p>");
    expect(renderBinding(errored)).not.toContain("needs attention");
  });

  it("offers a separate Stop task only for an inspected Pausing and working Codex binding", () => {
    const active = binding("bnd_1", "mem_a");
    const pausing = {...active, pause_state: "pausing" as const, turn_state: "working", revision: 2};
    expect(renderBinding(pausing)).not.toContain("<legend>Stop task</legend>");
    expect(renderBinding(pausing, [inspected("codex-app-server", {...pausing, revision: 1})])).not.toContain("<legend>Stop task</legend>");
    expect(renderBinding(pausing, [inspected("claude-stream-json", pausing)])).not.toContain("<legend>Stop task</legend>");
    expect(renderBinding({...pausing, turn_state: "idle"}, [inspected("codex-app-server", {...pausing, turn_state: "idle"})])).not.toContain("<legend>Stop task</legend>");
    expect(renderBinding({...pausing, controller_state: "none"}, [inspected("codex-app-server", {...pausing, controller_state: "none"})])).not.toContain("<legend>Stop task</legend>");
    const markup = renderBinding(pausing, [inspected("codex-app-server", pausing)]);
    expect(markup).not.toContain("<legend>Stop task</legend>");
    expect(markup).not.toContain("<legend>Pause worker</legend>");
    expect(renderBinding({...pausing, pause_state: "paused"}, [inspected("codex-app-server", {...pausing, pause_state: "paused"})])).not.toContain("<legend>Stop task</legend>");
  });
});

describe("runtime command observation", () => {
  it.each(["worker.clear", "worker.compact"] as const)("%s preserves the exact request on a lost reply", async (operationID) => {
    const transport = new RuntimeTransport([plugin()], [service()]);
    const worker = binding("bnd_1", "mem_a");
    transport.postResults = [{command: command("cmd_1", "succeeded", {bindings: [worker], next_cursor: null})}];
    const controller = new RuntimeController(transport); await controller.open(); await settle();
    transport.postResults = [new TransportResponseLostError(), {command: {...command("cmd_2", "accepted"), operation_id: operationID, destructive: true}}];
    await expect(controller.submitWorkerAction(operationID, {binding_id: worker.binding_id, expected_revision: worker.revision})).rejects.toBeInstanceOf(TransportResponseLostError);
    await controller.retryUncertainCommand();
    const posts = transport.calls.filter(call => call.init?.method === "POST").slice(-2);
    expect(JSON.parse(String(posts[0].init?.body))).toEqual({operation_id: operationID, operation_version: 1, arguments: {binding_id: worker.binding_id, expected_revision: worker.revision}});
    expect(posts[1].init?.body).toBe(posts[0].init?.body);
    expect(new Headers(posts[1].init?.headers).get("Idempotency-Key")).toBe(new Headers(posts[0].init?.headers).get("Idempotency-Key"));
    controller.close();
  });

  it("accepts worker.list while dropping effective settings with undeclared fields", async () => {
    const transport = new RuntimeTransport([plugin()], [service()]);
    const worker = {...binding("bnd_1", "mem_a"), effective_settings: {
      model: "gpt-6.1", reasoning_effort: "high", observed_at: now, sandbox: "workspace-write",
    }};
    transport.postResults = [{command: command("cmd_1", "succeeded", {bindings: [worker], next_cursor: null})}];
    const controller = new RuntimeController(transport); await controller.open(); await settle();
    expect(controller.current().provenanceKnown).toBe(true);
    expect(controller.current().bindings).toHaveLength(1);
    expect(controller.current().bindings[0]?.effective_settings).toBeUndefined();
    controller.close();
  });

  it("rechecks retirement after the list resolves but before the waiting action resumes", async () => {
    const transport = new RuntimeTransport([plugin()], [service()]);
    const worker = binding("bnd_1", "mem_a");
    transport.postResults = [{command: command("cmd_1", "succeeded", {bindings: [worker], next_cursor: null})}];
    const controller = new RuntimeController(transport); await controller.open(); await settle();
    const oldRead = deferred<unknown>(); transport.postResults = [oldRead.promise];
    const list = controller.refreshWorkers(); await settle();
    const action = controller.submitWorkerAction("controller.acquire", {binding_id: worker.binding_id, expected_revision: worker.revision});
    const refused = expect(action).rejects.toThrow("view closed");
    const unsubscribe = controller.subscribe((state) => {
      if (state.open && !state.listRefreshing && state.waitingForList) controller.close();
    });
    oldRead.resolve({command: command("cmd_2", "succeeded", {bindings: [worker], next_cursor: null})});
    await list; await refused; await settle();
    expect(transport.calls.filter((call) => call.init?.method === "POST")).toHaveLength(2);
    unsubscribe(); controller.close();
  });

  it.each(["controller.acquire", "worker.remove"])("cancels a waiting action when an external %s invalidated its captured list", async (operationID) => {
    const transport = new RuntimeTransport([plugin()], [service()]);
    const worker = binding("bnd_1", "mem_a");
    transport.postResults = [{command: command("cmd_1", "succeeded", {bindings: [worker], next_cursor: null})}];
    const controller = new RuntimeController(transport); await controller.open(); await settle();
    const oldRead = deferred<unknown>();
    const newer = operationID === "worker.remove" ? [] : [{...worker, revision: 2}];
    transport.postResults = [oldRead.promise, {command: command("cmd_3", "succeeded", {bindings: newer, next_cursor: null})}];
    const list = controller.refreshWorkers(); await settle();
    const action = controller.submitWorkerAction("controller.acquire", {binding_id: worker.binding_id, expected_revision: worker.revision});
    const refused = expect(action).rejects.toThrow("This agent changed; choose again");
    transport.visibleCommands = [{...command("cmd_external2", "succeeded"), operation_id: operationID, arguments: {binding_id: worker.binding_id}}];
    await controller.refresh(); await settle();
    oldRead.resolve({command: command("cmd_2", "succeeded", {bindings: [worker], next_cursor: null})});
    await list; await refused; await settle();
    expect(controller.current().bindings).toEqual(newer);
    expect(controller.current().waitingForList).toBeUndefined();
    const posts = transport.calls.filter((call) => call.init?.method === "POST");
    expect(posts).toHaveLength(3);
    expect(posts.every((call) => JSON.parse(String(call.init?.body)).operation_id === "worker.list")).toBe(true);
    controller.close();
  });

  it("also waits when the warm list was admitted but its terminal result is still pending", async () => {
    const transport = new RuntimeTransport([plugin()], [service()]);
    const worker = binding("bnd_1", "mem_a");
    transport.postResults = [{command: command("cmd_1", "succeeded", {bindings: [worker], next_cursor: null})}];
    const controller = new RuntimeController(transport); await controller.open(); await settle();
    transport.postResults = [{command: command("cmd_2", "accepted")}, {command: {...command("cmd_3", "succeeded"), operation_id: "controller.acquire"}},
      {command: command("cmd_4", "succeeded", {bindings: [worker], next_cursor: null})}];
    await controller.refreshWorkers();
    const action = controller.submitWorkerAction("controller.acquire", {binding_id: worker.binding_id, expected_revision: worker.revision});
    await settle();
    expect(transport.calls.filter((call) => call.init?.method === "POST")).toHaveLength(2);
    transport.commandResults.set("cmd_2", [command("cmd_2", "succeeded", {bindings: [worker], next_cursor: null})]);
    transport.run(5000); await action; await settle();
    expect(transport.calls.filter((call) => call.init?.method === "POST" && JSON.parse(String(call.init.body)).operation_id === "controller.acquire")).toHaveLength(1);
    controller.close();
  });

  it("waits behind a warm list, then sends exactly one action with its clicked revision", async () => {
    const transport = new RuntimeTransport([plugin()], [service()]);
    const worker = binding("bnd_1", "mem_a");
    transport.postResults = [{command: command("cmd_1", "succeeded", {bindings: [worker], next_cursor: null})}];
    const controller = new RuntimeController(transport); await controller.open(); await settle();
    const read = deferred<unknown>();
    transport.postResults = [read.promise, {command: {...command("cmd_3", "succeeded"), operation_id: "controller.acquire"}},
      {command: command("cmd_4", "succeeded", {bindings: [worker], next_cursor: null})}];
    const list = controller.refreshWorkers(); await settle();
    expect(controller.current().listAdmissionBusy).toBe(true);
    const action = controller.submitWorkerAction("controller.acquire", {binding_id: worker.binding_id, expected_revision: worker.revision});
    await settle();
    expect(controller.current().waitingForList?.bindingID).toBe(worker.binding_id);
    await expect(controller.submitWorkerAction("controller.acquire", {binding_id: worker.binding_id, expected_revision: worker.revision})).rejects.toThrow("already waiting");
    await expect(controller.submitManager("worker.inspect", {binding_id: worker.binding_id})).rejects.toThrow("already waiting");
    expect(transport.calls.filter((call) => call.init?.method === "POST")).toHaveLength(2);
    read.resolve({command: command("cmd_2", "succeeded", {bindings: [worker], next_cursor: null})});
    await list; await action; await settle();
    const writes = transport.calls.filter((call) => call.init?.method === "POST" && JSON.parse(String(call.init.body)).operation_id === "controller.acquire");
    expect(writes).toHaveLength(1);
    expect(JSON.parse(String(writes[0].init?.body)).arguments).toEqual({binding_id: worker.binding_id, expected_revision: worker.revision});
    expect(controller.current().waitingForList).toBeUndefined();
    controller.close();
  });

  it.each(["changed", "removed", "uncertain", "closed", "failed"])("sends no waiting action after a %s list/view", async (outcome) => {
    const transport = new RuntimeTransport([plugin()], [service()]);
    const worker = binding("bnd_1", "mem_a");
    transport.postResults = [{command: command("cmd_1", "succeeded", {bindings: [worker], next_cursor: null})}];
    const controller = new RuntimeController(transport); await controller.open(); await settle();
    const read = deferred<unknown>(); transport.postResults = [read.promise];
    const list = controller.refreshWorkers(); await settle();
    const action = controller.submitWorkerAction("controller.acquire", {binding_id: worker.binding_id, expected_revision: worker.revision});
    const rejection = expect(action).rejects.toThrow(outcome === "changed" || outcome === "removed" ? "This agent changed" : outcome === "uncertain" ? "Resolve that exact request" : outcome === "closed" ? "view closed" : "refresh failed");
    if (outcome === "closed") controller.close();
    if (outcome === "uncertain") read.resolve(Promise.reject(new TransportResponseLostError()));
    else read.resolve({command: command("cmd_2", outcome === "failed" ? "failed" : "succeeded", {bindings: outcome === "removed" ? [] :
      [{...worker, revision: outcome === "changed" ? worker.revision + 1 : worker.revision}], next_cursor: null})});
    await list; await rejection; await settle();
    expect(transport.calls.filter((call) => call.init?.method === "POST")).toHaveLength(2);
    expect(controller.current().waitingForList).toBeUndefined();
    if (outcome === "uncertain") expect(controller.current().uncertainCommand?.operationID).toBe("worker.list");
    controller.close();
  });

  it.each(["controller.acquire", "worker.remove"])("refreshes once for an externally finished %s between polls", async (operationID) => {
    const transport = new RuntimeTransport([plugin()], [service()]);
    transport.postResults = [{command: command("cmd_1", "succeeded", {bindings: [binding("bnd_1", "mem_a")], next_cursor: null})}];
    const controller = new RuntimeController(transport); await controller.open(); await settle();
    transport.visibleCommands = [{...command("cmd_external2", "succeeded"), operation_id: operationID}];
    const next = operationID === "worker.remove" ? [] : [{...binding("bnd_1", "mem_a"), revision: 2}];
    transport.postResults = [{command: command("cmd_3", "succeeded", {bindings: next, next_cursor: null})}];
    transport.run(30000); await settle();
    expect(controller.current().bindings).toEqual(next);
    expect(transport.calls.filter((call) => call.init?.method === "POST")).toHaveLength(2);
    transport.run(30000); await settle();
    expect(transport.calls.filter((call) => call.init?.method === "POST")).toHaveLength(2);
    controller.close();
  });

  it("keeps warm provenance and coalesces opens while a fresh list is in flight", async () => {
    const transport = new RuntimeTransport([plugin()], [service()]);
    const initial = binding("bnd_1", "mem_a");
    transport.postResults = [{command: command("cmd_1", "succeeded", {bindings: [initial], next_cursor: null})}];
    const controller = new RuntimeController(transport); await controller.open(); await settle();
    const read = deferred<unknown>(); transport.postResults = [read.promise];
    const first = controller.refreshWorkers(); await settle();
    await controller.refreshWorkers();
    expect(controller.current().provenanceKnown).toBe(true);
    expect(controller.current().bindings).toEqual([initial]);
    expect(transport.calls.filter((call) => call.init?.method === "POST")).toHaveLength(2);
    read.resolve({command: command("cmd_2", "succeeded", {bindings: [], next_cursor: null})});
    await first; await settle();
    expect(controller.current().bindings).toEqual([]);
    controller.close();
  });

  it("does not lose an external terminal change observed during a list", async () => {
    const transport = new RuntimeTransport([plugin()], [service()]);
    transport.postResults = [{command: command("cmd_1", "succeeded", {bindings: [binding("bnd_1", "mem_a")], next_cursor: null})}];
    const controller = new RuntimeController(transport); await controller.open(); await settle();
    const read = deferred<unknown>();
    transport.postResults = [read.promise, {command: command("cmd_3", "succeeded", {bindings: [], next_cursor: null})}];
    const first = controller.refreshWorkers(); await settle();
    transport.visibleCommands = [{...command("cmd_external2", "succeeded"), operation_id: "worker.remove"}];
    await controller.refresh(); await settle();
    read.resolve({command: command("cmd_2", "succeeded", {bindings: [binding("bnd_1", "mem_a")], next_cursor: null})});
    await first; await settle();
    expect(controller.current().bindings).toEqual([]);
    expect(transport.calls.filter((call) => call.init?.method === "POST")).toHaveLength(3);
    controller.close();
  });

  it("refreshes a pausing binding until the background controller release completes", async () => {
    const transport = new RuntimeTransport([plugin()], [service()]);
    transport.postResults = [{command: command("cmd_1", "accepted")}, {command: command("cmd_2", "accepted")}];
    transport.commandResults.set("cmd_1", [command("cmd_1", "succeeded", {bindings: [{...binding("bnd_1", "mem_a"), pause_state: "pausing"}], next_cursor: null})]);
    transport.commandResults.set("cmd_2", [command("cmd_2", "succeeded", {bindings: [{...binding("bnd_1", "mem_a"), revision: 3, pause_state: "paused", controller_state: "none"}], next_cursor: null})]);
    const controller = new RuntimeController(transport); await controller.open(); await settle();
    controller.serviceCommandEvent("service.command.succeeded","cmd_1"); await settle();
    expect(controller.current().bindings[0].pause_state).toBe("pausing");
    await controller.refreshWorkers(); await settle(); controller.serviceCommandEvent("service.command.succeeded","cmd_2"); await settle();
    expect(controller.current().bindings[0].pause_state).toBe("paused");
    expect(transport.calls.filter((call) => call.init?.method === "POST")).toHaveLength(2);
    controller.close();
  });

  it("accumulates every worker.list page atomically and never resubmits observation", async () => {
    const transport = new RuntimeTransport([plugin()], [service()]);
    transport.postResults = [{command: command("cmd_1", "accepted")}, {command: command("cmd_2", "accepted")}];
    transport.commandResults.set("cmd_1", [command("cmd_1", "succeeded", {bindings: [binding("bnd_1", "mem_a")], next_cursor: "page2"})]);
    transport.commandResults.set("cmd_2", [command("cmd_2", "succeeded", {bindings: [binding("bnd_2", "mem_b")], next_cursor: null})]);
    const controller = new RuntimeController(transport); await controller.open(); await settle();
    expect(controller.current().provenanceKnown).toBe(false);
    controller.serviceCommandEvent("service.command.succeeded","cmd_1"); await settle();
    expect(controller.current().provenanceKnown).toBe(false);
    controller.serviceCommandEvent("service.command.succeeded","cmd_2"); await settle();
    expect(controller.current().bindings.map((value) => value.binding_id)).toEqual(["bnd_1", "bnd_2"]);
    expect(controller.current().provenanceKnown).toBe(true);
    expect(transport.calls.filter((call) => call.init?.method === "POST")).toHaveLength(2);
    controller.close();
  });

  it("reuses one key only for explicit response-loss retry and does not retry unknown outcome", async () => {
    const transport = new RuntimeTransport([plugin()], [service()]);
    transport.postResults = [new TransportResponseLostError(), {command: command("cmd_3", "accepted")}];
    const controller = new RuntimeController(transport); await controller.open(); await settle();
    expect(controller.current().uncertainCommand?.operationID).toBe("worker.list");
    const first = transport.calls.find((call) => call.init?.method === "POST")!;
    await controller.retryUncertainCommand();
    const posts = transport.calls.filter((call) => call.init?.method === "POST");
    expect(new Headers(posts[1].init?.headers).get("Idempotency-Key")).toBe(new Headers(first.init?.headers).get("Idempotency-Key"));
    expect(posts[1].init?.body).toBe(first.init?.body);
    transport.commandResults.set("cmd_3", [command("cmd_3", "outcome_unknown")]);
    transport.run(5000); await settle();
    expect(transport.calls.filter((call) => call.init?.method === "POST")).toHaveLength(2);
    expect(controller.current().provenanceKnown).toBe(false);
    controller.close();
  });

  it("shares one exact retry between callers, so retries never overlap (review of 376d0462)", async () => {
    const transport = new RuntimeTransport([plugin()], [service()]);
    let release!: (value: unknown) => void;
    transport.postResults = [new TransportResponseLostError(), new Promise((resolve) => { release = resolve; })];
    const controller = new RuntimeController(transport); await controller.open(); await settle();
    const first = controller.retryUncertainCommand();
    const second = controller.retryUncertainCommand();
    expect(second).toBe(first);
    release({command: command("cmd_3", "succeeded", {bindings: [], next_cursor: null})});
    await first;
    expect(transport.calls.filter((call) => call.init?.method === "POST")).toHaveLength(2);
    controller.close();
  });

  it("a late reply to an older request never settles a newer uncertain request (review of 376d0462)", async () => {
    const transport = new RuntimeTransport([plugin()], [service()]);
    let releaseA!: (value: unknown) => void;
    transport.postResults = [new TransportResponseLostError(), new Promise((resolve) => { releaseA = resolve; }), new TransportResponseLostError()];
    const controller = new RuntimeController(transport); await controller.open(); await settle();
    const lateA = controller.retryUncertainCommand();
    controller.discardUncertainCommand();
    await expect(controller.submitManager("worker.spawn-options", {})).rejects.toBeInstanceOf(TransportResponseLostError);
    expect(controller.current().uncertainCommand?.operationID).toBe("worker.spawn-options");
    releaseA({command: command("cmd_3", "succeeded", {bindings: [], next_cursor: null})});
    await lateA; await settle();
    expect(controller.current().uncertainCommand?.operationID).toBe("worker.spawn-options");
    transport.postResults = [{command: {...command("cmd_4", "succeeded", {harnesses: []}), operation_id: "worker.spawn-options"}}];
    const recovered = await controller.retryUncertainCommand();
    expect(recovered.command_id).toBe("cmd_4");
    expect(controller.current().uncertainCommand).toBeUndefined();
    controller.close();
  });

  it("a shared recovery belongs to its request: after a discard, the next retry is the new request's own (review of 08b492fa)", async () => {
    const transport = new RuntimeTransport([plugin()], [service()]);
    let releaseA!: (value: unknown) => void;
    transport.postResults = [new TransportResponseLostError(), new Promise((resolve) => { releaseA = resolve; }), new TransportResponseLostError(),
      {command: {...command("cmd_4", "succeeded", {harnesses: []}), operation_id: "worker.spawn-options"}}];
    const controller = new RuntimeController(transport); await controller.open(); await settle();
    const lateA = controller.retryUncertainCommand();
    controller.discardUncertainCommand();
    await expect(controller.submitManager("worker.spawn-options", {})).rejects.toBeInstanceOf(TransportResponseLostError);
    // B is retried while A's retry is still in flight.
    const retryB = controller.retryUncertainCommand();
    expect(retryB).not.toBe(lateA);
    expect((await retryB).command_id).toBe("cmd_4");
    releaseA({command: command("cmd_3", "succeeded", {bindings: [], next_cursor: null})});
    await lateA; await settle();
    expect(controller.current().uncertainCommand).toBeUndefined();
    const posts = transport.calls.filter((call) => call.init?.method === "POST");
    expect(posts).toHaveLength(4);
    expect(new Headers(posts[3].init?.headers).get("Idempotency-Key")).toBe(new Headers(posts[2].init?.headers).get("Idempotency-Key"));
    controller.close();
  });

  // Codex-Reviewer's probes (review of 08b492fa): an older exchange's error
  // never touches a newer request's uncertainty or exact token.
  for (const oldError of [new TransportResponseLostError(), new Error("older refusal")]) {
    it(`an older ${oldError.constructor.name} leaves the newer uncertainty and exact token intact`, async () => {
      const transport = new RuntimeTransport([plugin()], [service()]);
      let rejectA!: (error: Error) => void;
      transport.postResults = [new TransportResponseLostError(), new Promise((_, reject) => { rejectA = reject; }), new TransportResponseLostError()];
      const controller = new RuntimeController(transport); await controller.open(); await settle();
      const a = controller.retryUncertainCommand();
      const caught = expect(a).rejects.toBe(oldError);
      controller.discardUncertainCommand();
      await expect(controller.submitManager("worker.spawn-options", {})).rejects.toBeInstanceOf(TransportResponseLostError);
      const before = controller.current().uncertainCommand;
      const posts = () => transport.calls.filter((call) => call.init?.method === "POST");
      const b = posts().at(-1)!;
      rejectA(oldError); await caught; await settle();
      expect(controller.current().uncertainCommand).toBe(before);
      expect(controller.current().admissionBusy).toBe(false);
      transport.postResults = [{command: {...command("cmd_99", "succeeded", {harnesses: []}), operation_id: "worker.spawn-options"}}];
      await controller.retryUncertainCommand();
      expect(posts().at(-1)!.init?.body).toBe(b.init?.body);
      expect(posts().at(-1)!.init?.headers).toEqual(b.init?.headers);
      expect(controller.current().uncertainCommand).toBeUndefined();
      controller.close();
    });
  }

  it("observes dispatched work through terminal success without resubmitting", async () => {
    const transport = new RuntimeTransport([plugin()], [service()]);
    transport.postResults = [{command: command("cmd_4", "accepted")}];
    transport.commandResults.set("cmd_4", [command("cmd_4", "dispatched"), command("cmd_4", "succeeded", {bindings: [], next_cursor: null})]);
    const controller = new RuntimeController(transport); await controller.open(); await settle();
    transport.run(5000); await settle();
    expect(controller.current().commands.find((value) => value.command_id === "cmd_4")?.state).toBe("dispatched");
    transport.run(5000); await settle();
    expect(controller.current().commands.find((value) => value.command_id === "cmd_4")?.state).toBe("succeeded");
    expect(transport.calls.filter((call) => call.init?.method === "POST")).toHaveLength(1);
    controller.close();
  });

  it("fences a slower refresh from a closed runtime generation", async () => {
    const firstPlugins = deferred<{plugins: PluginStatus[]}>(); const firstServices = deferred<{services: ServiceView[]}>(); const firstCommands = deferred<{commands: ServiceCommand[]; has_more: boolean}>();
    const secondPlugins = deferred<{plugins: PluginStatus[]}>(); const secondServices = deferred<{services: ServiceView[]}>(); const secondCommands = deferred<{commands: ServiceCommand[]; has_more: boolean}>();
    const queues = new Map<string, Promise<unknown>[]>([
      ["/api/v1/plugins", [firstPlugins.promise, secondPlugins.promise]], ["/api/v1/services", [firstServices.promise, secondServices.promise]],
      ["/api/v1/service-commands?order=desc&limit=200", [firstCommands.promise, secondCommands.promise]]
    ]);
    const timers: Array<{cancelled: boolean; callback: () => void}> = [];
    const transport: RoomTransport = {
      fetchJSON: async <T,>(path: string) => await queues.get(path)!.shift()! as T,
      events: () => { throw new Error("unused"); },
      later: (callback) => { timers.push({cancelled: false, callback}); return timers.length - 1; },
      cancelLater: (handle) => { timers[handle].cancelled = true; }
    };
    const controller = new RuntimeController(transport);
    const firstOpen = controller.open(); controller.close(); const secondOpen = controller.open();
    const currentPlugin = {...plugin(false), plugin_id: "new.plugin", component_kind: "connector" as const};
    secondPlugins.resolve({plugins: [currentPlugin]}); secondServices.resolve({services: []}); secondCommands.resolve({commands: [], has_more: false});
    await secondOpen;
    firstPlugins.resolve({plugins: [{...plugin(false), plugin_id: "stale.plugin"}]}); firstServices.resolve({services: []}); firstCommands.resolve({commands: [], has_more: false});
    await firstOpen;
    expect(controller.current().plugins.map((value) => value.plugin_id)).toEqual(["new.plugin"]);
    controller.close();
  });

	it("lets the newest overlapping refresh win within one open generation", async () => {
		const oldPlugins = deferred<{plugins: PluginStatus[]}>(); const oldServices = deferred<{services: ServiceView[]}>(); const oldCommands = deferred<{commands: ServiceCommand[]; has_more: boolean}>();
		const newPlugins = deferred<{plugins: PluginStatus[]}>(); const newServices = deferred<{services: ServiceView[]}>(); const newCommands = deferred<{commands: ServiceCommand[]; has_more: boolean}>();
		const queues = new Map<string, Promise<unknown>[]>([
			["/api/v1/plugins", [oldPlugins.promise, newPlugins.promise]], ["/api/v1/services", [oldServices.promise, newServices.promise]],
			["/api/v1/service-commands?order=desc&limit=200", [oldCommands.promise, newCommands.promise]]
		]);
		const transport: RoomTransport = {
			fetchJSON: async <T,>(path: string) => await queues.get(path)!.shift()! as T,
			events: () => { throw new Error("unused"); }, later: () => 0, cancelLater: () => undefined
		};
		const controller = new RuntimeController(transport);
		const first = controller.open(); const second = controller.refresh();
		newPlugins.resolve({plugins: [{...plugin(false), plugin_id: "new.plugin"}]}); newServices.resolve({services: []}); newCommands.resolve({commands: [], has_more: false});
		await second;
		oldPlugins.resolve({plugins: [{...plugin(false), plugin_id: "old.plugin"}]}); oldServices.resolve({services: []}); oldCommands.resolve({commands: [], has_more: false});
		await first;
		expect(controller.current().plugins.map((value) => value.plugin_id)).toEqual(["new.plugin"]);
		controller.close();
	});
});

describe("plugin administration", () => {
  it("enables by plugin ID and revision without a second permission or adapter grant", async () => {
    const adapter = {adapter_id: "codex", adapter_version: "1", subject_namespace: "thread"};
    const ordinary = {...plugin(false), plugin_id: "example.service", component_kind: "service" as const, managed_adapters: [adapter]};
    const transport = new RuntimeTransport([ordinary], []); const controller = new RuntimeController(transport);
    await controller.open();
    await controller.pluginEnable(ordinary);
    await controller.pluginAction(ordinary.plugin_id, "stop"); await controller.pluginAction(ordinary.plugin_id, "restart"); await controller.pluginAction(ordinary.plugin_id, "disable");
    const enable = transport.calls.find((call) => call.path.endsWith("/enablement"))!;
    expect(JSON.parse(String(enable.init?.body))).toEqual({expected_revision: 0});
    expect(transport.calls.map((call) => call.path)).toEqual(expect.arrayContaining(["/api/v1/plugins/example.service:stop", "/api/v1/plugins/example.service:restart", "/api/v1/plugins/example.service:disable"]));
    expect(transport.calls.some((call) => call.path.endsWith(":run"))).toBe(false);
    controller.close();
  });

  it("uses the current enablement revision even when selected registration changed", async () => {
    const changed = {...plugin(false), enablement_revision: 7, registration_changed: true, registration_revision: 12};
    const transport = new RuntimeTransport([changed], []); const controller = new RuntimeController(transport);
    await controller.open();
    await controller.pluginEnable(changed);
    const enable = transport.calls.find((call) => call.path.endsWith("/enablement"))!;
    expect(JSON.parse(String(enable.init?.body))).toEqual({expected_revision: 7});
    controller.close();
  });

  it("never exposes project enablement or process control for client components", async () => {
    const client = {...plugin(false), plugin_id: "example.client", component_kind: "client" as const};
    const transport = new RuntimeTransport([client], []); const controller = new RuntimeController(transport); await controller.open();
    await expect(controller.pluginEnable(client)).rejects.toThrow("launched manually");
    await expect(controller.pluginAction(client.plugin_id, "restart")).rejects.toThrow("no managed runtime");
    expect(transport.calls.some((call) => call.path.includes("example.client"))).toBe(false);
    controller.close();
  });

  it("renders declared adapters but no grant review or foreground run control", () => {
    const installed = {...plugin(false), plugin_id: "example.service", managed_adapters: [{adapter_id: "codex", adapter_version: "1", subject_namespace: "thread"}]};
    const runtime = {current: () => ({open: true, loading: false, loaded: true, plugins: [installed], services: [], commands: [], bindings: [], provenanceKnown: false, admissionBusy: false, listRefreshing: false, pluginPending: {}}), subscribe: () => () => undefined};
    const room = {current: () => ({snapshot: {caller: {role: "operator"}, members: []}}), runtime} as unknown as RoomController;
    const markup = ((renderToStaticMarkup(<RuntimeSections controller={room} part="plugins" />) + renderToStaticMarkup(<RuntimeSections controller={room} part="diagnostics" />)));
    expect(markup).toContain("Managed adapters: codex/1/thread");
    expect(markup).toContain(">Enable</button>");
    expect(markup).not.toContain("Approved Teamup API permissions");
    expect(markup).not.toContain("Run foreground");
    const enabledRuntime = {current: () => ({...runtime.current(), plugins: [{...installed, enabled: true, observed_version: "2.0.0", manifest_path: "/selected/manifest.json", pinned_version: "1.0.0", pinned_manifest_path: "/pinned/manifest.json", running_version: "1.0.0", runtime_state: "running", service_availability: "ready", restart_needed: true, registration_changed: true}] }), subscribe: () => () => undefined};
    const enabledRoom = {current: room.current, runtime: enabledRuntime} as unknown as RoomController;
    const enabledMarkup = ((renderToStaticMarkup(<RuntimeSections controller={enabledRoom} part="plugins" />) + renderToStaticMarkup(<RuntimeSections controller={enabledRoom} part="diagnostics" />)));
    expect(enabledMarkup).toContain("Stop owned process");
    expect(enabledMarkup).toContain("Restart explicitly");
    expect(enabledMarkup).toContain("Selected version</dt><dd>2.0.0");
    expect(enabledMarkup).toContain("Running version</dt><dd>1.0.0");
    expect(enabledMarkup).toContain("Update installed — Restart to apply");
    expect(enabledMarkup).toContain("An update is installed. Restarting this plugin applies it.");
    expect(enabledMarkup).not.toContain("Pinned version");
    expect(enabledMarkup).not.toContain("Run foreground");
  });

  it("labels the server-run pinned bundle as the running version", () => {
    const disabled = {...plugin(false), observed_version: "2.0.0", pinned_version: "1.0.0", pinned_manifest_path: "/pinned/manifest.json", runtime_state: "exited", running_version: undefined, restart_needed: true};
    const runtime = {current: () => ({open: true, loading: false, loaded: true, plugins: [disabled], services: [], commands: [], bindings: [], provenanceKnown: false, admissionBusy: false, listRefreshing: false, pluginPending: {}}), subscribe: () => () => undefined};
    const room = {current: () => ({snapshot: {caller: {role: "operator"}, members: []}}), runtime} as unknown as RoomController;
    const markup = ((renderToStaticMarkup(<RuntimeSections controller={room} part="plugins" />) + renderToStaticMarkup(<RuntimeSections controller={room} part="diagnostics" />)));
    expect(markup).toContain("Running version</dt><dd>1.0.0");
    expect(markup).toContain("Service availability</dt><dd>not applicable");
    expect(markup).toContain("Runtime</dt><dd>exited");
    expect(markup).not.toContain("Running version</dt><dd>2.0.0");
  });

  it("shows an unhealthy enabled service as offline, not as running a selected version", () => {
    const unhealthy = {...plugin(), observed_version: "2.0.0", pinned_version: "1.0.0", runtime_state: "exited", service_availability: "offline", last_failure: "exit_nonzero", restart_needed: true};
    const runtime = {current: () => ({open: true, loading: false, loaded: true, plugins: [unhealthy], services: [], commands: [], bindings: [], provenanceKnown: false, admissionBusy: false, listRefreshing: false, pluginPending: {}}), subscribe: () => () => undefined};
    const room = {current: () => ({snapshot: {caller: {role: "operator"}, members: []}}), runtime} as unknown as RoomController;
    const markup = ((renderToStaticMarkup(<RuntimeSections controller={room} part="plugins" />) + renderToStaticMarkup(<RuntimeSections controller={room} part="diagnostics" />)));
    expect(markup).toContain("Running version</dt><dd>1.0.0");
    expect(markup).toContain("Service availability</dt><dd>offline");
    expect(markup).toContain("Last service failure: exit_nonzero");
  });
});

describe("runtime result rendering", () => {
  it("renders hostile command summaries/results only as text", () => {
    const hostile = `<img src=x onerror=alert(1)><script>alert(1)</script>`;
    const item = {...command("cmd_9", "outcome_unknown", {hostile}), terminal_code: "unknown", terminal_summary: hostile};
    const markup = renderToStaticMarkup(<CommandHistory commands={[item]} plugins={[plugin()]} />);
    expect(markup).toContain("&lt;script&gt;");
    expect(markup).not.toContain("<script>");
    expect(markup).not.toContain("<img src=x");
    expect(markup).toContain("No automatic retry");
  });

  it("distinguishes confirmed interruption from an unknown Stop task outcome", () => {
    const base = {...command("cmd_10", "succeeded", {binding_id: "bnd_1"}), operation_id: "controller.stop-task"};
    expect(renderToStaticMarkup(<CommandHistory commands={[base]} plugins={[plugin()]} />)).toContain("confirmed the exact task ended as interrupted");
    const unknown = {...base, state: "outcome_unknown" as const, result: undefined};
    const markup = renderToStaticMarkup(<CommandHistory commands={[unknown]} plugins={[plugin()]} />);
    expect(markup).toContain("task may have been interrupted");
    expect(markup).toContain("No automatic retry");
    expect(markup).not.toContain("confirmed the exact task ended as interrupted");
  });
});

describe("a running manager without this Web UI's operations", () => {
  const operation = (id: string, version: number) => ({id, version, allowed_callers: ["operator"]}) as unknown as ServiceOperation;
  const service = (operations: ServiceOperation[]) => ({plugin_id: "teamup.session-manager", operations}) as unknown as ServiceView;
  const plugin = (restart_needed: boolean) => [{plugin_id: "teamup.session-manager", restart_needed}] as unknown as PluginStatus[];
  it("names a pending server restart, else a version mismatch, and nothing when offered", () => {
    const old = service([operation("worker.spawn-options", 1), operation("worker.spawn", 2)]);
    expect(managerOutdated(plugin(true), old, ["worker.spawn-options", "worker.spawn"])).toEqual({line: "Update installed — Restart to apply", detail: "An update to managed agents is installed and applies when the session manager restarts.",restart:true});
    expect(managerOutdated(plugin(false), old, ["worker.spawn"])).toEqual({line: "Update agents and Web UI.", detail: "Managed agents and this Web UI are different versions. Install both from the same Teamup build."});
    expect(managerOutdated(plugin(true), service([operation("worker.spawn-options", 1), operation("worker.spawn", 3)]), ["worker.spawn-options", "worker.spawn"])).toBeUndefined();
    expect(managerOutdated(plugin(true), undefined, ["worker.spawn"])).toBeUndefined();
  });
});
