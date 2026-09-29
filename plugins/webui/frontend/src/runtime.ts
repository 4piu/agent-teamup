import {validateMethodArguments} from "./composition";
import {TransportResponseLostError, type RoomTransport} from "./transport";
import type {ManagedAdapter, PluginPermission, PluginStatus, ServiceCommand, ServiceOperation, ServiceView, WorkerBindingSummary} from "./types";

export const managerPluginID = "teamup.session-manager";
export const managerOperationIDs = ["worker.spawn-options", "worker.spawn", "worker.enroll", "worker.list", "worker.inspect", "worker.configure-options", "worker.configure", "controller.acquire", "controller.release"] as const;
export type ManagerOperationID = typeof managerOperationIDs[number];
export const foregroundRunPending = "run request owns this foreground generation";

export function pluginActionDisabled(action: "disable" | "run" | "stop" | "restart", pending?: string): boolean {
  if (!pending) return false;
  return action === "run" || action === "disable" || pending !== foregroundRunPending;
}

export interface RuntimeView {
  open: boolean;
  loading: boolean;
  error?: string;
  plugins: PluginStatus[];
  services: ServiceView[];
  commands: ServiceCommand[];
  bindings: WorkerBindingSummary[];
  provenanceKnown: boolean;
  admissionBusy: boolean;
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

export function managerOperation(service: ServiceView | undefined, id: ManagerOperationID): ServiceOperation | undefined {
  const version = id === "worker.spawn" || id === "worker.enroll" ? 2 : 1;
  return service?.operations.find((operation) => operation.id === id && operation.version === version && operation.allowed_callers.includes("operator"));
}

export function managerArguments(id: ManagerOperationID, fields: Record<string, string | number | undefined>): Record<string, unknown> {
  switch (id) {
    case "worker.spawn-options": return fields.harness_id ? {harness_id: String(fields.harness_id)} : {};
    case "worker.spawn":
    case "worker.enroll": {
      const result: Record<string, unknown> = {harness_id: requiredString(fields.harness_id, "harness")};
      if (fields.model) result.model = String(fields.model);
      if (fields.reasoning_effort) result.reasoning_effort = String(fields.reasoning_effort);
      if (fields.profile_id) result.profile_id = String(fields.profile_id);
      if (id === "worker.enroll") result.native_conversation_ref = requiredString(fields.native_conversation_ref, "conversation reference");
      return result;
    }
    case "worker.list": return {...(fields.limit ? {limit: Number(fields.limit)} : {}), ...(fields.cursor ? {cursor: String(fields.cursor)} : {})};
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
    case "controller.acquire":
    case "controller.release": return {binding_id: requiredString(fields.binding_id, "binding"), expected_revision: requiredRevision(fields.expected_revision)};
  }
}

export function managerConfirmation(operation: ServiceOperation, service: ServiceView): string | undefined {
  if (!operation.destructive) return undefined;
  const effect: Record<string, string> = {
    "worker.spawn": "create a new pinned native conversation and managed room worker",
    "worker.enroll": "adopt the exact existing native conversation into managed control",
    "worker.configure": "change provider configuration while keeping the same worker identity and conversation",
    "controller.acquire": "acquire native writer control for the exact pinned conversation",
    "controller.release": "stop Teamup control and release the native conversation for external use"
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

function requiredString(value: string | number | undefined, name: string): string {
  if (typeof value !== "string" || value.length === 0) throw new Error(`${name} is required.`);
  return value;
}
function requiredRevision(value: string | number | undefined): number {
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

const terminalStates = new Set(["succeeded", "failed", "outcome_unknown", "cancelled"]);

export class RuntimeController {
  private state: RuntimeView = {open: false, loading: false, plugins: [], services: [], commands: [], bindings: [], provenanceKnown: false, admissionBusy: false, listRefreshing: false, pluginPending: {}};
  private readonly listeners = new Set<(state: RuntimeView) => void>();
  private pollTimer?: number;
  private commandTimers = new Map<string, number>();
  private pendingCommand?: PendingCommand;
  private runControllers = new Map<string, AbortController>();
  private stopped = false;
  private listServiceKey?: string;
  private listAccumulator?: WorkerBindingSummary[];
  private listContext?: ListContext;
  private readonly listCommandIDs = new Map<string, ListContext>();
  private generation = 0;
  private refreshRequest = 0;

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
    this.listServiceKey = undefined;
    this.listAccumulator = undefined;
    this.listContext = undefined;
    this.listCommandIDs.clear();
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
    this.listAccumulator = undefined;
    this.listContext = undefined;
    this.listServiceKey = undefined;
    this.listCommandIDs.clear();
    this.patch({listRefreshing: false, provenanceKnown: false});
  }
  stop(): void {
    this.stopped = true;
    this.close();
    for (const controller of this.runControllers.values()) controller.abort();
    this.runControllers.clear();
  }

  async refresh(generation = this.generation): Promise<void> {
    if (!this.isCurrent(generation)) return;
	const request = ++this.refreshRequest;
    this.patch({loading: true, error: undefined});
    try {
      const [pluginDocument, serviceDocument, commands] = await Promise.all([
        this.transport.fetchJSON<{plugins: PluginStatus[]}>("/api/v1/plugins"),
        this.transport.fetchJSON<{services: ServiceView[]}>("/api/v1/services"),
        this.fetchAllVisibleCommands()
      ]);
      if (!this.isCurrent(generation) || request !== this.refreshRequest) return;
      const mergedCommands = mergeCommands(this.state.commands, commands);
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
      this.patch({plugins: pluginDocument.plugins, services: serviceDocument.services, commands: mergedCommands, loading: false,
        ...(!service || serviceChanged ? {provenanceKnown: false, listRefreshing: false} : {})});
      for (const command of mergedCommands) if (!terminalStates.has(command.state)) this.observe(command.command_id, generation);
      if (service && this.listServiceKey !== serviceKey) {
        this.listServiceKey = serviceKey;
        void this.refreshWorkers(undefined, generation);
      }
    } catch (error) {
      if (this.isCurrent(generation) && request === this.refreshRequest) this.patch({loading: false, error: describe(error), provenanceKnown: false});
    }
  }

  async pluginEnable(plugin: PluginStatus, permissions: PluginPermission[], adapters: ManagedAdapter[]): Promise<void> {
    if (plugin.component_kind === "client") throw new Error("Client plugins are registered and launched manually; project enablement does not apply.");
    if (permissions.length !== plugin.requested_permissions.length || !plugin.requested_permissions.every((permission) => permissions.includes(permission))) {
      throw new Error("Approved permissions must exactly equal the plugin's requested permissions.");
    }
    const requested = plugin.requested_managed_adapters ?? [];
    if (adapters.length !== requested.length || !requested.every((adapter) => adapters.some((approved) => adapter.adapter_id === approved.adapter_id && adapter.adapter_version === approved.adapter_version && adapter.subject_namespace === approved.subject_namespace))) {
      throw new Error("Approved managed adapters must exactly equal the plugin's requested adapters.");
    }
    await this.transport.fetchJSON(`/api/v1/plugins/${encodeURIComponent(plugin.plugin_id)}/enablement`, {method: "PUT", headers: {"Content-Type": "application/json"}, body: JSON.stringify({
      expected_revision: plugin.enablement_revision ?? 0, approved_permissions: permissions, approved_managed_adapters: adapters
    })});
    await this.refresh();
  }
  async pluginAction(pluginID: string, action: "disable" | "run" | "stop" | "restart"): Promise<void> {
    if (this.state.plugins.find((plugin) => plugin.plugin_id === pluginID)?.component_kind === "client") throw new Error("Client plugins have no managed runtime actions.");
    if (action === "run") {
      if (this.runControllers.has(pluginID)) return;
      const controller = new AbortController();
      this.runControllers.set(pluginID, controller);
      this.patch({pluginPending: {...this.state.pluginPending, [pluginID]: foregroundRunPending}});
      void this.transport.fetchJSON(`/api/v1/plugins/${encodeURIComponent(pluginID)}:run`, {method: "POST", signal: controller.signal})
        .catch((error) => { if (!controller.signal.aborted) this.patch({error: describe(error)}); })
        .finally(() => { this.runControllers.delete(pluginID); this.clearPluginPending(pluginID, foregroundRunPending); if (this.state.open) void this.refresh(); });
      return;
    }
    this.patch({pluginPending: {...this.state.pluginPending, [pluginID]: action}});
    try { await this.transport.fetchJSON(`/api/v1/plugins/${encodeURIComponent(pluginID)}:${action}`, {method: "POST"}); await this.refresh(); }
    finally { this.clearPluginPending(pluginID, action); }
  }

  async submitManager(operationID: ManagerOperationID, fields: Record<string, string | number | undefined>): Promise<ServiceCommand> {
    if (this.state.admissionBusy || this.pendingCommand) throw new Error("Another command admission or exact-request retry is still in progress.");
    if (this.state.listRefreshing && operationID !== "worker.list") throw new Error("Worker provenance refresh must finish before another manager command is admitted.");
    const service = managerService(this.state.plugins, this.state.services);
    const operation = managerOperation(service, operationID);
    if (!service || !operation) throw new Error("That exact manager operation is not currently available.");
    const argumentsValue = managerArguments(operationID, fields);
    const validation = validateMethodArguments(JSON.stringify(argumentsValue), [{method_id: operation.id, contract_version: operation.version,
      display_label: operation.id, arguments_schema: operation.input_schema, maximum_arguments_bytes: 262144, success_boundary: operation.description}]);
    if (validation.errors.length > 0) throw new Error(validation.errors.join(" "));
    const pending = {serviceID: service.service_id, operation, arguments: argumentsValue, idempotencyKey: crypto.randomUUID(), generation: this.generation};
    this.pendingCommand = pending;
    this.patch({admissionBusy: true});
    return await this.performCommand(pending);
  }
  async retryUncertainCommand(): Promise<ServiceCommand> {
    if (!this.pendingCommand || !this.state.uncertainCommand) throw new Error("There is no uncertain command to retry.");
    const operationID = this.pendingCommand.operation.id;
    this.pendingCommand.generation = this.generation;
    if (operationID === "worker.list" && !this.listContext) {
      const service = managerService(this.state.plugins, this.state.services);
      if (!service || service.service_id !== this.pendingCommand.serviceID) throw new Error("The manager service changed before the exact retry.");
      this.listContext = {generation: this.generation, serviceID: service.service_id, enablementRevision: service.enablement_revision};
      this.listAccumulator = [];
      this.patch({listRefreshing: true, provenanceKnown: false});
    }
    this.patch({admissionBusy: true});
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
      this.listContext = {generation, serviceID: service.service_id, enablementRevision: service.enablement_revision};
      this.listAccumulator = []; this.patch({provenanceKnown: false, listRefreshing: true});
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
      this.pendingCommand = undefined;
      this.patch({commands: mergeCommands(this.state.commands, [response.command]), uncertainCommand: undefined, admissionBusy: false});
      if (!terminalStates.has(response.command.state)) this.observe(response.command.command_id, pending.generation);
      else if (response.command.operation_id !== "worker.list") this.refreshAfterTerminal(response.command);
      return response.command;
    } catch (error) {
      if (error instanceof TransportResponseLostError) this.patch({uncertainCommand: {operationID: pending.operation.id, message: "The command may have been admitted. Retry only this exact request with its existing idempotency key. Discarding the retry token and submitting again may duplicate the effect."}, admissionBusy: false});
      else {
        this.pendingCommand = undefined;
        const failedList = pending.operation.id === "worker.list";
        if (failedList) { this.listAccumulator = undefined; this.listContext = undefined; }
        this.patch({uncertainCommand: undefined, admissionBusy: false, ...(failedList ? {listRefreshing: false, provenanceKnown: false} : {})});
      }
      throw error;
    }
  }

  private observe(commandID: string, generation = this.generation): void {
    if (!this.isCurrent(generation) || this.commandTimers.has(commandID)) return;
    const timer = this.transport.later(() => {
      this.commandTimers.delete(commandID);
      if (!this.isCurrent(generation)) return;
      void this.transport.fetchJSON<{command: ServiceCommand}>(`/api/v1/service-commands/${encodeURIComponent(commandID)}`)
        .then((response) => {
          if (!this.isCurrent(generation)) return;
          this.patch({commands: mergeCommands(this.state.commands, [response.command])});
          this.consumeCommand(response.command);
          if (!terminalStates.has(response.command.state)) this.observe(commandID, generation);
        }).catch((error) => { if (this.isCurrent(generation)) { this.patch({error: describe(error)}); this.observe(commandID, generation); } });
    }, 1000);
    this.commandTimers.set(commandID, timer);
  }

  private consumeCommand(command: ServiceCommand): void {
    if (!terminalStates.has(command.state)) return;
    if (command.operation_id !== "worker.list") { this.refreshAfterTerminal(command); return; }
    const context = this.listCommandIDs.get(command.command_id);
    if (!context) return;
    this.listCommandIDs.delete(command.command_id);
    if (!this.sameListContext(context)) return;
    if (command.state !== "succeeded") { this.listAccumulator = undefined; this.listContext = undefined; this.patch({provenanceKnown: false, listRefreshing: false}); return; }
    const result = command.result;
    const operation = managerOperation(managerService(this.state.plugins, this.state.services), "worker.list");
    const resultValidation = result && operation ? validateMethodArguments(JSON.stringify(result), [{
      method_id: operation.id, contract_version: operation.version, display_label: `${operation.id} result`,
      arguments_schema: operation.result_schema, maximum_arguments_bytes: 262144, success_boundary: operation.description
    }]) : {errors: ["The worker.list result cannot be validated against the current service catalog."]};
    if (resultValidation.errors.length > 0 || !result || !Array.isArray(result.bindings) || !result.bindings.every(isBindingSummary) || !this.listAccumulator || !(result.next_cursor === null || (typeof result.next_cursor === "string" && result.next_cursor.length > 0))) {
      this.listAccumulator = undefined; this.listContext = undefined; this.patch({provenanceKnown: false, listRefreshing: false}); return;
    }
    this.listAccumulator.push(...result.bindings);
    if (typeof result.next_cursor === "string" && result.next_cursor) { void this.refreshWorkers(result.next_cursor, context.generation); return; }
    const unique = new Map(this.listAccumulator.map((binding) => [binding.binding_id, binding]));
    this.listAccumulator = undefined;
    this.listContext = undefined;
    this.patch({bindings: [...unique.values()], provenanceKnown: true, listRefreshing: false});
  }
  private refreshAfterTerminal(command: ServiceCommand): void {
    if (command.state === "succeeded" && ["worker.spawn", "worker.enroll", "worker.configure", "controller.acquire", "controller.release"].includes(command.operation_id)) {
      void this.refreshWorkers();
    }
  }
  private async fetchAllVisibleCommands(): Promise<ServiceCommand[]> {
    const commands: ServiceCommand[] = [];
    let after = 0;
    for (;;) {
      const page = await this.transport.fetchJSON<{commands: ServiceCommand[]; has_more: boolean}>(`/api/v1/service-commands?after_creation_sequence=${after}&limit=100`);
      commands.push(...page.commands);
      if (!page.has_more) return commands;
      const next = page.commands.at(-1)?.creation_sequence ?? 0;
      if (next <= after) throw new Error("Teamup returned an invalid service-command cursor.");
      after = next;
    }
  }
  private schedulePoll(generation = this.generation): void {
    if (!this.isCurrent(generation) || this.pollTimer !== undefined) return;
    this.pollTimer = this.transport.later(() => { this.pollTimer = undefined; if (!this.isCurrent(generation)) return; void this.refresh(generation).finally(() => this.schedulePoll(generation)); }, 2000);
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

function mergeCommands(current: ServiceCommand[], incoming: ServiceCommand[]): ServiceCommand[] {
  const byID = new Map(current.map((command) => [command.command_id, command]));
  for (const command of incoming) {
    const prior = byID.get(command.command_id);
    if (!prior || command.revision >= prior.revision) byID.set(command.command_id, command);
  }
  return [...byID.values()].sort((left, right) => right.creation_sequence - left.creation_sequence);
}
function isBindingSummary(value: unknown): value is WorkerBindingSummary {
  if (typeof value !== "object" || value === null) return false;
  const binding = value as Partial<WorkerBindingSummary>;
  return typeof binding.binding_id === "string" && typeof binding.origin_command_id === "string" && Number.isSafeInteger(binding.revision) &&
    typeof binding.binding_state === "string" && typeof binding.profile_id === "string" && (typeof binding.member_id === "string" || binding.member_id === null) &&
    typeof binding.conversation_state === "string" && typeof binding.controller_state === "string" && typeof binding.turn_state === "string" &&
    typeof binding.attachment_state === "string" && typeof binding.availability_code === "string" &&
    (typeof binding.availability_observed_at === "string" || binding.availability_observed_at === null) && typeof binding.created_at === "string" && typeof binding.updated_at === "string";
}
function describe(error: unknown): string { return error instanceof Error ? error.message : "Runtime request failed."; }
