import {useEffect, useMemo, useState, type RefObject} from "react";
import {roomPermissions} from "./admin";
import {correlateBindings, inspectedPauseAdapter, managerConfirmation, managerOperation, managerOperationIDs, managerService, synchronizeBindingFields, type ManagerOperationID, type RuntimeView} from "./runtime";
import type {RoomController} from "./state";
import type {ManagedAdapter, PluginStatus, ServiceCommand, ServiceOperation, ServiceView, WorkerBindingSummary} from "./types";

export function RuntimePanel({controller, close, panelRef}: {controller: RoomController; close: () => void; panelRef?: RefObject<HTMLElement | null>}) {
  const [runtime, setRuntime] = useState<RuntimeView>(() => controller.runtime.current());
  const snapshot = controller.current().snapshot;
  const allowed = Boolean(snapshot && roomPermissions(snapshot).pluginAdministration);
  useEffect(() => controller.runtime.subscribe(setRuntime), [controller]);
  useEffect(() => { if (allowed) void controller.runtime.open(); else controller.runtime.close(); return () => controller.runtime.close(); }, [controller, allowed]);
  if (!snapshot || !allowed) return null;
  const manager = managerService(runtime.plugins, runtime.services);
  const agents = snapshot.members.filter((member) => member.kind === "agent");
  const correlation = correlateBindings(runtime.bindings, agents.map((member) => member.id));
	return <aside ref={panelRef} className="details-panel" role="dialog" aria-modal="true" aria-labelledby="runtime-heading">
    <div className="region-heading"><div><p className="eyebrow">Owner controls</p><h2 id="runtime-heading">Runtime and workers</h2></div><button autoFocus type="button" onClick={close}>Close</button></div>
    <p>Registration and Teamup server lifecycle remain CLI-only. Runtime actions below target the named plugin process; worker actions are owned by the advertised service.</p>
    {runtime.error && <p className="validation-error" role="alert">{runtime.error}</p>}
    <button type="button" disabled={runtime.loading} onClick={() => void controller.runtime.refresh()}>{runtime.loading ? "Refreshing…" : "Refresh runtime"}</button>
    <section><h3>Plugins</h3>{runtime.plugins.length === 0 ? <p>No registered plugins are visible.</p> : runtime.plugins.map((plugin) => <PluginCard key={plugin.plugin_id} plugin={plugin} runtime={runtime} controller={controller} />)}</section>
    <section><h3>Managed workers</h3>{manager ? <>
      <p>Owner service: <strong>{manager.plugin_id}</strong> ({manager.service_id}). Catalog is fresh and ready.</p>
      <ManagerForms service={manager} controller={controller} disabled={runtime.admissionBusy || runtime.listRefreshing || Boolean(runtime.uncertainCommand)} />
      {runtime.provenanceKnown ? <ul className="binding-list">{agents.map((member) => <li key={member.id}><strong>{member.display_name}</strong>{correlation.byMember.has(member.id)
        ? <BindingView binding={correlation.byMember.get(member.id)!} service={manager} controller={controller} disabled={runtime.admissionBusy || runtime.listRefreshing || Boolean(runtime.uncertainCommand)} />
        : <p>Not correlated to a manager binding. No worker controls are shown.</p>}</li>)}</ul>
        : <p>Managed provenance is unknown because worker.list has not answered successfully. No member is guessed to be BYOC or managed.</p>}
    </> : <p>The session manager is absent, stale, unavailable, not ready, or does not advertise operator worker.list v1. Worker controls are hidden.</p>}</section>
    <CommandHistory commands={runtime.commands} plugins={runtime.plugins} />
    {runtime.uncertainCommand && <div className="notice warning"><strong>Uncertain command admission</strong><p>{runtime.uncertainCommand.message}</p><div className="message-actions">
      <button type="button" onClick={() => void controller.runtime.retryUncertainCommand().catch(() => undefined)}>Retry exact request</button>
      <button type="button" onClick={() => controller.runtime.discardUncertainCommand()}>Discard retry token</button></div></div>}
  </aside>;
}

function PluginCard({plugin, runtime, controller}: {plugin: PluginStatus; runtime: RuntimeView; controller: RoomController}) {
  const [error, setError] = useState<string>();
  const pending = runtime.pluginPending[plugin.plugin_id];
  const act = async (action: "disable" | "stop" | "restart") => {
    if (action === "disable" && plugin.plugin_id === "teamup.session-manager" && !window.confirm("Disable session manager and stop its owned controllers? The active controller count is unknown and may change. Native conversations and room history remain.")) return;
    setError(undefined); try { await controller.runtime.pluginAction(plugin.plugin_id, action); } catch (cause) { setError(describe(cause)); }
  };
  const running = plugin.runtime_state === "running";
  return <details className="runtime-card"><summary>{plugin.plugin_id} · {plugin.state}{plugin.enabled ? " · enabled" : ""}</summary>
    <dl className="detail-grid"><dt>Kind</dt><dd>{plugin.component_kind ?? "unknown"}</dd><dt>Selected version</dt><dd>{plugin.observed_version ?? "none"}</dd><dt>Selected manifest</dt><dd>{plugin.manifest_path ?? "none"}</dd><dt>Pinned version</dt><dd>{plugin.pinned_version ?? "not pinned for this server run"}</dd><dt>Pinned manifest</dt><dd>{plugin.pinned_manifest_path ?? "none"}</dd><dt>Running version</dt><dd>{running ? plugin.running_version ?? "unknown" : "not running"}</dd><dt>Enabled</dt><dd>{plugin.enabled ? "yes" : "no"}</dd><dt>Runtime</dt><dd>{plugin.runtime_state ?? "not started"}</dd><dt>Service availability</dt><dd>{plugin.enabled && plugin.component_kind === "service" ? plugin.service_availability ?? "unknown" : "not applicable"}</dd></dl>
    {plugin.last_failure && <p className="validation-error">Last service failure: {plugin.last_failure}</p>}
    <p>Managed adapters: {plugin.managed_adapters.map(adapterLabel).join(", ") || "none"}</p>
    {plugin.restart_needed && <p className="notice warning">The selected bundle differs from this server run's pinned bundle. Restart the Teamup server to use the selected bundle; restarting this plugin process will still use the pinned bundle.</p>}
    {plugin.registration_changed && !plugin.restart_needed && <p className="notice warning">The selected bundle changed since this plugin was enabled.</p>}
    {plugin.resource_disclosures && <details><summary>Informational resource disclosure</summary><pre>{JSON.stringify(plugin.resource_disclosures, null, 2)}</pre></details>}
    {plugin.component_kind !== "client" ? <>
    {plugin.plugin_id === "teamup.discord-bridge" && <p>Configure Discord settings in a terminal with <code>teamup configure teamup.discord-bridge</code> before enabling. Settings are project-local.</p>}
    {error && <p className="validation-error" role="alert">{error}</p>}{pending && <p role="status">Pending: {pending}</p>}
    <div className="message-actions">{!plugin.enabled && <button type="button" disabled={Boolean(pending)} onClick={() => { setError(undefined); void controller.runtime.pluginEnable(plugin).catch((cause) => setError(describe(cause))); }}>Enable</button>}
      {plugin.enabled && <><button type="button" disabled={Boolean(pending)} onClick={() => void act("disable")}>Disable</button><button type="button" disabled={Boolean(pending)} onClick={() => void act("stop")}>Stop owned process</button><button type="button" disabled={Boolean(pending)} onClick={() => void act("restart")}>Restart explicitly</button></>}</div></> : <p>This client is registration-only and manually launched. Project enablement and managed runtime actions do not apply.</p>}
  </details>;
}

function adapterLabel(adapter: ManagedAdapter): string { return `${adapter.adapter_id}/${adapter.adapter_version}/${adapter.subject_namespace}`; }

function ManagerForms({service, controller, disabled}: {service: ServiceView; controller: RoomController; disabled: boolean}) {
  const commands = controller.runtime.current().commands;
  const optionsResult = commands.filter((command) => command.service_id === service.service_id && command.operation_id === "worker.spawn-options" && command.state === "succeeded")
    .sort((left, right) => right.creation_sequence - left.creation_sequence)[0]?.result;
  const spawnOptions = readSpawnOptions(optionsResult);
  const [optionsError, setOptionsError] = useState<string>();
  return <div className="manager-forms">
    {optionsError && <p className="validation-error" role="alert">{optionsError}</p>}
    {managerOperationIDs.map((id) => {
      const operation = managerOperation(service, id);
      if (!operation) return null;
      if (id === "controller.pause" || id === "controller.release" || id === "controller.stop-task") return null;
      if (id === "worker.list") return <button disabled={disabled} key={id} type="button" onClick={() => void controller.runtime.refreshWorkers()}>Refresh worker bindings</button>;
      if (id === "worker.spawn-options") return <button disabled={disabled} key={id} type="button" onClick={() => { setOptionsError(undefined); void controller.runtime.submitManager(id, {}).catch((cause) => setOptionsError(describe(cause))); }}>Load worker launch choices</button>;
      return <ManagerOperationForm disabled={disabled} key={id} id={id} operation={operation} service={service} controller={controller} spawnOptions={spawnOptions} />;
    })}
  </div>;
}

interface SpawnHarnessOption { harness_id: string; availability_code: string; reason: string | null; model_selection: "catalog" | "explicit" | "unavailable"; default_model: string | null; default_reasoning_effort: string | null; models: Array<{model: string; reasoning_efforts: string[]}> }
interface SpawnOptions { observed_at: string; harnesses: SpawnHarnessOption[] }
// Discovery is read-only. A managed launch may prepare project connector
// settings before it can report a remaining prerequisite such as hook trust.
// Do not turn that pre-launch observation into a permanent UI admission gate.
export function canAttemptWorkerLaunch(entry: SpawnHarnessOption): boolean {
  return entry.model_selection !== "unavailable" || entry.availability_code === "unverified";
}
export function supportedWorkerHarnesses(operation: ServiceOperation, options: SpawnOptions | undefined): SpawnHarnessOption[] {
  if (!options) return [];
  if (operation.id !== "worker.enroll") return options.harnesses;
  const harnessField = record(record(operation.input_schema.properties)?.harness_id);
  const advertised = Array.isArray(harnessField?.enum) ? new Set(harnessField.enum.filter((value): value is string => typeof value === "string")) : new Set<string>();
  return options.harnesses.filter((entry) => advertised.has(entry.harness_id));
}
function readSpawnOptions(value: unknown): SpawnOptions | undefined {
  const result = record(value);
  if (!result || typeof result.observed_at !== "string" || !Array.isArray(result.harnesses)) return undefined;
  const harnesses = result.harnesses.filter((item): item is SpawnHarnessOption => {
    const entry = record(item);
    return Boolean(entry && typeof entry.harness_id === "string" && typeof entry.availability_code === "string" &&
      (entry.model_selection === "catalog" || entry.model_selection === "explicit" || entry.model_selection === "unavailable") && Array.isArray(entry.models));
  });
  return {observed_at: result.observed_at, harnesses};
}

function ManagerOperationForm({id, operation, service, controller, binding, disabled, spawnOptions}: {id: ManagerOperationID; operation: ServiceOperation; service: ServiceView; controller: RoomController; binding?: WorkerBindingSummary; disabled: boolean; spawnOptions?: SpawnOptions}) {
  const [fields, setFields] = useState<Record<string, string>>({binding_id: binding?.binding_id ?? "", expected_revision: binding ? String(binding.revision) : "", limit: "100"});
  const [error, setError] = useState<string>();
	useEffect(() => {
		if (binding) setFields((current) => synchronizeBindingFields(current, binding));
	}, [binding?.binding_id, binding?.revision]);
  const set = (key: string, value: string) => setFields((current) => ({...current, [key]: value}));
  const labels: Record<ManagerOperationID, string> = {"worker.spawn-options": "Load worker launch choices", "worker.spawn": "Spawn worker", "worker.enroll": "Enroll exact conversation", "worker.list": "List workers", "worker.inspect": "Inspect binding", "worker.configure-options": "Load configuration choices", "worker.configure": "Configure worker", "controller.acquire": "Acquire controller", "controller.release": "Release controller", "controller.pause": "Pause worker", "controller.stop-task": "Stop task"};
  const launch = id === "worker.spawn" || id === "worker.enroll";
  const harnessChoices = supportedWorkerHarnesses(operation, spawnOptions);
  const selectedHarness = harnessChoices.find((entry) => entry.harness_id === fields.harness_id);
  const selectedModel = selectedHarness?.models.find((entry) => entry.model === (fields.model || selectedHarness.default_model));
  const presetOnly = selectedHarness?.availability_code === "unverified" && selectedHarness.model_selection === "unavailable";
  const modelRequired = id === "worker.spawn" && selectedHarness && (selectedHarness.model_selection === "catalog" || selectedHarness.model_selection === "explicit") && !selectedHarness.default_model && !fields.model && !fields.profile_id;
  const launchUnavailable = launch && (!selectedHarness || !canAttemptWorkerLaunch(selectedHarness) || Boolean(modelRequired));
  const submit = async (event: React.FormEvent) => {
    event.preventDefault(); setError(undefined);
    const confirmation = managerConfirmation(operation, service);
    if (confirmation && !window.confirm(confirmation)) return;
    try { await controller.runtime.submitManager(id, fields); } catch (cause) { setError(describe(cause)); }
  };
  return <form className="compact-form operation-form" onSubmit={submit}><fieldset disabled={disabled}><legend>{labels[id]}</legend><p>{operation.description}</p>
    {launch && <><p>Observed launch choices: {spawnOptions?.observed_at ?? "not loaded"}. Refresh before creating a worker; discovery is not a reservation. Launch may prepare connector settings, then report a remaining prerequisite before creating a conversation.</p>
      <label>Harness<select required value={selectedHarness?.harness_id ?? ""} onChange={(event) => setFields((current) => ({...current, harness_id: event.target.value, model: "", reasoning_effort: ""}))}><option value="">Choose a harness</option>{harnessChoices.map((entry) => <option key={entry.harness_id} value={entry.harness_id} disabled={!canAttemptWorkerLaunch(entry)}>{entry.harness_id}{entry.reason ? ` — ${entry.reason}` : ""}</option>)}</select></label>
      {selectedHarness?.model_selection === "catalog" && <label>Model<select value={fields.model ?? ""} onChange={(event) => setFields((current) => ({...current, model: event.target.value, reasoning_effort: ""}))}><option value="" disabled={id === "worker.spawn" && !selectedHarness.default_model}>{id === "worker.enroll" ? "Keep existing conversation settings" : `Use observed default${selectedHarness.default_model ? ` (${selectedHarness.default_model})` : " (unknown)"}`}</option>{selectedHarness.models.map((entry) => <option key={entry.model} value={entry.model}>{entry.model}</option>)}</select></label>}
      {selectedHarness?.model_selection === "explicit" && <label>Model (validated before creation)<input required={id === "worker.spawn" && !selectedHarness.default_model} value={fields.model ?? ""} onChange={(event) => set("model", event.target.value)} placeholder={id === "worker.enroll" ? "Keep existing conversation settings" : selectedHarness.default_model ?? "Exact native model ID"} /></label>}
      {selectedModel && selectedModel.reasoning_efforts.length > 0 && <label>Reasoning effort<select value={fields.reasoning_effort ?? ""} onChange={(event) => set("reasoning_effort", event.target.value)}><option value="">Use observed default{selectedHarness?.default_reasoning_effort ? ` (${selectedHarness.default_reasoning_effort})` : ""}</option>{selectedModel.reasoning_efforts.map((effort) => <option key={effort} value={effort}>{effort}</option>)}</select></label>}
      <label>Profile ID (optional preset)<input value={fields.profile_id ?? ""} onChange={(event) => set("profile_id", event.target.value)} /></label>
      {presetOnly && <p>This harness cannot enumerate model and effort choices. Leave the optional preset blank to use its provider default, or name a preset; Teamup will validate the launch before creating a conversation.</p>}
      {selectedHarness?.reason && <p>{selectedHarness.reason}</p>}
    </>}
    {id === "worker.enroll" && <label>Exact native conversation ID<input required value={fields.native_conversation_id ?? ""} onChange={(event) => set("native_conversation_id", event.target.value)} /></label>}
    {["worker.inspect", "worker.configure-options", "worker.configure", "controller.acquire", "controller.release", "controller.pause", "controller.stop-task"].includes(id) && <label>Binding ID<input required={id !== "worker.inspect"} value={fields.binding_id ?? ""} onChange={(event) => set("binding_id", event.target.value)} /></label>}
    {id === "worker.inspect" && <label>Originating command ID (use instead of binding ID)<input value={fields.origin_command_id ?? ""} onChange={(event) => set("origin_command_id", event.target.value)} /></label>}
    {["worker.configure", "controller.acquire", "controller.release", "controller.pause", "controller.stop-task"].includes(id) && <label>Expected binding revision<input required type="number" min="1" value={fields.expected_revision ?? ""} onChange={(event) => set("expected_revision", event.target.value)} /></label>}
    {id === "worker.configure" && <><label>Model (optional)<input value={fields.model ?? ""} onChange={(event) => set("model", event.target.value)} /></label><label>Reasoning effort (optional)<input value={fields.reasoning_effort ?? ""} onChange={(event) => set("reasoning_effort", event.target.value)} /></label></>}
    {error && <p className="validation-error" role="alert">{error}</p>}<button type="submit" disabled={Boolean(launchUnavailable)}>{labels[id]}</button></fieldset>
  </form>;
}

function BindingView({binding, service, controller, disabled}: {binding: WorkerBindingSummary; service: ServiceView; controller: RoomController; disabled: boolean}) {
  const busy = binding.availability_code === "busy";
  const pauseAdapter = inspectedPauseAdapter(binding, controller.runtime.current().commands, service.service_id);
  const pauseSupported = pauseAdapter === "codex-app-server" || pauseAdapter === "claude-stream-json";
  const canPause = pauseSupported && binding.pause_state === "none" && binding.binding_state === "managed" && binding.controller_state === "ready" &&
    (binding.turn_state === "idle" || binding.turn_state === "working");
  const canStopTask = pauseAdapter === "codex-app-server" && binding.pause_state === "pausing" && binding.binding_state === "managed" &&
    binding.controller_state === "ready" && binding.turn_state === "working";
  const canRelease = binding.pause_state === "none" && binding.controller_state === "ready" && binding.turn_state === "idle";
  const canAcquire = !busy && (binding.pause_state === "none" || binding.pause_state === "paused") && binding.binding_state === "managed" &&
    binding.controller_state === "none" && binding.turn_state === "idle";
  const pauseOperation = managerOperation(service, "controller.pause");
  const stopTaskOperation = managerOperation(service, "controller.stop-task");
  return <div className="binding"><dl className="detail-grid"><dt>Binding</dt><dd>{binding.binding_id} · revision {binding.revision}</dd><dt>Binding state</dt><dd>{binding.binding_state}</dd><dt>Pause</dt><dd>{binding.pause_state}</dd><dt>Conversation</dt><dd>{binding.conversation_state}</dd><dt>Controller</dt><dd>{binding.controller_state}</dd><dt>Turn</dt><dd>{binding.turn_state}</dd><dt>Attachment</dt><dd>{binding.attachment_state}</dd><dt>Provider availability</dt><dd>{binding.availability_code} · evidence {binding.availability_observed_at ?? "unavailable"}</dd></dl>
    {binding.pause_state === "fencing" && <p>Pause is confirming the delivery block. Inspect this binding for current status.</p>}
    {binding.pause_state === "pausing" && <p>Pausing — new deliveries are blocked. The current task may still be running; controller release is pending.</p>}
    {binding.pause_state === "paused" && <p>Paused — new deliveries are blocked and the managed controller is released. Acquire controller to resume.</p>}
    {binding.pause_state === "resuming" && <p>Resuming — deliveries remain blocked until the exact controller is attached.</p>}
    {binding.pause_state === "error" && <p>Pause or resume needs attention. Inspect this binding before another control action.</p>}
    {busy && <p>Provider reports busy/external control. Teamup offers no takeover.</p>}
    {(["worker.inspect", "worker.configure-options", "worker.configure", "controller.release"] as ManagerOperationID[]).map((id) => {
      const operation = managerOperation(service, id); return operation && (id !== "controller.release" || canRelease) ? <ManagerOperationForm disabled={disabled} key={id} id={id} operation={operation} service={service} controller={controller} binding={binding} /> : null;
    })}
    {pauseOperation && canPause && <ManagerOperationForm disabled={disabled} id="controller.pause" operation={pauseOperation} service={service} controller={controller} binding={binding} />}
    {stopTaskOperation && canStopTask && <ManagerOperationForm disabled={disabled} id="controller.stop-task" operation={stopTaskOperation} service={service} controller={controller} binding={binding} />}
    {pauseOperation && binding.pause_state === "none" && !pauseAdapter && <p>Inspect this binding to check whether Pause is supported.</p>}
    {canAcquire && managerOperation(service, "controller.acquire") && <ManagerOperationForm disabled={disabled} id="controller.acquire" operation={managerOperation(service, "controller.acquire")!} service={service} controller={controller} binding={binding} />}
  </div>;
}

export function CommandHistory({commands, plugins}: {commands: ServiceCommand[]; plugins: PluginStatus[]}) {
  const pluginByService = useMemo(() => new Map(plugins.filter((plugin) => plugin.service_id).map((plugin) => [plugin.service_id!, plugin.plugin_id])), [plugins]);
  return <section><h3>Service command outcomes</h3>{commands.length === 0 ? <p>No visible commands.</p> : <ol className="command-list">{commands.map((command) => <li key={command.command_id}><strong>{command.operation_id}@{command.operation_version}</strong> · {command.state}<p>Owner: {pluginByService.get(command.service_id) ?? "unknown plugin"} ({command.service_id})</p>
    {command.terminal_code && <p>Code: {command.terminal_code}</p>}{command.terminal_summary && <p>{command.terminal_summary}</p>}{command.result && <details><summary>Result</summary><pre>{JSON.stringify(command.result, null, 2)}</pre></details>}
    {command.operation_id === "worker.inspect" && command.state === "succeeded" && command.result && <InspectionResult result={command.result} />}
    {command.operation_id === "worker.configure-options" && command.state === "succeeded" && command.result && <ConfigurationChoices result={command.result} />}
    {command.operation_id === "controller.stop-task" && command.state === "succeeded" && <p>Codex confirmed the exact task ended as interrupted. Inspect the worker for its current Pause status.</p>}
    {command.operation_id === "controller.stop-task" && command.state === "outcome_unknown" && <p>Stop task outcome is unknown: the task may have been interrupted. No automatic retry is performed. Inspect the worker and native conversation before choosing another action.</p>}
    {command.operation_id !== "controller.stop-task" && command.state === "outcome_unknown" && <p>No automatic retry is performed. Inspect provider state before any new command.</p>}{command.state === "failed" && <p>The exact operation failed. No replacement worker or conversation is created.</p>}</li>)}</ol>}</section>;
}

function InspectionResult({result}: {result: Record<string, unknown>}) {
  const requested = record(result.requested_settings); const effective = record(result.effective_settings);
  const availability = record(result.availability); const timestamps = record(result.timestamps);
  return <section className="configuration-choices"><h4>Inspected managed binding</h4><dl className="detail-grid">
    <dt>Room member</dt><dd>{display(result.member_id)}</dd><dt>Binding / revision</dt><dd>{display(result.binding_id)} / {display(result.revision)}</dd>
    <dt>Origin command</dt><dd>{display(result.origin_command_id)}</dd><dt>Native conversation ID</dt><dd>{display(result.native_conversation_id)}</dd>
    <dt>Binding state</dt><dd>{display(result.binding_state)}</dd><dt>Pause state</dt><dd>{display(result.pause_state)}</dd><dt>Adapter</dt><dd>{display(result.adapter_id)}</dd><dt>Conversation state</dt><dd>{display(result.conversation_state)}</dd>
    <dt>Controller state</dt><dd>{display(result.controller_state)}</dd><dt>Turn state</dt><dd>{display(result.turn_state)}</dd>
    <dt>Attachment state</dt><dd>{display(result.attachment_state)}</dd><dt>Provider availability</dt><dd>{display(availability?.code)} · evidence {display(availability?.observed_at)} · {display(availability?.summary)}</dd>
    <dt>Requested configuration</dt><dd>{display(requested?.model)} / {display(requested?.reasoning_effort)}</dd><dt>Effective configuration</dt><dd>{display(effective?.model)} / {display(effective?.reasoning_effort)}</dd>
    <dt>Created</dt><dd>{display(timestamps?.created_at)}</dd><dt>Last online</dt><dd>{display(timestamps?.last_online_at)}</dd>
  </dl></section>;
}

function ConfigurationChoices({result}: {result: Record<string, unknown>}) {
  const models = Array.isArray(result.models) ? result.models.filter((value): value is Record<string, unknown> => typeof value === "object" && value !== null) : [];
  return <section className="configuration-choices"><h4>Read-only configuration choices</h4>
    <p>Requested: {JSON.stringify(result.requested ?? null)} · Effective: {JSON.stringify(result.effective ?? null)}</p>
    {models.length === 0 ? <p>No model choices were returned.</p> : <ul>{models.map((model, index) => <li key={`${String(model.model)}-${index}`}><strong>{String(model.display_name ?? model.model ?? "unknown")}</strong> ({String(model.model ?? "unknown")}) · efforts {Array.isArray(model.reasoning_efforts) ? model.reasoning_efforts.map(String).join(", ") : "unknown"}{model.hidden === true ? " · hidden" : ""}</li>)}</ul>}
    <p>Choices are informational. Teamup never auto-submits a configuration change.</p></section>;
}

function record(value: unknown): Record<string, unknown> | undefined { return typeof value === "object" && value !== null && !Array.isArray(value) ? value as Record<string, unknown> : undefined; }
function display(value: unknown): string { return typeof value === "string" || typeof value === "number" || typeof value === "boolean" ? String(value) : value === null ? "none" : "unknown"; }

function describe(error: unknown): string { return error instanceof Error ? error.message : "Operation failed."; }
