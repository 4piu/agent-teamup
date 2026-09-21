import {useEffect, useMemo, useState, type RefObject} from "react";
import {roomPermissions} from "./admin";
import {correlateBindings, managerConfirmation, managerOperation, managerOperationIDs, managerService, pluginActionDisabled, type ManagerOperationID, type RuntimeView} from "./runtime";
import type {RoomController} from "./state";
import type {PluginPermission, PluginStatus, ServiceCommand, ServiceOperation, ServiceView, WorkerBindingSummary} from "./types";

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
  const [startup, setStartup] = useState<"manual" | "with_project">(plugin.startup_mode ?? "manual");
  const [config, setConfig] = useState(plugin.config_path ?? "");
  const [permissions, setPermissions] = useState<PluginPermission[]>(plugin.approved_permissions.filter((permission) => plugin.requested_permissions.includes(permission)));
  const [reviewed, setReviewed] = useState(false); const [error, setError] = useState<string>();
	useEffect(() => {
		setStartup(plugin.startup_mode ?? "manual");
		setConfig(plugin.config_path ?? "");
		setPermissions(plugin.approved_permissions.filter((permission) => plugin.requested_permissions.includes(permission)));
		setReviewed(false);
	}, [plugin.registration_revision, plugin.enablement_revision]);
  const pending = runtime.pluginPending[plugin.plugin_id];
  const exactPermissions = permissions.length === plugin.requested_permissions.length && plugin.requested_permissions.every((permission) => permissions.includes(permission));
  const act = async (action: "disable" | "run" | "stop" | "restart") => { setError(undefined); try { await controller.runtime.pluginAction(plugin.plugin_id, action); } catch (cause) { setError(describe(cause)); } };
  return <details className="runtime-card"><summary>{plugin.plugin_id} · {plugin.state}{plugin.enabled ? " · enabled" : ""}</summary>
    <dl className="detail-grid"><dt>Kind</dt><dd>{plugin.component_kind ?? "unknown"}</dd><dt>Version</dt><dd>{plugin.observed_version ?? "unknown"}</dd><dt>Startup</dt><dd>{plugin.startup_mode ?? "not configured"}</dd><dt>Runtime</dt><dd>{plugin.runtime_state ?? "not started"}</dd><dt>Service</dt><dd>{plugin.service_availability ?? "not applicable"}</dd></dl>
    <p>Requested: {plugin.requested_permissions.join(", ") || "none"}</p><p>Approved: {plugin.approved_permissions.join(", ") || "none"}</p><p>Effective: {plugin.effective_permissions.join(", ") || "none"}</p>
    {plugin.registration_changed && <p className="validation-error">Registration changed; permissions require explicit review.</p>}
    {plugin.resource_disclosures && <details><summary>Informational resource disclosure</summary><pre>{JSON.stringify(plugin.resource_disclosures, null, 2)}</pre></details>}
    {plugin.component_kind !== "client" ? <><form className="compact-form" onSubmit={async (event) => { event.preventDefault(); if (!reviewed) return; setError(undefined); try { await controller.runtime.pluginEnable(plugin, startup, config.trim() || null, permissions); setReviewed(false); } catch (cause) { setError(describe(cause)); } }}>
      <label>Startup mode<select value={startup} onChange={(event) => setStartup(event.target.value as "manual" | "with_project")}><option value="manual">manual</option><option value="with_project">with_project</option></select></label>
      <label>Absolute project config path (optional)<input value={config} onChange={(event) => setConfig(event.target.value)} /></label>
      <fieldset><legend>Approved Teamup API permissions</legend>{plugin.requested_permissions.map((permission) => <label className="check-label" key={permission}><input type="checkbox" checked={permissions.includes(permission)} onChange={(event) => setPermissions(event.target.checked ? [...permissions, permission] : permissions.filter((value) => value !== permission))} /> {permission}</label>)}</fieldset>
      <label className="check-label"><input type="checkbox" checked={reviewed} onChange={(event) => setReviewed(event.target.checked)} /> I reviewed startup, config, disclosures, and every approved permission.</label>
      {!exactPermissions && <p>All requested permissions must be approved exactly; partial grants are not a valid enablement.</p>}
      <button type="submit" disabled={!reviewed || !exactPermissions}>Enable or update approval</button>
    </form>
    {error && <p className="validation-error" role="alert">{error}</p>}{pending && <p role="status">Pending: {pending}</p>}
    <div className="message-actions">{plugin.enabled && <button type="button" disabled={pluginActionDisabled("disable", pending)} onClick={() => void act("disable")}>Disable</button>}
      {plugin.enabled && <><button type="button" disabled={pluginActionDisabled("run", pending)} onClick={() => void act("run")}>Run foreground</button><button type="button" disabled={pluginActionDisabled("stop", pending)} onClick={() => void act("stop")}>Stop owned process</button><button type="button" disabled={pluginActionDisabled("restart", pending)} onClick={() => void act("restart")}>Restart explicitly</button></>}</div></> : <p>This client is registration-only and manually launched. Project enablement and managed runtime actions do not apply.</p>}
  </details>;
}

function ManagerForms({service, controller, disabled}: {service: ServiceView; controller: RoomController; disabled: boolean}) {
  return <div className="manager-forms">
    {managerOperationIDs.map((id) => {
      const operation = managerOperation(service, id);
      if (!operation) return null;
      if (id === "worker.list") return <button disabled={disabled} key={id} type="button" onClick={() => void controller.runtime.refreshWorkers()}>Refresh worker bindings</button>;
      return <ManagerOperationForm disabled={disabled} key={id} id={id} operation={operation} service={service} controller={controller} />;
    })}
  </div>;
}

function ManagerOperationForm({id, operation, service, controller, binding, disabled}: {id: ManagerOperationID; operation: ServiceOperation; service: ServiceView; controller: RoomController; binding?: WorkerBindingSummary; disabled: boolean}) {
  const [fields, setFields] = useState<Record<string, string>>({binding_id: binding?.binding_id ?? "", expected_revision: binding ? String(binding.revision) : "", limit: "100"});
  const [error, setError] = useState<string>();
	useEffect(() => {
		if (binding) setFields((current) => ({...current, binding_id: binding.binding_id, expected_revision: String(binding.revision)}));
	}, [binding?.binding_id, binding?.revision]);
  const set = (key: string, value: string) => setFields((current) => ({...current, [key]: value}));
  const labels: Record<ManagerOperationID, string> = {"worker.spawn": "Spawn worker", "worker.enroll": "Enroll exact conversation", "worker.list": "List workers", "worker.inspect": "Inspect binding", "worker.configure-options": "Load configuration choices", "worker.configure": "Configure worker", "controller.acquire": "Acquire controller", "controller.release": "Release controller"};
  const submit = async (event: React.FormEvent) => {
    event.preventDefault(); setError(undefined);
    const confirmation = managerConfirmation(operation, service);
    if (confirmation && !window.confirm(confirmation)) return;
    try { await controller.runtime.submitManager(id, fields); } catch (cause) { setError(describe(cause)); }
  };
  return <form className="compact-form operation-form" onSubmit={submit}><fieldset disabled={disabled}><legend>{labels[id]}</legend><p>{operation.description}</p>
    {(id === "worker.spawn" || id === "worker.enroll") && <label>Profile ID<input required value={fields.profile_id ?? ""} onChange={(event) => set("profile_id", event.target.value)} /></label>}
    {id === "worker.enroll" && <label>Redacted native conversation reference<input required placeholder="sha256:…" value={fields.native_conversation_ref ?? ""} onChange={(event) => set("native_conversation_ref", event.target.value)} /></label>}
    {["worker.inspect", "worker.configure-options", "worker.configure", "controller.acquire", "controller.release"].includes(id) && <label>Binding ID<input required={id !== "worker.inspect"} value={fields.binding_id ?? ""} onChange={(event) => set("binding_id", event.target.value)} /></label>}
    {id === "worker.inspect" && <label>Originating command ID (use instead of binding ID)<input value={fields.origin_command_id ?? ""} onChange={(event) => set("origin_command_id", event.target.value)} /></label>}
    {["worker.configure", "controller.acquire", "controller.release"].includes(id) && <label>Expected binding revision<input required type="number" min="1" value={fields.expected_revision ?? ""} onChange={(event) => set("expected_revision", event.target.value)} /></label>}
    {id === "worker.configure" && <><label>Model (optional)<input value={fields.model ?? ""} onChange={(event) => set("model", event.target.value)} /></label><label>Reasoning effort (optional)<input value={fields.reasoning_effort ?? ""} onChange={(event) => set("reasoning_effort", event.target.value)} /></label></>}
    {error && <p className="validation-error" role="alert">{error}</p>}<button type="submit">{labels[id]}</button></fieldset>
  </form>;
}

function BindingView({binding, service, controller, disabled}: {binding: WorkerBindingSummary; service: ServiceView; controller: RoomController; disabled: boolean}) {
  const busy = binding.availability_code === "busy";
  return <div className="binding"><dl className="detail-grid"><dt>Binding</dt><dd>{binding.binding_id} · revision {binding.revision}</dd><dt>Binding state</dt><dd>{binding.binding_state}</dd><dt>Conversation</dt><dd>{binding.conversation_state}</dd><dt>Controller</dt><dd>{binding.controller_state}</dd><dt>Turn</dt><dd>{binding.turn_state}</dd><dt>Attachment</dt><dd>{binding.attachment_state}</dd><dt>Provider availability</dt><dd>{binding.availability_code} · evidence {binding.availability_observed_at ?? "unavailable"}</dd></dl>
    {busy && <p>Provider reports busy/external control. Teamup offers no takeover.</p>}
    {(["worker.inspect", "worker.configure-options", "worker.configure", "controller.release"] as ManagerOperationID[]).map((id) => {
      const operation = managerOperation(service, id); return operation ? <ManagerOperationForm disabled={disabled} key={id} id={id} operation={operation} service={service} controller={controller} binding={binding} /> : null;
    })}
    {!busy && managerOperation(service, "controller.acquire") && <ManagerOperationForm disabled={disabled} id="controller.acquire" operation={managerOperation(service, "controller.acquire")!} service={service} controller={controller} binding={binding} />}
  </div>;
}

export function CommandHistory({commands, plugins}: {commands: ServiceCommand[]; plugins: PluginStatus[]}) {
  const pluginByService = useMemo(() => new Map(plugins.filter((plugin) => plugin.service_id).map((plugin) => [plugin.service_id!, plugin.plugin_id])), [plugins]);
  return <section><h3>Service command outcomes</h3>{commands.length === 0 ? <p>No visible commands.</p> : <ol className="command-list">{commands.map((command) => <li key={command.command_id}><strong>{command.operation_id}@{command.operation_version}</strong> · {command.state}<p>Owner: {pluginByService.get(command.service_id) ?? "unknown plugin"} ({command.service_id})</p>
    {command.terminal_code && <p>Code: {command.terminal_code}</p>}{command.terminal_summary && <p>{command.terminal_summary}</p>}{command.result && <details><summary>Result</summary><pre>{JSON.stringify(command.result, null, 2)}</pre></details>}
    {command.operation_id === "worker.inspect" && command.state === "succeeded" && command.result && <InspectionResult result={command.result} />}
    {command.operation_id === "worker.configure-options" && command.state === "succeeded" && command.result && <ConfigurationChoices result={command.result} />}
    {command.state === "outcome_unknown" && <p>No automatic retry is performed. Inspect provider state before any new command.</p>}{command.state === "failed" && <p>The exact operation failed. No replacement worker or conversation is created.</p>}</li>)}</ol>}</section>;
}

function InspectionResult({result}: {result: Record<string, unknown>}) {
  const requested = record(result.requested_settings); const effective = record(result.effective_settings);
  const availability = record(result.availability); const timestamps = record(result.timestamps);
  return <section className="configuration-choices"><h4>Inspected managed binding</h4><dl className="detail-grid">
    <dt>Room member</dt><dd>{display(result.member_id)}</dd><dt>Binding / revision</dt><dd>{display(result.binding_id)} / {display(result.revision)}</dd>
    <dt>Origin command</dt><dd>{display(result.origin_command_id)}</dd><dt>Native conversation reference</dt><dd>{display(result.native_conversation_ref)}</dd>
    <dt>Binding state</dt><dd>{display(result.binding_state)}</dd><dt>Conversation state</dt><dd>{display(result.conversation_state)}</dd>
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
