import {validateServiceObject} from "./composition";
import {TransportResponseLostError, type RoomTransport} from "./transport";
import type {PluginStatus, ServiceCommand, ServiceOperation, ServiceView, WorkerBindingSummary} from "./types";
import {failureText, OwnWording} from "./failure";

export const managerPluginID = "teamup.session-manager";
export const managerOperationIDs = ["worker.spawn-options", "worker.spawn", "worker.enroll", "worker.enroll-candidates", "worker.list", "worker.inspect", "worker.configure-options", "worker.configure", "worker.clear", "worker.compact", "worker.turns", "worker.conversation", "worker.conversation-item", "worker.processes", "worker.message", "worker.message-cancel", "worker.message-steer", "worker.message-resend", "worker.message-discard", "controller.acquire", "controller.release", "controller.pause", "controller.stop-task"] as const;
// worker.remove is sent only by Remove on a failed start (OpenCode A3); it has no operation form of its own in Diagnostics.
export type ManagerOperationID = typeof managerOperationIDs[number] | "worker.remove";
export interface RuntimeView {
  open: boolean;
  loading: boolean;
  /** Plugins and services have been read at least once; a later refresh keeps them. */
  loaded: boolean;
  error?: string;
  plugins: PluginStatus[];
  services: ServiceView[];
  commands: ServiceCommand[];
  bindings: WorkerBindingSummary[];
  provenanceKnown: boolean;
  admissionBusy: boolean;
  /** An ordinary worker-list admission, not a mutating or uncertain request. */
  listAdmissionBusy?: boolean;
  waitingForList?: {bindingID: string};
  listRefreshing: boolean;
  uncertainCommand?: {operationID: string; message: string};
  pluginPending: Record<string, string>;
}

export function managerService(plugins: PluginStatus[], services: ServiceView[]): ServiceView | undefined {
  const plugin = plugins.find((value) => value.plugin_id === managerPluginID && value.enabled);
  if (!plugin || !plugin.service_id || plugin.enablement_revision === undefined) return undefined;
  return services.find((service) => service.plugin_id === managerPluginID && service.service_id === plugin.service_id &&
    service.enablement_revision === plugin.enablement_revision && service.fresh && service.availability === "ready" &&
    service.operations.some((operation) => operation.id === "worker.list" && operation.version === 1 && operation.allowed_callers.includes("operator")));
}

/**
 * Why managed agents are not available, in plain words: the session manager
 * plugin is not installed, is turned off, or is not running yet.
 * Undefined when it is ready.
 */
export function managerUnavailable(plugins: PluginStatus[], service: ServiceView | undefined): string | undefined {
  if (service) return undefined;
  const plugin = plugins.find((value) => value.plugin_id === managerPluginID);
  if (!plugin) return "Managed agents are not installed in this project. Install the session-manager plugin from a terminal, then turn it on in Settings.";
  if (!plugin.enabled) return "Managed agents are turned off. Turn them on in Settings.";
  return "Managed agents are starting or not running. Check them in Settings.";
}

/**
 * Why a running session manager does not offer an operation this Web UI
 * uses: an installed update waits for a server restart (owner, 2026-10-14:
 * Add agent showed an empty app list instead), or the two were installed
 * from different builds. One line (spec09 rule 5) with its explanation as
 * the tooltip. Undefined when every operation is offered.
 */
export function managerOutdated(plugins: PluginStatus[], service: ServiceView | undefined, ids: readonly ManagerOperationID[]): {line: string; detail: string; restart?:true} | undefined {
  if (!service || ids.every((id) => managerOperation(service, id))) return undefined;
  return plugins.find((value) => value.plugin_id === managerPluginID)?.restart_needed
    ? {line: "Update installed — Restart to apply", detail: "An update to managed agents is installed and applies when the session manager restarts.",restart:true}
    : {line: "Update agents and Web UI.", detail: "Managed agents and this Web UI are different versions. Install both from the same Teamup build."};
}

export function managerOperation(service: ServiceView | undefined, id: ManagerOperationID): ServiceOperation | undefined {
  const version = id === "worker.enroll" ? 4 : id === "worker.spawn" ? 3 : 1;
  return service?.operations.find((operation) => operation.id === id && operation.version === version && operation.allowed_callers.includes("operator") &&
    (!["worker.clear", "worker.compact"].includes(id) || operation.destructive));
}

export function managerArguments(id: ManagerOperationID, fields: Record<string, string | number | boolean | undefined>): Record<string, unknown> {
  switch (id) {
    case "worker.spawn-options": return fields.harness_id ? {harness_id: String(fields.harness_id)} : {};
    case "worker.spawn":
    case "worker.enroll": {
      const result: Record<string, unknown> = {harness_id: requiredString(fields.harness_id, "harness")};
      if (fields.model) result.model = String(fields.model);
      if (fields.reasoning_effort) result.reasoning_effort = String(fields.reasoning_effort);
      if (fields.profile_id) result.profile_id = String(fields.profile_id);
      if (id === "worker.enroll") result.native_conversation_id = requiredString(fields.native_conversation_id, "conversation ID");
      // The new member's own details; a blank one is left out (default name).
      if (typeof fields.display_name === "string" && fields.display_name.trim()) result.display_name = fields.display_name;
      if (typeof fields.description === "string" && fields.description) result.description = fields.description;
      return result;
    }
    case "worker.enroll-candidates": return {harness_id: requiredString(fields.harness_id, "harness"), ...(fields.cursor ? {cursor: String(fields.cursor)} : {})};
    case "worker.list": return {...(fields.limit ? {limit: Number(fields.limit)} : {}), ...(fields.cursor ? {cursor: String(fields.cursor)} : {})};
    case "worker.turns":
    case "worker.conversation": return {binding_id: requiredString(fields.binding_id, "binding ID"), ...(fields.limit ? {limit: Number(fields.limit)} : {}), ...(fields.cursor ? {cursor: String(fields.cursor)} : {})};
    case "worker.processes": return {binding_id: requiredString(fields.binding_id, "binding ID"), ...(fields.fresh ? {fresh:true} : {}), ...(fields.limit ? {limit:Number(fields.limit)} : {}), ...(fields.cursor ? {cursor:String(fields.cursor)} : {})};
    case "worker.conversation-item": return {binding_id: requiredString(fields.binding_id, "binding ID"), turn_key: requiredString(fields.turn_key, "turn key"), item_id: requiredString(fields.item_id, "item ID")};
    case "worker.message": return {binding_id: requiredString(fields.binding_id, "binding ID"), text: requiredString(fields.text, "message"), idempotency_key: requiredString(fields.idempotency_key, "idempotency key")};
    // These three name the message's turn, not the binding (the turn record knows its worker).
    case "worker.message-cancel":
    case "worker.message-discard": return {turn_id: requiredString(fields.turn_id, "turn ID")};
    case "worker.message-steer":
    case "worker.message-resend": return {turn_id: requiredString(fields.turn_id, "turn ID"), idempotency_key: requiredString(fields.idempotency_key, "idempotency key")};
    case "worker.inspect": {
      const bindingID = typeof fields.binding_id === "string" ? fields.binding_id : "";
      const originID = typeof fields.origin_command_id === "string" ? fields.origin_command_id : "";
      if (Boolean(bindingID) === Boolean(originID)) throw new Error("Provide exactly one binding ID or originating command ID.");
      return bindingID ? {binding_id: bindingID} : {origin_command_id: originID};
    }
    case "worker.configure-options": return {binding_id: requiredString(fields.binding_id, "binding")};
    case "worker.configure": {
      const result: Record<string, unknown> = {binding_id: requiredString(fields.binding_id, "binding"), expected_revision: requiredRevision(fields.expected_revision)};
      if (fields.model) result.model = String(fields.model);
      if (fields.reasoning_effort) result.reasoning_effort = String(fields.reasoning_effort);
      if (!result.model && !result.reasoning_effort) throw new Error("Model or reasoning effort is required.");
      return result;
    }
    case "worker.clear":
    case "worker.compact":
      return {binding_id: requiredString(fields.binding_id, "binding"), expected_revision: requiredRevision(fields.expected_revision)};
    case "worker.remove":
      return {binding_id: requiredString(fields.binding_id, "binding"), expected_revision: requiredRevision(fields.expected_revision), conversation: requiredString(fields.conversation, "conversation choice")};
    case "controller.acquire":
    case "controller.release":
    case "controller.pause":
    case "controller.stop-task": return {binding_id: requiredString(fields.binding_id, "binding"), expected_revision: requiredRevision(fields.expected_revision)};
  }
}

export function managerConfirmation(operation: ServiceOperation, service: ServiceView): string | undefined {
  if (!operation.destructive) return undefined;
  const effect: Record<string, string> = {
    "worker.spawn": "create a new pinned native conversation and managed room worker",
    "worker.enroll": "adopt the exact existing native conversation into managed control",
    "worker.configure": "change provider configuration while keeping the same worker identity and conversation",
    "worker.clear": "start a new conversation, keep the same worker and room history, and preserve the old conversation for reading only",
    "worker.compact": "ask the worker's app to compact its current conversation once, without retrying",
    "controller.acquire": "acquire native writer control for the exact pinned conversation",
    "controller.release": "stop Teamup control while idle and release the native conversation for external use",
    "controller.pause": "block new deliveries now, then release the managed controller after its current task finishes; the current task is not interrupted",
    "controller.stop-task": "request interruption of the current Codex task while this worker is Pausing; success requires Codex to confirm that exact task ended as interrupted"
  };
  return `${effect[operation.id] ?? operation.description}. Owner service: ${service.plugin_id} (${service.service_id}).`;
}

export function correlateBindings(bindings: WorkerBindingSummary[], memberIDs: string[]): {byMember: Map<string, WorkerBindingSummary>; unknownMemberIDs: string[]} {
  const active = new Set(memberIDs);
  const byMember = new Map<string, WorkerBindingSummary>();
  for (const binding of bindings) if (binding.member_id && active.has(binding.member_id)) byMember.set(binding.member_id, binding);
  return {byMember, unknownMemberIDs: memberIDs.filter((id) => !byMember.has(id))};
}

export function synchronizeBindingFields(fields: Record<string, string>, binding: WorkerBindingSummary): Record<string, string> {
	return {...fields, binding_id: binding.binding_id, expected_revision: String(binding.revision)};
}

/**
 * Which worker controls a binding allows now. Pause needs a current
 * inspection naming a Codex or Claude adapter; Stop task only a Codex
 * binding that is pausing and working; Resume an idle binding with no
 * controller that the provider does not report busy.
 */
export function workerGates(binding: WorkerBindingSummary, commands: ServiceCommand[], serviceID: string): {busy: boolean; pauseAdapter?: string; canPause: boolean; canStopTask: boolean; canAcquire: boolean} {
  const busy = binding.availability_code === "busy";
  const pauseAdapter = inspectedPauseAdapter(binding, commands, serviceID);
  const pauseSupported = pauseAdapter === "codex-app-server" || pauseAdapter === "claude-stream-json";
  return {
    busy, pauseAdapter,
    canPause: pauseSupported && binding.pause_state === "none" && binding.binding_state === "managed" && binding.controller_state === "ready" &&
      (binding.turn_state === "idle" || binding.turn_state === "working"),
    canStopTask: pauseAdapter === "codex-app-server" && binding.pause_state === "pausing" && binding.binding_state === "managed" &&
      binding.controller_state === "ready" && binding.turn_state === "working",
    canAcquire: !busy && (binding.pause_state === "none" || binding.pause_state === "paused") && binding.binding_state === "managed" &&
      binding.controller_state === "none" && binding.turn_state === "idle"
  };
}

export function inspectedPauseAdapter(binding: WorkerBindingSummary, commands: ServiceCommand[], serviceID: string): string | undefined {
  const inspection = commands.find((command) => command.service_id === serviceID && command.operation_id === "worker.inspect" &&
    command.state === "succeeded" && command.result?.binding_id === binding.binding_id && command.result?.revision === binding.revision);
  const adapterID = inspection?.result?.adapter_id;
  return typeof adapterID === "string" ? adapterID : undefined;
}

function requiredString(value: string | number | boolean | undefined, name: string): string {
  if (typeof value !== "string" || value.length === 0) throw new Error(`${name} is required.`);
  return value;
}
function requiredRevision(value: string | number | boolean | undefined): number {
  const revision = Number(value);
  if (!Number.isSafeInteger(revision) || revision < 1) throw new Error("A positive binding revision is required.");
  return revision;
}

interface PendingCommand {
  serviceID: string;
  operation: ServiceOperation;
  arguments: Record<string, unknown>;
  idempotencyKey: string;
  generation: number;
}

interface ListContext { generation: number; serviceID: string; enablementRevision: number }

const terminalStates = new Set(["succeeded", "failed", "outcome_unknown", "cancelled", "forced"]);

/**
 * Decision: queued refusals show one short line plus a full tooltip.
 * Serves: useful compact errors on phones; full messages wrapped 2–4 lines.
 * Alternative: show the full message inline. Cost: a typed presentation
 * hint, with the original explanation still available to callers and logs.
 */
export class WorkerActionRefusal extends OwnWording {
  constructor(readonly line: string, detail: string) { super(detail); }
}
function workerActionRefusal(kind: "closed" | "uncertain" | "failed" | "manager" | "changed" | "pending"): WorkerActionRefusal {
  const reasons = {
    closed: ["View closed. Reopen it.", "The worker view closed before the action could be sent."],
    uncertain: ["No reply. Open Settings.", "The refresh response was lost. Resolve that exact request in Settings → Diagnostics before choosing the worker action again."],
    failed: ["Read failed. Try again.", "The worker refresh failed. Check its details before applying the action."],
    manager: ["Manager changed. Reopen.", "The worker manager changed before the action could be sent."],
    changed: ["Changed. Reopen menu.", "This agent changed; choose again from its menu. A newer worker-list read is needed before the action can be sent."],
    pending: ["Please wait for this change.", "A worker action is already waiting for the current refresh."]
  };
  return new WorkerActionRefusal(reasons[kind][0], reasons[kind][1]);
}

export class RuntimeController {
  private state: RuntimeView = {open: false, loading: false, loaded: false, plugins: [], services: [], commands: [], bindings: [], provenanceKnown: false, admissionBusy: false, listRefreshing: false, pluginPending: {}};
  private readonly listeners = new Set<(state: RuntimeView) => void>();
  private pollTimer?: number;
  private commandTimers = new Map<string, number>();
  private readonly commandReads = new Map<string,{inFlight?:Promise<void>;dirty:boolean}>();
  private readonly trackedCommands = new Set<string>();
  private streamConnected = false;
  private pendingCommand?: PendingCommand;
  private stopped = false;
  private listServiceKey?: string;
  private listAccumulator?: WorkerBindingSummary[];
  private listContext?: ListContext;
  private readonly listCommandIDs = new Map<string, ListContext>();
  private generation = 0;
  private refreshRequest = 0;
  private workerRefreshRequested = false;
  private readonly terminalWorkerChanges = new Set<string>();
  private commandBeforeCursor?:number;
  private initialCommandLoad=true;
  private readonly fallbackActive=new Set<string>();
  private fallbackQueue:string[]=[];
  private readonly fallbackQueued=new Set<string>();
  private readonly historyReferences=new Set<string>();

  constructor(private readonly transport: RoomTransport) {}
  current(): RuntimeView { return this.state; }
  subscribe(listener: (state: RuntimeView) => void): () => void { this.listeners.add(listener); listener(this.state); return () => this.listeners.delete(listener); }

  async open(): Promise<void> {
    if (this.stopped) return;
    const generation = ++this.generation;
    if (this.pollTimer !== undefined) this.transport.cancelLater(this.pollTimer);
    this.pollTimer = undefined;
    for (const timer of this.commandTimers.values()) this.transport.cancelLater(timer);
    this.commandTimers.clear();
    this.commandReads.clear();
    this.trackedCommands.clear();
    this.fallbackQueue=[];this.fallbackQueued.clear();this.fallbackActive.clear();this.commandBeforeCursor=undefined;this.initialCommandLoad=true;
    this.historyReferences.clear();
    this.listServiceKey = undefined;
    this.listAccumulator = undefined;
    this.listContext = undefined;
    this.listCommandIDs.clear();
    this.workerRefreshRequested = false;
    this.terminalWorkerChanges.clear();
    this.patch({open: true, listRefreshing: false, provenanceKnown: false});
    await this.refresh(generation);
    this.schedulePoll(generation);
  }
  close(): void {
    ++this.generation;
    this.patch({open: false});
    if (this.pollTimer !== undefined) this.transport.cancelLater(this.pollTimer);
    this.pollTimer = undefined;
    for (const timer of this.commandTimers.values()) this.transport.cancelLater(timer);
    this.commandTimers.clear();
    this.commandReads.clear();
    this.trackedCommands.clear();this.fallbackQueue=[];this.fallbackQueued.clear();this.fallbackActive.clear();this.commandBeforeCursor=undefined;this.initialCommandLoad=true;
    this.historyReferences.clear();
    this.listAccumulator = undefined;
    this.listContext = undefined;
    this.listServiceKey = undefined;
    this.listCommandIDs.clear();
    this.workerRefreshRequested = false;
    this.terminalWorkerChanges.clear();
    this.patch({listRefreshing: false, provenanceKnown: false});
  }
  stop(): void {
    this.stopped = true;
    this.close();
  }

  private holders = 0;
  /**
   * Keeps the runtime view open while any surface needs it (a person's
   * menu, the Add agent dialog, Settings); it polls only while held.
   * Returns the release.
   */
  retain(): () => void {
    if (this.holders++ === 0) void this.open();
    let released = false;
    return () => {
      if (released) return;
      released = true;
      if (--this.holders === 0) this.close();
    };
  }

  async refresh(generation = this.generation): Promise<void> {
    if (!this.isCurrent(generation)) return;
	const request = ++this.refreshRequest;
    this.patch({loading: true, error: undefined});
    try {
      const [pluginDocument, serviceDocument, commands] = await Promise.all([
        this.transport.fetchJSON<{plugins: PluginStatus[]}>("/api/v1/plugins"),
        this.transport.fetchJSON<{services: ServiceView[]}>("/api/v1/services"),
        this.fetchVisibleCommands()
      ]);
      if (!this.isCurrent(generation) || request !== this.refreshRequest) return;
      const initialCommandLoad=this.initialCommandLoad;
      const priorIDs=new Set((initialCommandLoad?[]:this.state.commands).map(command=>command.command_id));
      const mergedCommands = mergeCommands(initialCommandLoad ? [] : this.state.commands, commands, this.referencedCommands());
      this.initialCommandLoad=false;
      const service = managerService(pluginDocument.plugins, serviceDocument.services);
      const serviceKey = service ? `${service.service_id}:${service.enablement_revision}` : undefined;
      const serviceChanged = Boolean(serviceKey && this.listServiceKey && this.listServiceKey !== serviceKey);
      if (!service) {
        this.listServiceKey = undefined;
        this.listAccumulator = undefined;
        this.listContext = undefined;
        this.listCommandIDs.clear();
      } else if (serviceChanged) {
        this.listAccumulator = undefined;
        this.listContext = undefined;
        this.listCommandIDs.clear();
      }
      this.patch({plugins: pluginDocument.plugins, services: serviceDocument.services, commands: mergedCommands, loading: false, loaded: true,
        ...(!service || serviceChanged ? {provenanceKnown: false, listRefreshing: false} : {})});
      for (const command of mergedCommands) {
        if (!terminalStates.has(command.state)&&!priorIDs.has(command.command_id)) this.trackCommand(command.command_id, generation);
        if (terminalStates.has(command.state)) this.refreshAfterTerminal(command, false);
      }
      if (service && this.listServiceKey !== serviceKey) {
        this.listServiceKey = serviceKey;
        void this.refreshWorkers(undefined, generation);
      } else if (service && this.state.bindings.some((binding) => binding.pause_state === "fencing" || binding.pause_state === "pausing" || binding.pause_state === "resuming") &&
        !this.state.listRefreshing && !this.state.admissionBusy && !this.pendingCommand) {
        void this.refreshWorkers(undefined, generation);
      }
      this.flushWorkerRefresh();
    } catch (error) {
      if (this.isCurrent(generation) && request === this.refreshRequest) this.patch({loading: false, error: describe(error), provenanceKnown: false});
    }
  }

  async pluginEnable(plugin: PluginStatus): Promise<void> {
    if (plugin.component_kind === "client") throw new OwnWording("Client plugins are registered and launched manually; project enablement does not apply.");
    if (this.state.pluginPending[plugin.plugin_id]) throw new OwnWording("Another plugin action is in progress.");
    this.patch({pluginPending: {...this.state.pluginPending, [plugin.plugin_id]: "enable"}});
    try {
      await this.transport.fetchJSON(`/api/v1/plugins/${encodeURIComponent(plugin.plugin_id)}/enablement`, {method: "PUT", headers: {"Content-Type": "application/json"}, body: JSON.stringify({expected_revision: plugin.enablement_revision ?? 0})});
      await this.refresh();
    } finally { this.clearPluginPending(plugin.plugin_id, "enable"); }
  }
  async pluginAction(pluginID: string, action: "disable" | "stop" | "restart"): Promise<void> {
    if (this.state.plugins.find((plugin) => plugin.plugin_id === pluginID)?.component_kind === "client") throw new OwnWording("Client plugins have no managed runtime actions.");
    if (this.state.pluginPending[pluginID]) throw new OwnWording("Another plugin action is in progress.");
    this.patch({pluginPending: {...this.state.pluginPending, [pluginID]: action}});
    try { await this.transport.fetchJSON(`/api/v1/plugins/${encodeURIComponent(pluginID)}:${action}`, {method: "POST"}); await this.refresh(); }
    finally { this.clearPluginPending(pluginID, action); }
  }

  async submitManager(operationID: ManagerOperationID, fields: Record<string, string | number | boolean | undefined>): Promise<ServiceCommand> {
    if (this.state.waitingForList) throw new OwnWording("A worker action is already waiting for the current refresh.");
    if (this.state.admissionBusy || this.pendingCommand) throw new OwnWording("Another command admission or exact-request retry is still in progress.");
    if (this.state.listRefreshing && operationID !== "worker.list") throw new OwnWording("Worker provenance refresh must finish before another manager command is admitted.");
    const service = managerService(this.state.plugins, this.state.services);
    const operation = managerOperation(service, operationID);
    if (!service || !operation) throw new OwnWording("That exact manager operation is not currently available.");
    const argumentsValue = managerArguments(operationID, fields);
    const validation = validateServiceObject(JSON.stringify(argumentsValue), [{label: operation.id, schema: operation.input_schema, maximum_bytes: 262144}]);
    if (validation.errors.length > 0) throw new Error(validation.errors.join(" "));
    const pending = {serviceID: service.service_id, operation, arguments: argumentsValue, idempotencyKey: crypto.randomUUID(), generation: this.generation};
    this.pendingCommand = pending;
    this.patch({admissionBusy: true, listAdmissionBusy: operationID === "worker.list"});
    return await this.performCommand(pending);
  }
  /**
   * Decision: serialize one explicit warm-menu action after the routine list.
   * Serves: ready controls remain usable during refresh (UI rule 13).
   * Evidence: a delayed list reply disabled Resume on every warm opening.
   * Alternative: a second admission lane needs two uncertain-request slots;
   * merely enabling the button still refuses the click. Cost: one waiting
   * intent, cancelled on retirement/failure, with its original revision kept.
   */
  async submitWorkerAction(operationID: ManagerOperationID, fields: Record<string, string | number | undefined>): Promise<ServiceCommand> {
    if (this.state.waitingForList) throw workerActionRefusal("pending");
    if (this.state.listRefreshing && this.state.provenanceKnown && !this.state.uncertainCommand &&
      (!this.state.admissionBusy || this.state.listAdmissionBusy)) {
      const generation = this.generation;
      const service = managerService(this.state.plugins, this.state.services);
      this.patch({waitingForList: {bindingID: String(fields.binding_id ?? "")}});
      try {
        await new Promise<void>((resolve, reject) => {
          const check = (state: RuntimeView) => {
            let error: WorkerActionRefusal | undefined;
            if (!this.isCurrent(generation)) error = workerActionRefusal("closed");
            else if (state.uncertainCommand) error = workerActionRefusal("uncertain");
            else if (!state.listRefreshing && !state.provenanceKnown) error = workerActionRefusal("failed");
            else {
              const current = managerService(state.plugins, state.services);
              if (current?.service_id !== service?.service_id || current?.enablement_revision !== service?.enablement_revision)
                error = workerActionRefusal("manager");
            }
            if (error || !state.listRefreshing) {
              this.listeners.delete(check);
              if (error) reject(error); else resolve();
            }
          };
          this.listeners.add(check); check(this.state);
        });
        // The promise can resolve just before another listener retires the
        // view; recheck authority at the continuation, before any admission.
        if (!this.isCurrent(generation)) throw workerActionRefusal("closed");
        const currentService = managerService(this.state.plugins, this.state.services);
        if (currentService?.service_id !== service?.service_id || currentService?.enablement_revision !== service?.enablement_revision)
          throw workerActionRefusal("manager");
        // A change observed during this read can require a newer list even
        // when this reply still carries the clicked revision. Cancel rather
        // than carry intent through more reads; conservatively this also
        // asks for a new choice when another worker caused the invalidation.
        if (this.workerRefreshRequested) throw workerActionRefusal("changed");
        const binding = this.state.bindings.find((binding) => binding.binding_id === fields.binding_id);
        if (!binding || binding.revision !== Number(fields.expected_revision)) throw workerActionRefusal("changed");
      } finally {
        this.patch({waitingForList: undefined});
        this.flushWorkerRefresh();
      }
    }
    // Never silently advance a clicked operation to a new binding revision.
    return await this.submitManager(operationID, fields);
  }
  private recovery?: {pending: PendingCommand; promise: Promise<ServiceCommand>};
  /**
   * Retries the uncertain request exactly (same key and arguments). Callers
   * that ask while a retry of that same pending request is in flight share
   * it, so no second exact retry of it can overlap (review of 376d0462). A
   * recovery belongs to its pending request: once that request is discarded
   * or replaced, a retry is for the new one (review of 08b492fa).
   */
  retryUncertainCommand(): Promise<ServiceCommand> {
    if (this.recovery && this.recovery.pending === this.pendingCommand) return this.recovery.promise;
    if (!this.pendingCommand) return Promise.reject(new OwnWording("There is no uncertain command to retry."));
    const recovery = {pending: this.pendingCommand, promise: this.retryUncertainCommandOnce()};
    this.recovery = recovery;
    const clear = () => { if (this.recovery === recovery) this.recovery = undefined; };
    recovery.promise.then(clear, clear);
    return recovery.promise;
  }
  private async retryUncertainCommandOnce(): Promise<ServiceCommand> {
    if (!this.pendingCommand || !this.state.uncertainCommand) throw new OwnWording("There is no uncertain command to retry.");
    const operationID = this.pendingCommand.operation.id;
    this.pendingCommand.generation = this.generation;
    if (operationID === "worker.list" && !this.listContext) {
      const service = managerService(this.state.plugins, this.state.services);
      if (!service || service.service_id !== this.pendingCommand.serviceID) throw new OwnWording("The manager service changed before the exact retry.");
      this.listContext = {generation: this.generation, serviceID: service.service_id, enablementRevision: service.enablement_revision};
      this.listAccumulator = [];
      this.patch({listRefreshing: true, provenanceKnown: false});
    }
    this.patch({admissionBusy: true, listAdmissionBusy: operationID === "worker.list"});
    const command = await this.performCommand(this.pendingCommand);
    if (operationID === "worker.list") {
      const context = this.listContext;
      if (context && this.sameListContext(context)) {
        this.listCommandIDs.set(command.command_id, context);
        if (terminalStates.has(command.state)) this.consumeCommand(command);
      }
    }
    return command;
  }
  discardUncertainCommand(): void {
    const wasList = this.pendingCommand?.operation.id === "worker.list";
    this.pendingCommand = undefined; this.listAccumulator = wasList ? undefined : this.listAccumulator;
    if (wasList) this.listContext = undefined;
    this.patch({uncertainCommand: undefined, admissionBusy: false, ...(wasList ? {listRefreshing: false, provenanceKnown: false} : {})});
  }

  async refreshWorkers(cursor?: string, generation = this.generation): Promise<void> {
    if (!this.isCurrent(generation)) return;
    const service = managerService(this.state.plugins, this.state.services);
    if (!service) return;
    if (!cursor) {
      if (this.state.listRefreshing) return;
      if (this.state.admissionBusy || this.pendingCommand || this.state.waitingForList) { this.workerRefreshRequested = true; return; }
      this.workerRefreshRequested = false;
      this.listContext = {generation, serviceID: service.service_id, enablementRevision: service.enablement_revision};
      // Keep the last complete answer for warm menus while this read runs.
      // A failed read or a changed manager still invalidates that knowledge.
      this.listAccumulator = []; this.patch({listRefreshing: true});
    } else if (!this.listContext || !this.sameListContext(this.listContext) || this.listContext.serviceID !== service.service_id) {
      return;
    }
    const context = this.listContext!;
    try {
      const command = await this.submitManager("worker.list", {limit: 100, cursor});
      if (!this.sameListContext(context)) {
        if (this.isCurrent(generation) && !this.pendingCommand) void this.refreshWorkers(undefined, generation);
        return;
      }
      this.listCommandIDs.set(command.command_id, context);
      if (terminalStates.has(command.state)) this.consumeCommand(command);
    } catch (error) {
      if (!this.sameListContext(context)) return;
      if (!(error instanceof TransportResponseLostError)) this.listAccumulator = undefined;
      this.patch({provenanceKnown: false, error: describe(error), ...(!(error instanceof TransportResponseLostError) ? {listRefreshing: false} : {})});
    }
  }

  private async performCommand(pending: PendingCommand): Promise<ServiceCommand> {
    try {
      const response = await this.transport.fetchJSON<{command: ServiceCommand}>(`/api/v1/services/${encodeURIComponent(pending.serviceID)}/commands`, {
        method: "POST", headers: {"Content-Type": "application/json", "Idempotency-Key": pending.idempotencyKey},
        body: JSON.stringify({operation_id: pending.operation.id, operation_version: pending.operation.version, arguments: pending.arguments})
      });
      // Only this request's own reply settles the pending state; a late reply
      // for an older request never clears a newer one.
      const current = this.pendingCommand === pending;
      if (current) this.pendingCommand = undefined;
      this.patch({commands: mergeCommands(this.state.commands, [response.command],this.referencedCommands()), ...(current ? {uncertainCommand: undefined, admissionBusy: false, listAdmissionBusy: false} : {})});
      if (!terminalStates.has(response.command.state)) this.trackCommand(response.command.command_id, pending.generation, true);
      else if (response.command.operation_id !== "worker.list") this.refreshAfterTerminal(response.command);
      this.flushWorkerRefresh();
      return response.command;
    } catch (error) {
      if (this.pendingCommand !== pending) throw error;
      if (error instanceof TransportResponseLostError) this.patch({uncertainCommand: {operationID: pending.operation.id, message: "The command may have been admitted. Retry only this exact request with its existing idempotency key. Discarding the retry token and submitting again may duplicate the effect."}, admissionBusy: false, listAdmissionBusy: false});
      else {
        this.pendingCommand = undefined;
        const failedList = pending.operation.id === "worker.list";
        if (failedList) { this.listAccumulator = undefined; this.listContext = undefined; }
        this.patch({uncertainCommand: undefined, admissionBusy: false, listAdmissionBusy: false, ...(failedList ? {listRefreshing: false, provenanceKnown: false} : {})});
      }
      throw error;
    }
  }

  private trackCommand(commandID:string,generation=this.generation,admissionSilent=false):void {
    if(!this.isCurrent(generation))return;this.trackedCommands.add(commandID);
    if(!this.streamConnected)this.scheduleCommandRead(commandID,generation,5_000);
    else if(admissionSilent)this.scheduleCommandRead(commandID,generation,10_000);
  }
  private scheduleCommandRead(commandID:string,generation:number,delay:number):void {
    if(this.commandTimers.has(commandID)||!this.isCurrent(generation))return;
    this.commandTimers.set(commandID,this.transport.later(()=>{this.commandTimers.delete(commandID);if(!this.isCurrent(generation)||!this.trackedCommands.has(commandID))return;if(this.streamConnected)void this.fetchExact(commandID,generation);else this.enqueueFallback(commandID,generation);},delay));
  }
  private untrackCommand(commandID:string):void {this.trackedCommands.delete(commandID);const timer=this.commandTimers.get(commandID);if(timer!==undefined)this.transport.cancelLater(timer);this.commandTimers.delete(commandID);this.fallbackQueued.delete(commandID);this.fallbackQueue=this.fallbackQueue.filter(id=>id!==commandID);}

  serviceCommandEvent(eventType:string,commandID:string,revision?:number):void { if(!this.state.open)return;const timer=this.commandTimers.get(commandID);if(timer!==undefined)this.transport.cancelLater(timer);this.commandTimers.delete(commandID);const known=this.state.commands.find(command=>command.command_id===commandID);const terminal=["service.command.succeeded","service.command.failed","service.command.outcome_unknown","service.command.cancelled","service.command.forced"].includes(eventType);if(known&&!terminal){const implied=eventType.slice("service.command.".length) as ServiceCommand["state"];this.trackCommand(commandID);this.patch({commands:mergeCommands(this.state.commands,[{...known,state:implied,revision:Number.isSafeInteger(revision)&&revision!>known.revision?revision!:known.revision}],this.referencedCommands())});return;}void this.fetchExact(commandID,this.generation); }
  setEventStreamConnected(connected:boolean):void { this.streamConnected=connected;if(connected){for(const timer of this.commandTimers.values())this.transport.cancelLater(timer);this.commandTimers.clear();this.fallbackQueue=[];this.fallbackQueued.clear();}else for(const command of this.state.commands)if(!terminalStates.has(command.state)){this.trackedCommands.add(command.command_id);this.scheduleCommandRead(command.command_id,this.generation,5_000);} }
  private fetchExact(commandID:string,generation:number):Promise<void> { const state=this.commandReads.get(commandID)??{dirty:false};if(state.inFlight){state.dirty=true;this.commandReads.set(commandID,state);return state.inFlight;}state.dirty=false;const run=(async()=>{do{state.dirty=false;try{const response=await this.transport.fetchJSON<{command:ServiceCommand}>(`/api/v1/service-commands/${encodeURIComponent(commandID)}`);if(!this.isCurrent(generation))return;this.patch({commands:mergeCommands(this.state.commands,[response.command],this.referencedCommands())});if(terminalStates.has(response.command.state))this.untrackCommand(commandID);else this.trackedCommands.add(commandID);this.consumeCommand(response.command);}catch(error){if(this.isCurrent(generation))this.patch({error:describe(error)});}}while(state.dirty&&this.isCurrent(generation));})();state.inFlight=run;this.commandReads.set(commandID,state);return run.finally(()=>{const current=this.commandReads.get(commandID);if(!current||current.inFlight!==run)return;current.inFlight=undefined;if(!this.isCurrent(generation))this.commandReads.delete(commandID);}); }
  private enqueueFallback(commandID:string,generation:number):void{if(!this.isCurrent(generation)||this.streamConnected)return;if(commandID&&this.trackedCommands.has(commandID)&&!this.fallbackQueued.has(commandID)&&!this.fallbackActive.has(commandID)){this.fallbackQueued.add(commandID);this.fallbackQueue.push(commandID);}while(!this.streamConnected&&this.fallbackActive.size<4&&this.fallbackQueue.length){const id=this.fallbackQueue.shift()!;this.fallbackQueued.delete(id);if(!this.trackedCommands.has(id))continue;this.fallbackActive.add(id);void this.fetchExact(id,generation).finally(()=>{this.fallbackActive.delete(id);if(this.isCurrent(generation)&&!this.streamConnected&&this.trackedCommands.has(id))this.scheduleCommandRead(id,generation,5_000);this.enqueueFallback("",generation);});}}

  private consumeCommand(command: ServiceCommand): void {
    if (!terminalStates.has(command.state)) return;
    if (command.operation_id !== "worker.list") { this.refreshAfterTerminal(command); return; }
    const context = this.listCommandIDs.get(command.command_id);
    if (!context) return;
    this.listCommandIDs.delete(command.command_id);
    if (!this.sameListContext(context)) return;
    if (command.state !== "succeeded") { this.listAccumulator = undefined; this.listContext = undefined; this.patch({provenanceKnown: false, listRefreshing: false}); return; }
    const result = command.result;
    const decodedBindings = Array.isArray(result?.bindings) ? result.bindings.map(decodeBindingSummary) : undefined;
    const decodedResult = result && decodedBindings ? {...result, bindings: decodedBindings} : result;
    const operation = managerOperation(managerService(this.state.plugins, this.state.services), "worker.list");
    const resultValidation = decodedResult && operation ? validateServiceObject(JSON.stringify(decodedResult), [{
      label: `${operation.id} result`,
      schema: operation.result_schema, maximum_bytes: 262144
    }]) : {errors: ["The worker.list result cannot be validated against the current service catalog."]};
    if (resultValidation.errors.length > 0 || !result || !decodedBindings || decodedBindings.some((binding) => !binding) || !this.listAccumulator || !(result.next_cursor === null || (typeof result.next_cursor === "string" && result.next_cursor.length > 0))) {
      this.listAccumulator = undefined; this.listContext = undefined; this.patch({provenanceKnown: false, listRefreshing: false}); return;
    }
    this.listAccumulator.push(...decodedBindings as WorkerBindingSummary[]);
    if (typeof result.next_cursor === "string" && result.next_cursor) { void this.refreshWorkers(result.next_cursor, context.generation); return; }
    const unique = new Map(this.listAccumulator.map((binding) => [binding.binding_id, binding]));
    this.listAccumulator = undefined;
    this.listContext = undefined;
    this.patch({bindings: [...unique.values()], provenanceKnown: true, listRefreshing: false});
    this.flushWorkerRefresh();
  }
  private refreshAfterTerminal(command: ServiceCommand, flush = true): void {
    const service = managerService(this.state.plugins, this.state.services);
    if (command.service_id !== service?.service_id || !terminalStates.has(command.state) ||
      !["worker.spawn", "worker.enroll", "worker.remove", "worker.configure", "worker.clear", "worker.compact", "controller.acquire", "controller.release", "controller.pause", "controller.stop-task"].includes(command.operation_id)) return;
    const key = `${command.command_id}:${command.revision}`;
    if (this.terminalWorkerChanges.has(key)) return;
    this.terminalWorkerChanges.add(key);
    // A CLI/other-tab command may already be terminal at the next ordinary
    // poll. Include it once, even if it finished during a list/admission.
    this.workerRefreshRequested = true;
    if (flush) this.flushWorkerRefresh();
  }
  private flushWorkerRefresh(): void {
    if (this.workerRefreshRequested && !this.state.listRefreshing && !this.state.admissionBusy && !this.pendingCommand && !this.state.waitingForList) void this.refreshWorkers();
  }
  private async fetchVisibleCommands(): Promise<ServiceCommand[]> {
    const commands: ServiceCommand[] = [];
    let after = this.state.commands.reduce((highest,command)=>Math.max(highest,command.creation_sequence),0);
    if(this.initialCommandLoad){const page=await this.transport.fetchJSON<{commands:ServiceCommand[];next_before_creation_sequence?:number|null}>(`/api/v1/service-commands?order=desc&limit=200`);this.commandBeforeCursor=page.next_before_creation_sequence??undefined;return page.commands;}
    for (;;) {
      const page = await this.transport.fetchJSON<{commands: ServiceCommand[]; has_more: boolean}>(`/api/v1/service-commands?after_creation_sequence=${after}&limit=100`);
      commands.push(...page.commands);
      if (!page.has_more) return commands;
      const next = page.commands.at(-1)?.creation_sequence ?? 0;
      if (next <= after) throw new Error("Teamup returned an invalid service-command cursor.");
      after = next;
    }
  }
  async loadOlderCommands():Promise<void>{const before=this.commandBeforeCursor;if(!before)return;const page=await this.transport.fetchJSON<{commands:ServiceCommand[];next_before_creation_sequence?:number|null}>(`/api/v1/service-commands?order=desc&before_creation_sequence=${before}&limit=200`);this.commandBeforeCursor=page.next_before_creation_sequence??undefined;for(const command of this.state.commands)this.historyReferences.add(command.command_id);for(const command of page.commands)this.historyReferences.add(command.command_id);this.patch({commands:mergeCommands(this.state.commands,page.commands,this.referencedCommands())});}
  hasOlderCommands():boolean{return this.commandBeforeCursor!==undefined;}
  private referencedCommands():Set<string>{return new Set([...this.listCommandIDs.keys(),...this.historyReferences]);}
  private schedulePoll(generation = this.generation): void {
    if (!this.isCurrent(generation) || this.pollTimer !== undefined) return;
    this.pollTimer = this.transport.later(() => { this.pollTimer = undefined; if (!this.isCurrent(generation)) return; void this.refresh(generation).finally(() => this.schedulePoll(generation)); }, 30_000);
  }
  private isCurrent(generation: number): boolean { return this.state.open && !this.stopped && generation === this.generation; }
  private sameListContext(context: ListContext): boolean {
    const service = managerService(this.state.plugins, this.state.services);
    return this.isCurrent(context.generation) && this.listContext === context && service?.service_id === context.serviceID &&
      service.enablement_revision === context.enablementRevision;
  }
  private clearPluginPending(pluginID: string, expected?: string): void {
    if (expected && this.state.pluginPending[pluginID] !== expected) return;
    const next = {...this.state.pluginPending}; delete next[pluginID]; this.patch({pluginPending: next});
  }
  private patch(patch: Partial<RuntimeView>): void { this.state = {...this.state, ...patch}; for (const listener of this.listeners) listener(this.state); }
}

export function mergeCommands(current: ServiceCommand[], incoming: ServiceCommand[], referenced:ReadonlySet<string>=new Set()): ServiceCommand[] {
  const byID = new Map(current.map((command) => [command.command_id, command]));
  for (const command of incoming) {
    const prior = byID.get(command.command_id);
    if (!prior || command.revision >= prior.revision) byID.set(command.command_id, command);
  }
  const sorted=[...byID.values()].sort((left, right) => right.creation_sequence - left.creation_sequence);
  if(sorted.length<=500)return sorted;const keep=new Set(sorted.slice(0,500).map(command=>command.command_id));for(const id of referenced)keep.add(id);return sorted.filter(command=>keep.has(command.command_id));
}
export function decodeBindingSummary(value: unknown): WorkerBindingSummary | undefined {
  if (typeof value !== "object" || value === null) return undefined;
  const binding = value as Partial<WorkerBindingSummary>;
  const valid = typeof binding.binding_id === "string" && typeof binding.origin_command_id === "string" && Number.isSafeInteger(binding.revision) &&
    typeof binding.binding_state === "string" && typeof binding.pause_state === "string" && ["none", "fencing", "pausing", "paused", "resuming", "error"].includes(binding.pause_state) &&
    typeof binding.profile_id === "string" && (typeof binding.member_id === "string" || binding.member_id === null) &&
    typeof binding.conversation_state === "string" && typeof binding.controller_state === "string" && typeof binding.turn_state === "string" &&
    typeof binding.attachment_state === "string" && typeof binding.availability_code === "string" &&
    (typeof binding.availability_observed_at === "string" || binding.availability_observed_at === null) && typeof binding.created_at === "string" && typeof binding.updated_at === "string";
  if (!valid) return undefined;
  const decoded = {...binding} as WorkerBindingSummary;
  const effective = binding.effective_settings;
  const setting = (candidate: unknown, maximum: number) => candidate === null || (typeof candidate === "string" && candidate.length > 0 && candidate.length <= maximum);
  const effectiveKeys = typeof effective === "object" && effective !== null ? Object.keys(effective) : [];
  if (typeof effective !== "object" || effective === null || effectiveKeys.length !== 3 ||
      !effectiveKeys.every((key) => ["model", "reasoning_effort", "observed_at"].includes(key)) ||
      !setting(effective.model, 256) || !setting(effective.reasoning_effort, 128) ||
      typeof effective.observed_at !== "string" || !Number.isFinite(Date.parse(effective.observed_at))) delete decoded.effective_settings;
  else decoded.effective_settings = {model: effective.model, reasoning_effort: effective.reasoning_effort, observed_at: effective.observed_at};
  // Fail closed: only a strict boolean survives; anything else is "not offered".
  const capabilities = binding.conversation_capabilities;
  if (typeof capabilities === "object" && capabilities !== null && typeof capabilities.steer === "boolean") decoded.conversation_capabilities = {steer: capabilities.steer};
  else delete decoded.conversation_capabilities;
  const process=binding.process_summary;
  const oldest=process&&typeof process==="object"?process.oldest_non_helper:undefined;
  if(typeof process!=="object"||process===null||![process.processes,process.unclassified,process.helpers,process.scan_age_seconds,process.stale_after_seconds].every(value=>Number.isSafeInteger(value)&&value>=0)||typeof process.scanned_at!=="string"||!Number.isFinite(Date.parse(process.scanned_at))||(oldest!==undefined&&(typeof oldest!=="object"||oldest===null||typeof oldest.argv0!=="string"||!oldest.argv0||!Number.isSafeInteger(oldest.elapsed_seconds)||oldest.elapsed_seconds<0))) delete decoded.process_summary;
  else decoded.process_summary={processes:process.processes,unclassified:process.unclassified,helpers:process.helpers,scanned_at:process.scanned_at,scan_age_seconds:process.scan_age_seconds,stale_after_seconds:process.stale_after_seconds,...(oldest?{oldest_non_helper:{argv0:oldest.argv0,elapsed_seconds:oldest.elapsed_seconds}}:{})};
  return decoded;
}
function describe(error: unknown): string { return failureText(error); }
