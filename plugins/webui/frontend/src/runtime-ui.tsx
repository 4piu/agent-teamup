import {useEffect, useId, useMemo, useRef, useState, type ReactNode, type RefObject} from "react";
import {roomPermissions} from "./admin";
import {activityLabel, humanize} from "./composition";
import {correlateBindings, managerConfirmation, managerOperation, managerOperationIDs, managerService, synchronizeBindingFields, workerGates, type ManagerOperationID, type RuntimeView} from "./runtime";
import {IconButton} from "./icons";
import type {RoomController} from "./state";
import type {ManagedAdapter, Member, PluginStatus, ServiceCommand, ServiceOperation, ServiceView, WorkerBindingSummary} from "./types";
import {Button, Dialog, Input, Select} from "./ui";
import {formatTime} from "./time-format";

/**
 * The owner's runtime and worker panel (plan D6). Workers come first, one card
 * per agent member, with the actions its binding currently allows; adding a
 * worker, plugins and command history follow as their own sections. Every
 * action gate and uncertainty statement is unchanged; binding internals sit in
 * a Diagnostics disclosure on each card.
 */
type SettingsTab = "webui" | "access" | "attachments" | "plugins" | "diagnostics";
const tabNames: Record<SettingsTab, string> = {webui: "General", access: "Access", attachments: "Attachments", plugins: "Plugins", diagnostics: "Diagnostics"};

/** The tabs shown, in the frozen order General → Access → Attachments → Plugins → Diagnostics; Access follows its own surface, not plugin administration. */
export function settingsTabs(pluginAdministration: boolean, accessAvailable: boolean): SettingsTab[] {
  return ["webui", ...(accessAvailable ? ["access" as const] : []), ...(pluginAdministration ? ["attachments" as const, "plugins" as const, "diagnostics" as const] : [])];
}

/**
 * Settings, in tabs so this browser's choices, plugins and diagnostics do
 * not mix (owner, 2026-10-13). Web UI is for everyone; Plugins and
 * Diagnostics appear for a plugin administrator.
 */
export function SettingsPanel({controller, close, panelRef, webui, access, attachments}: {controller: RoomController; close: () => void; panelRef?: RefObject<HTMLElement | null>; webui: ReactNode; access?: ReactNode; attachments: ReactNode}) {
  const [room, setRoom] = useState(() => controller.current());
  useEffect(() => controller.subscribe(setRoom), [controller]);
  const allowed = Boolean(room.snapshot && roomPermissions(room.snapshot).pluginAdministration);
  const tabs = settingsTabs(allowed, Boolean(access));
  const [tab, setTab] = useState<SettingsTab>("webui");
  const id = useId();
  const shown = tabs.includes(tab) ? tab : "webui";
  const tabStrip = useRef<HTMLDivElement>(null);
  const [edges, setEdges] = useState({left: false, right: false});
  const measureTabs = () => {
    const strip = tabStrip.current;
    if (!strip) return;
    const left = strip.scrollLeft > 1, right = strip.scrollLeft + strip.clientWidth < strip.scrollWidth - 1;
    setEdges((old) => old.left === left && old.right === right ? old : {left, right});
  };
  // An overlay cue, not a new layout row, exposes hidden tabs. It exists only
  // while the open Settings strip overflows; no polling or background work.
  useEffect(() => {
    const strip = tabStrip.current; if (!strip) return;
    measureTabs(); const observer = new ResizeObserver(measureTabs); observer.observe(strip);
    return () => observer.disconnect();
  }, [tabs.length]);
  const move = (offset: number) => {
    const next = tabs[(tabs.indexOf(shown) + offset + tabs.length) % tabs.length];
    setTab(next);
    requestAnimationFrame(() => {
      const target = document.getElementById(`${id}-${next}-tab`);
      target?.focus(); target?.scrollIntoView({block: "nearest", inline: "nearest"});
    });
  };
  return <div ref={panelRef as RefObject<HTMLDivElement|null>} className="details-panel settings-panel" role="dialog" aria-modal="true" aria-labelledby="runtime-heading">
    <div className="region-heading"><h2 id="runtime-heading">Settings</h2><IconButton autoFocus icon="close" label="Close" onClick={close} /></div>
    {tabs.length > 1 && <div className="settings-tabs-wrap"><div ref={tabStrip} onScroll={measureTabs} className="settings-tabs" role="tablist" aria-label="Settings sections"
      onKeyDown={(event) => {
        if (event.key === "ArrowRight") { event.preventDefault(); move(1); }
        else if (event.key === "ArrowLeft") { event.preventDefault(); move(-1); }
      }}>
      {tabs.map((value) => <Button variant="bare" key={value} id={`${id}-${value}-tab`} type="button" role="tab" aria-selected={shown === value}
        aria-controls={`${id}-panel`} tabIndex={shown === value ? 0 : -1} onClick={() => setTab(value)}>{tabNames[value]}</Button>)}
    </div>{edges.left && <span className="settings-tab-cue" data-side="left" aria-hidden="true">‹</span>}{edges.right && <span className="settings-tab-cue" data-side="right" aria-hidden="true">›</span>}</div>}
    <div id={`${id}-panel`} role={tabs.length > 1 ? "tabpanel" : undefined} aria-labelledby={tabs.length > 1 ? `${id}-${shown}-tab` : undefined} className="settings-body">
      {shown === "webui" ? webui : shown === "access" ? access : shown === "attachments" ? attachments : <RuntimeSections controller={controller} part={shown} />}
    </div>
  </div>;
}

export function RuntimeSections({controller, part}: {controller: RoomController; part: "plugins" | "diagnostics"}) {
  const [runtime, setRuntime] = useState<RuntimeView>(() => controller.runtime.current());
  // The room too, so a card's presence and activity follow live updates.
  const [room, setRoom] = useState(() => controller.current());
  const snapshot = room.snapshot;
  const allowed = Boolean(snapshot && roomPermissions(snapshot).pluginAdministration);
  useEffect(() => controller.runtime.subscribe(setRuntime), [controller]);
  useEffect(() => controller.subscribe(setRoom), [controller]);
  useEffect(() => allowed ? controller.runtime.retain() : undefined, [controller, allowed]);
  if (!snapshot || !allowed) return null;
  const manager = managerService(runtime.plugins, runtime.services);
  // Live member state wins over the snapshot, as in the People panel.
  const live = new Map((room.live?.members ?? []).map((member) => [member.id, member]));
  const agents = snapshot.members.filter((member) => member.kind === "agent").map((member) => live.get(member.id) ?? member);
  const correlation = correlateBindings(runtime.bindings, agents.map((member) => member.id));
  const disabled = runtime.admissionBusy || runtime.listRefreshing || Boolean(runtime.uncertainCommand);
  if (part === "plugins") return <>
    {runtime.error && <p className="validation-error" role="alert">{runtime.error}</p>}
    <PluginList runtime={runtime} controller={controller} membersAvailable={room.connection==="connected"&&!room.error} />
  </>;
  // Everything an operator needs to troubleshoot (owner, 2026-10-13): worker
  // records, launch forms, plugin versions and the command log, unchanged.
  return <div className="diagnostics">
    {runtime.error && <p className="validation-error" role="alert">{runtime.error}</p>}
    <p>Registration and Teamup server lifecycle remain CLI-only. Runtime actions below target the named plugin process; worker actions are owned by the advertised service.</p>
    {runtime.uncertainCommand && <div className="notice warning"><strong>Uncertain command admission</strong><p>{runtime.uncertainCommand.message}</p><div className="message-actions">
      <Button variant="bare" type="button" onClick={() => void controller.runtime.retryUncertainCommand().catch(() => undefined)}>Retry exact request</Button>
      <Button variant="bare" type="button" onClick={() => controller.runtime.discardUncertainCommand()}>Discard retry token</Button></div></div>}
    <div className="runtime-toolbar">
      <Button variant="bare" type="button" disabled={runtime.loading} onClick={() => void controller.runtime.refresh()}>{runtime.loading ? "Refreshing…" : "Refresh runtime"}</Button>
      {manager && managerOperation(manager, "worker.list") && <Button variant="bare" disabled={disabled} type="button" onClick={() => void controller.runtime.refreshWorkers()}>Refresh worker bindings</Button>}
    </div>
    <section aria-labelledby="workers-heading"><h3 id="workers-heading">Managed workers</h3>{manager ? <>
      <p>Owner service: <strong>{manager.plugin_id}</strong> ({manager.service_id}). Catalog is fresh and ready.</p>
      {runtime.provenanceKnown ? agents.length === 0 ? <p>No agent members are in the room.</p> : <ul className="worker-list">{agents.map((member) => <li key={member.id}>{correlation.byMember.has(member.id)
        ? <WorkerCard member={member} binding={correlation.byMember.get(member.id)!} service={manager} commands={runtime.commands} controller={controller} disabled={disabled} />
        : <div className="worker-card uncorrelated"><h4>{member.display_name}</h4><RoomStatus member={member} /><p>Not correlated to a manager binding. No worker controls are shown.</p></div>}</li>)}</ul>
        : <p>Managed provenance is unknown because worker.list has not answered successfully. No member is guessed to be BYOC or managed.</p>}
    </> : <p>The session manager is absent, stale, unavailable, not ready, or does not advertise operator worker.list v1. Worker controls are hidden.</p>}</section>
    {manager && <section aria-labelledby="add-worker-heading"><h3 id="add-worker-heading">Add a worker</h3><ManagerForms service={manager} controller={controller} disabled={disabled} /></section>}
    <section aria-labelledby="plugins-heading"><h3 id="plugins-heading">Plugins</h3>{runtime.plugins.length === 0 ? <p>No registered plugins are visible.</p> : runtime.plugins.map((plugin) => <PluginCard key={plugin.plugin_id} plugin={plugin} runtime={runtime} controller={controller} membersAvailable={room.connection==="connected"&&!room.error} />)}</section>
    <CommandHistory commands={runtime.commands} plugins={runtime.plugins} onLoadOlder={controller.runtime.hasOlderCommands?.()?()=>void controller.runtime.loadOlderCommands():undefined} />
  </div>;
}

const pluginNames: Record<string, [string, string]> = {
  "teamup.session-manager": ["Managed agents", "Starts agents in their apps and controls them for the room."],
  "teamup.discord-bridge": ["Discord bridge", "Mirrors room channels to Discord."],
  "teamup.webui": ["Web UI", "This page. It is started from the terminal."]
};

/**
 * Plugins in plain words: what each does, whether it is on and running,
 * and the actions that apply. Versions, manifests and services are in
 * Diagnostics.
 */
function PluginList({runtime, controller,membersAvailable}: {runtime: RuntimeView; controller: RoomController;membersAvailable:boolean}) {
  const [error, setError] = useState<string>();
  const [confirmOff, setConfirmOff] = useState<PluginStatus>();
  const act = (run: () => Promise<void>) => { setError(undefined); void run().catch((cause) => setError(describe(cause))); };
  return <section aria-labelledby="plugin-list-heading"><h3 id="plugin-list-heading">Plugins</h3>
    {error && <p className="validation-error" role="alert">{error}</p>}
    {runtime.plugins.length === 0 ? <p>{runtime.loading ? "Loading…" : "No plugins are installed."}</p> : <ul className="plugin-list">{runtime.plugins.map((plugin) => {
      const [name, purpose] = pluginNames[plugin.plugin_id] ?? [plugin.plugin_id, ""];
      const pending = runtime.pluginPending[plugin.plugin_id];
      const client = plugin.component_kind === "client";
      const state = pluginStateText(plugin);
      return <li key={plugin.plugin_id} className="plugin-row">
        <div><strong>{name}</strong>{purpose && <span className="hint"> {purpose}</span>}</div>
        <span className="plugin-state" data-on={plugin.enabled && plugin.runtime_state === "running"}>{pending ? `${pending}…` : state}</span>
        {plugin.restart_needed && <p className="hint">Update installed — Restart to apply</p>}
        {plugin.runtime_reason==="stop_unconfirmed"&&<p className="hint">Check for a leftover process, then Restart again.</p>}
        {!client && <div className="plugin-actions">
          {!plugin.enabled && <Button variant="bare" type="button" disabled={Boolean(pending)} onClick={() => act(() => controller.runtime.pluginEnable(plugin))}>Turn on</Button>}
          {plugin.enabled && <Button variant="bare" type="button" disabled={Boolean(pending)} onClick={() => setConfirmOff(plugin)}>Turn off</Button>}
          {plugin.enabled && (plugin.plugin_id==="teamup.session-manager"?<ManagerRestartButton plugin={plugin} controller={controller} disabled={Boolean(pending)} membersAvailable={membersAvailable}/>:<Button variant="bare" type="button" disabled={Boolean(pending)} onClick={() => act(() => controller.runtime.pluginAction(plugin.plugin_id, "restart"))}>Restart</Button>)}
        </div>}
      </li>;
    })}</ul>}
    {confirmOff && <Dialog open actions="footer" title={`Turn off ${pluginNames[confirmOff.plugin_id]?.[0] ?? confirmOff.plugin_id}?`} confirmLabel="Turn off" onClose={() => setConfirmOff(undefined)}
      onConfirm={() => { const plugin = confirmOff; setConfirmOff(undefined); act(() => controller.runtime.pluginAction(plugin.plugin_id, "disable")); }}>
      {confirmOff.plugin_id === "teamup.session-manager"
        ? <p>Managed agents stop being controlled: their running controllers are stopped. Their conversations and the room history are kept.</p>
        : <p>It stops until you turn it on again. Room history is kept.</p>}
    </Dialog>}
  </section>;
}

export function pluginStateText(plugin:PluginStatus):string {
  if(plugin.runtime_reason==="stop_unconfirmed")return "Stopping — the old process isn't confirmed gone, so nothing was started";
  if(plugin.component_kind==="client")return "Started from the terminal";
  if(!plugin.enabled)return "Off";
  if(plugin.runtime_state==="running")return plugin.service_availability&&plugin.service_availability!=="ready"?`On, ${plugin.service_availability}`:"On";
  return `On, not running${plugin.last_failure?` (${plugin.last_failure})`:""}${plugin.runtime_reason?` — ${plugin.runtime_reason}`:""}`;
}

function PluginCard({plugin, runtime, controller,membersAvailable}: {plugin: PluginStatus; runtime: RuntimeView; controller: RoomController;membersAvailable:boolean}) {
  const [error, setError] = useState<string>();
  const pending = runtime.pluginPending[plugin.plugin_id];
  const act = async (action: "disable" | "stop" | "restart") => {
    if (action === "disable" && plugin.plugin_id === "teamup.session-manager" && !window.confirm("Disable session manager and stop its owned controllers? The active controller count is unknown and may change. Native conversations and room history remain.")) return;
    setError(undefined); try { await controller.runtime.pluginAction(plugin.plugin_id, action); } catch (cause) { setError(describe(cause)); }
  };
  const running = plugin.runtime_state === "running";
  return <details className="runtime-card"><summary>{plugin.plugin_id} · {plugin.state}{plugin.enabled ? " · enabled" : ""}</summary>
    <dl className="detail-grid"><dt>Kind</dt><dd>{plugin.component_kind ?? "unknown"}</dd><dt>Selected version</dt><dd>{plugin.observed_version ?? "none"}</dd><dt>Selected manifest</dt><dd>{plugin.manifest_path ?? "none"}</dd><dt>Running version</dt><dd>{running ? plugin.running_version ?? "unknown" : plugin.pinned_version ?? "not running"}</dd><dt>Pinned manifest</dt><dd>{plugin.pinned_manifest_path ?? "none"}</dd><dt>Enabled</dt><dd>{plugin.enabled ? "yes" : "no"}</dd><dt>Runtime</dt><dd>{plugin.runtime_reason==="stop_unconfirmed"?"Stopping — the old process isn't confirmed gone, so nothing was started":`${plugin.runtime_state ?? "not started"}${plugin.runtime_reason?` — ${plugin.runtime_reason}`:""}`}</dd><dt>Service availability</dt><dd>{plugin.enabled && plugin.component_kind === "service" ? plugin.service_availability ?? "unknown" : "not applicable"}</dd></dl>
    {plugin.last_failure && <p className="validation-error">Last service failure: {plugin.last_failure}</p>}
    <p>Managed adapters: {plugin.managed_adapters.map(adapterLabel).join(", ") || "none"}</p>
    {plugin.restart_needed && <p className="notice warning">An update is installed. Restarting this plugin applies it.</p>}
    {plugin.runtime_reason==="stop_unconfirmed"&&<p className="hint">Check for a leftover process, then Restart again.</p>}
    {plugin.registration_changed && !plugin.restart_needed && <p className="notice warning">The selected bundle changed since this plugin was enabled.</p>}
    {plugin.resource_disclosures && <details><summary>Informational resource disclosure</summary><pre>{JSON.stringify(plugin.resource_disclosures, null, 2)}</pre></details>}
    {plugin.component_kind !== "client" ? <>
    {plugin.plugin_id === "teamup.discord-bridge" && <p>Configure Discord settings in a terminal with <code>teamup configure teamup.discord-bridge</code> before enabling. Settings are project-local.</p>}
    {error && <p className="validation-error" role="alert">{error}</p>}{pending && <p role="status">Pending: {pending}</p>}
    <div className="message-actions">{!plugin.enabled && <Button variant="bare" type="button" disabled={Boolean(pending)} onClick={() => { setError(undefined); void controller.runtime.pluginEnable(plugin).catch((cause) => setError(describe(cause))); }}>Enable</Button>}
      {plugin.enabled && <><Button variant="bare" type="button" disabled={Boolean(pending)} onClick={() => void act("disable")}>Disable</Button><Button variant="bare" type="button" disabled={Boolean(pending)} onClick={() => void act("stop")}>Stop owned process</Button>{plugin.plugin_id==="teamup.session-manager"?<ManagerRestartButton plugin={plugin} controller={controller} disabled={Boolean(pending)} label="Restart explicitly" membersAvailable={membersAvailable}/>:<Button variant="bare" type="button" disabled={Boolean(pending)} onClick={() => void act("restart")}>Restart explicitly</Button>}</>}</div></> : <p>This client is registration-only and manually launched. Project enablement and managed runtime actions do not apply.</p>}
  </details>;
}

export interface RestartImpact {loaded:boolean;working:string[];unknown:string[];idle:number;offline:number;managed:number}
export function restartImpact(members:Member[]|undefined):RestartImpact {
  if(!members)return {loaded:false,working:[],unknown:[],idle:0,offline:0,managed:0};
  const managed=members.filter(member=>member.kind==="agent"&&member.membership==="active"&&member.control_mode==="managed");
  const impact:RestartImpact={loaded:true,working:[],unknown:[],idle:0,offline:0,managed:managed.length};
  for(const member of managed){if(member.presence==="offline"){impact.offline++;continue;}const activity=member.activity;
    if(!activity||activity.historical||activity.status==="unknown"||activity.status==="unavailable"||!(activity.status==="busy"||activity.status==="waiting"||activity.status==="idle")){impact.unknown.push(member.display_name);continue;}
    if(activity.status==="idle")impact.idle++;else impact.working.push(member.display_name);
  }return impact;
}

export function ManagerRestartButton({plugin,controller,disabled,label="Restart",membersAvailable}:{plugin:PluginStatus;controller:RoomController;disabled?:boolean;label?:string;membersAvailable?:boolean}){
  const [open,setOpen]=useState(false),[room,setRoom]=useState(()=>controller.current()),[error,setError]=useState<string>();
  useEffect(()=>open?controller.subscribe(setRoom):undefined,[controller,open]);
  const available=membersAvailable??(room.connection==="connected"&&!room.error);
  const impact=restartImpact(available&&room.snapshot&&room.live?room.live.members:undefined);
  const restart=()=>{setOpen(false);setError(undefined);void controller.runtime.pluginAction(plugin.plugin_id,"restart").catch(cause=>setError(describe(cause)));};
  return <>{error&&<span className="validation-error" role="alert">{error}</span>}<Button variant="bare" type="button" disabled={disabled} onClick={()=>{setRoom(controller.current());setOpen(true);}}>{label}</Button>{open&&<Dialog open actions="footer" title={plugin.restart_needed?"Restart to apply the update?":"Restart the session manager?"} confirmLabel="Restart" onClose={()=>setOpen(false)} onConfirm={restart}>
    <p>Restarting stops every managed agent's controller. Work in progress is interrupted and isn't re-run. Agents set to run come back with their conversation; you may need to ask them to continue.</p>
    {!impact.loaded?<p>Couldn't check which agents are working</p>:impact.managed===0?<p>No managed agents.</p>:<>
      {impact.working.length>0&&<p><strong>Working now:</strong> {impact.working.join(", ")}</p>}
      {impact.unknown.length>0&&<p><strong>Activity unknown:</strong> {impact.unknown.join(", ")}</p>}
      {impact.idle>0&&<p><strong>Idle:</strong> {impact.idle}</p>}
      {impact.offline>0&&<p><strong>Not connected now:</strong> {impact.offline}. They have no running controller now; agents set to run may start after the restart.</p>}
    </>}
  </Dialog>}</>;
}

function adapterLabel(adapter: ManagedAdapter): string { return `${adapter.adapter_id}/${adapter.adapter_version}/${adapter.subject_namespace}`; }

/**
 * Spawn and Enroll, each in its own disclosure with the launch-choice loader
 * beside it, and the binding-ID forms (for a binding no member card shows,
 * such as one just spawned) under "Operate by binding ID".
 */
function ManagerForms({service, controller, disabled}: {service: ServiceView; controller: RoomController; disabled: boolean}) {
  const commands = controller.runtime.current().commands;
  const optionsResult = commands.filter((command) => command.service_id === service.service_id && command.operation_id === "worker.spawn-options" && command.state === "succeeded")
    .sort((left, right) => right.creation_sequence - left.creation_sequence)[0]?.result;
  const spawnOptions = readSpawnOptions(optionsResult);
  const [optionsError, setOptionsError] = useState<string>();
  const loadChoices = managerOperation(service, "worker.spawn-options") && <Button variant="bare" disabled={disabled} type="button" onClick={() => { setOptionsError(undefined); void controller.runtime.submitManager("worker.spawn-options", {}).catch((cause) => setOptionsError(describe(cause))); }}>Load worker launch choices</Button>;
  const form = (id: ManagerOperationID) => {
    const operation = managerOperation(service, id);
    return operation ? <ManagerOperationForm disabled={disabled} id={id} operation={operation} service={service} controller={controller} spawnOptions={spawnOptions} /> : null;
  };
  const launches = (["worker.spawn", "worker.enroll"] as const).filter((id) => managerOperation(service, id));
  const byID = (["worker.inspect", "worker.configure-options", "worker.configure"] as const).filter((id) => managerOperation(service, id));
  return <div className="manager-forms">
    {optionsError && <p className="validation-error" role="alert">{optionsError}</p>}
    {launches.length === 0 && byID.length === 0 && <p>The session manager advertises no worker launch operations.</p>}
    {launches.map((id) => <details key={id} className="runtime-card"><summary>{id === "worker.spawn" ? "Spawn worker" : "Enroll exact conversation"}</summary>{loadChoices}{form(id)}</details>)}
    {byID.length > 0 && <details className="runtime-card"><summary>Operate by binding ID</summary><div className="manager-form-grid">{byID.map((id) => <div key={id}>{form(id)}</div>)}</div></details>}
  </div>;
}

export interface SpawnHarnessOption { harness_id: string; availability_code: string; reason: string | null; model_selection: "catalog" | "explicit" | "unavailable"; default_model: string | null; default_reasoning_effort: string | null; models: Array<{model: string; reasoning_efforts: string[]}> }
export interface SpawnOptions { observed_at: string; harnesses: SpawnHarnessOption[] }
// Discovery is read-only. A managed launch may prepare project connector
// settings before it can report a remaining prerequisite such as hook trust.
// Do not turn that pre-launch observation into a permanent UI admission gate.
export function canAttemptWorkerLaunch(entry: SpawnHarnessOption): boolean {
  return entry.model_selection !== "unavailable" || entry.availability_code === "unverified";
}
export function supportedWorkerHarnesses(operation: ServiceOperation, options: SpawnOptions | undefined): SpawnHarnessOption[] {
  if (!options) return [];
  if (operation.id !== "worker.enroll" && operation.id !== "worker.enroll-candidates") return options.harnesses;
  const harnessField = record(record(operation.input_schema.properties)?.harness_id);
  const advertised = Array.isArray(harnessField?.enum) ? new Set(harnessField.enum.filter((value): value is string => typeof value === "string")) : new Set<string>();
  return options.harnesses.filter((entry) => advertised.has(entry.harness_id));
}
export function readSpawnOptions(value: unknown): SpawnOptions | undefined {
  const result = record(value);
  if (!result || typeof result.observed_at !== "string" || !Array.isArray(result.harnesses)) return undefined;
  const harnesses = result.harnesses.filter((item): item is SpawnHarnessOption => {
    const entry = record(item);
    return Boolean(entry && typeof entry.harness_id === "string" && typeof entry.availability_code === "string" &&
      (entry.model_selection === "catalog" || entry.model_selection === "explicit" || entry.model_selection === "unavailable") && Array.isArray(entry.models));
  });
  return {observed_at: result.observed_at, harnesses};
}

const operationLabels: Record<ManagerOperationID, string> = {"worker.spawn-options": "Load worker launch choices", "worker.spawn": "Spawn worker", "worker.enroll": "Enroll exact conversation", "worker.enroll-candidates": "List adoptable conversations", "worker.list": "List workers", "worker.inspect": "Inspect binding", "worker.configure-options": "Load configuration choices", "worker.configure": "Configure worker", "worker.turns": "Read turns", "worker.conversation": "Read conversation", "worker.conversation-item": "Read conversation item", "worker.processes":"Read worker processes", "worker.message": "Send message to worker", "worker.message-cancel": "Cancel message", "worker.message-steer": "Steer message into the running turn", "worker.message-resend": "Send message again", "worker.message-discard": "Discard message", "controller.acquire": "Resume worker", "controller.release": "Release controller", "controller.pause": "Pause worker", "controller.stop-task": "Stop task"};
function labelFor(operationID: string): string { return (operationLabels as Record<string, string>)[operationID] ?? operationID; }

/**
 * One service operation. Given a binding, its ID and current revision are
 * filled in and kept current, so their fields are not shown; compact forms are
 * a worker card's action buttons, with the operation's description beside.
 */
function ManagerOperationForm({id, operation, service, controller, binding, disabled, spawnOptions, compact}: {id: ManagerOperationID; operation: ServiceOperation; service: ServiceView; controller: RoomController; binding?: WorkerBindingSummary; disabled: boolean; spawnOptions?: SpawnOptions; compact?: boolean}) {
  const [fields, setFields] = useState<Record<string, string>>({binding_id: binding?.binding_id ?? "", expected_revision: binding ? String(binding.revision) : "", limit: "100"});
  const [error, setError] = useState<string>();
	useEffect(() => {
		if (binding) setFields((current) => synchronizeBindingFields(current, binding));
	}, [binding?.binding_id, binding?.revision]);
  const set = (key: string, value: string) => setFields((current) => ({...current, [key]: value}));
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
  if (compact) return <form className="action-form" onSubmit={submit}><fieldset disabled={disabled}><legend>{operationLabels[id]}</legend>
    <Button variant="bare" type="submit">{operationLabels[id]}</Button><p className="hint">{operation.description}</p>{error && <p className="validation-error" role="alert">{error}</p>}</fieldset></form>;
  return <form className="compact-form operation-form" onSubmit={submit}><fieldset disabled={disabled}><legend>{operationLabels[id]}</legend><p>{operation.description}</p>
    {launch && <><p>Observed launch choices: {spawnOptions?.observed_at ?? "not loaded"}. Refresh before creating a worker; discovery is not a reservation. Launch may prepare connector settings, then report a remaining prerequisite before creating a conversation.</p>
      <label>Harness<Select required value={selectedHarness?.harness_id ?? ""} onChange={(event) => setFields((current) => ({...current, harness_id: event.target.value, model: "", reasoning_effort: ""}))}><option value="">Choose a harness</option>{harnessChoices.map((entry) => <option key={entry.harness_id} value={entry.harness_id} disabled={!canAttemptWorkerLaunch(entry)}>{entry.harness_id}{entry.reason ? ` — ${entry.reason}` : ""}</option>)}</Select></label>
      {selectedHarness?.model_selection === "catalog" && <label>Model<Select value={fields.model ?? ""} onChange={(event) => setFields((current) => ({...current, model: event.target.value, reasoning_effort: ""}))}><option value="" disabled={id === "worker.spawn" && !selectedHarness.default_model}>{id === "worker.enroll" ? "Keep existing conversation settings" : `Use observed default${selectedHarness.default_model ? ` (${selectedHarness.default_model})` : " (unknown)"}`}</option>{selectedHarness.models.map((entry) => <option key={entry.model} value={entry.model}>{entry.model}</option>)}</Select></label>}
      {selectedHarness?.model_selection === "explicit" && <label>Model (validated before creation)<Input required={id === "worker.spawn" && !selectedHarness.default_model} value={fields.model ?? ""} onChange={(event) => set("model", event.target.value)} placeholder={id === "worker.enroll" ? "Keep existing conversation settings" : selectedHarness.default_model ?? "Exact native model ID"} /></label>}
      {selectedModel && selectedModel.reasoning_efforts.length > 0 && <label>Reasoning effort<Select value={fields.reasoning_effort ?? ""} onChange={(event) => set("reasoning_effort", event.target.value)}><option value="">Use observed default{selectedHarness?.default_reasoning_effort ? ` (${selectedHarness.default_reasoning_effort})` : ""}</option>{selectedModel.reasoning_efforts.map((effort) => <option key={effort} value={effort}>{effort}</option>)}</Select></label>}
      <label>Profile ID (optional preset)<Input value={fields.profile_id ?? ""} onChange={(event) => set("profile_id", event.target.value)} /></label>
      {presetOnly && <p>This harness cannot enumerate model and effort choices. Leave the optional preset blank to use its provider default, or name a preset; Teamup will validate the launch before creating a conversation.</p>}
      {selectedHarness?.reason && <p>{selectedHarness.reason}</p>}
    </>}
    {id === "worker.enroll" && <label>Exact native conversation ID<Input required value={fields.native_conversation_id ?? ""} onChange={(event) => set("native_conversation_id", event.target.value)} /></label>}
    {["worker.inspect", "worker.configure-options", "worker.configure", "controller.acquire", "controller.release", "controller.pause", "controller.stop-task"].includes(id) && !binding && <label>Binding ID<Input required={id !== "worker.inspect"} value={fields.binding_id ?? ""} onChange={(event) => set("binding_id", event.target.value)} /></label>}
    {id === "worker.inspect" && !binding && <label>Originating command ID (use instead of binding ID)<Input value={fields.origin_command_id ?? ""} onChange={(event) => set("origin_command_id", event.target.value)} /></label>}
    {["worker.configure", "controller.acquire", "controller.release", "controller.pause", "controller.stop-task"].includes(id) && !binding && <label>Expected binding revision<Input required type="number" min="1" value={fields.expected_revision ?? ""} onChange={(event) => set("expected_revision", event.target.value)} /></label>}
    {id === "worker.configure" && <><label>Model (optional)<Input value={fields.model ?? ""} onChange={(event) => set("model", event.target.value)} /></label><label>Reasoning effort (optional)<Input value={fields.reasoning_effort ?? ""} onChange={(event) => set("reasoning_effort", event.target.value)} /></label></>}
    {error && <p className="validation-error" role="alert">{error}</p>}<Button variant="bare" type="submit" disabled={Boolean(launchUnavailable)}>{operationLabels[id]}</Button></fieldset>
  </form>;
}

/**
 * One managed worker. The gates decide which actions exist; the chips name
 * the binding's states in the service's own words, and the full binding
 * record plus the latest inspection of this revision sit under Diagnostics.
 */
function WorkerCard({member, binding, service, commands, controller, disabled}: {member: Member; binding: WorkerBindingSummary; service: ServiceView; commands: ServiceCommand[]; controller: RoomController; disabled: boolean}) {
  const headingID = useId();
  const {busy, pauseAdapter, canPause, canStopTask, canAcquire} = workerGates(binding, commands, service.service_id);
  const action = (id: ManagerOperationID, shown = true) => {
    const operation = managerOperation(service, id);
    return operation && shown ? <ManagerOperationForm compact disabled={disabled} id={id} operation={operation} service={service} controller={controller} binding={binding} /> : null;
  };
  const configure = (["worker.configure-options", "worker.configure"] as ManagerOperationID[]).filter((id) => managerOperation(service, id));
  const inspection = commands.filter((command) => command.service_id === service.service_id && command.operation_id === "worker.inspect" && command.state === "succeeded" &&
    record(command.result)?.binding_id === binding.binding_id && record(command.result)?.revision === binding.revision)
    .sort((left, right) => right.creation_sequence - left.creation_sequence)[0];
  const own = commands.filter((command) => command.service_id === service.service_id && record(command.arguments)?.binding_id === binding.binding_id)
    .sort((left, right) => right.creation_sequence - left.creation_sequence);
  const last = own[0];
  const choices = own.find((command) => command.operation_id === "worker.configure-options" && command.state === "succeeded" && command.result);
  const chips: Array<[string, string]> = [["Binding", binding.binding_state], ["Pause", binding.pause_state], ["Turn", binding.turn_state], ["Provider", binding.availability_code]];
  return <article className="worker-card binding" aria-labelledby={headingID}>
    <header><h4 id={headingID}>{member.display_name}</h4><ul className="runtime" aria-label="Manager state">{chips.map(([label, value]) => <li key={label} className="runtime-chip">{label}: {value}</li>)}</ul></header>
    <RoomStatus member={member} />
    <p className="binding-id">Binding {binding.binding_id} · revision {binding.revision}</p>
    {binding.pause_state === "fencing" && <p>Pause is confirming the delivery block. Inspect this binding for current status.</p>}
    {binding.pause_state === "pausing" && <p>Pausing — wake-ups are paused; new messages stay unread in Teamup. The current task may still be running; controller release is pending.</p>}
    {binding.pause_state === "paused" && <p>Paused — wake-ups are paused; new messages stay unread in Teamup and the managed controller is released. Resume worker to reacquire the exact controller.</p>}
    {binding.pause_state === "resuming" && <p>Resuming — native input remains paused until the exact controller is attached.</p>}
    {binding.pause_state === "error" && <p>Pause or resume needs attention. Inspect this binding before another control action.</p>}
    {busy && <p>Provider reports busy/external control. Teamup offers no takeover.</p>}
    <div className="worker-actions">
      {action("worker.inspect")}
      {action("controller.pause", canPause)}
      {action("controller.stop-task", canStopTask)}
      {action("controller.acquire", canAcquire)}
    </div>
    {managerOperation(service, "controller.pause") && binding.pause_state === "none" && !pauseAdapter && <p>Inspect this binding to check whether Pause is supported.</p>}
    <div className="last-action" role="status">{last && <><p><strong>Last action:</strong> {labelFor(last.operation_id)} · {last.state.replaceAll("_", " ")}</p><CommandOutcome command={last} /></>}</div>
    {configure.length > 0 && <details className="worker-details"><summary>Configure model</summary><div className="manager-form-grid">{configure.map((id) =>
      <div key={id}><ManagerOperationForm disabled={disabled} id={id} operation={managerOperation(service, id)!} service={service} controller={controller} binding={binding} /></div>)}</div>
      {choices?.result && <ConfigurationChoices result={choices.result} />}</details>}
    <details className="worker-details"><summary>Diagnostics</summary>
      <dl className="detail-grid"><dt>Binding</dt><dd>{binding.binding_id} · revision {binding.revision}</dd><dt>Binding state</dt><dd>{binding.binding_state}</dd><dt>Pause</dt><dd>{binding.pause_state}</dd><dt>Conversation</dt><dd>{binding.conversation_state}</dd><dt>Controller</dt><dd>{binding.controller_state}</dd><dt>Turn</dt><dd>{binding.turn_state}</dd><dt>Attachment</dt><dd>{binding.attachment_state}</dd><dt>Provider availability</dt><dd>{binding.availability_code} · evidence {binding.availability_observed_at ?? "unavailable"}</dd></dl>
      {inspection?.result ? <InspectionResult result={inspection.result} /> : <p>No inspection of this revision yet.</p>}
    </details>
  </article>;
}

/**
 * The room's own observations of a member, labelled and kept apart from the
 * manager's binding facts: neither is inferred from the other (plan D6).
 */
function RoomStatus({member}: {member: Member}) {
  const activity = member.activity;
  return <dl className="room-status">
    <div><dt>Presence</dt><dd>{humanize(member.presence)}{member.presence !== "online" && member.last_online_at ? ` · last online ${formatTime(member.last_online_at)}` : ""}</dd></div>
    <div><dt>Activity</dt><dd data-historical={activity?.historical} title={activity?.historical ? "Last observed state of an earlier session." : undefined}>{activity ? activityLabel(activity) : "Not reported yet"}</dd></div>
  </dl>;
}

export function CommandHistory({commands, plugins, onLoadOlder}: {commands: ServiceCommand[]; plugins: PluginStatus[]; onLoadOlder?:()=>void}) {
  const pluginByService = useMemo(() => new Map(plugins.filter((plugin) => plugin.service_id).map((plugin) => [plugin.service_id!, plugin.plugin_id])), [plugins]);
  return <section><h3>Service command outcomes</h3>{commands.length === 0 ? <p>No visible commands.</p> : <details className="runtime-card"><summary>{commands.length === 1 ? "1 command" : `${commands.length} commands`}</summary><ol className="command-list">{commands.map((command) => <li key={command.command_id}><strong>{command.operation_id}@{command.operation_version}</strong> · {command.state}<p>Owner: {pluginByService.get(command.service_id) ?? "unknown plugin"} ({command.service_id})</p>
    {command.result && <details><summary>Result</summary><pre>{JSON.stringify(command.result, null, 2)}</pre></details>}
    {command.operation_id === "worker.inspect" && command.state === "succeeded" && command.result && <InspectionResult result={command.result} />}
    {command.operation_id === "worker.configure-options" && command.state === "succeeded" && command.result && <ConfigurationChoices result={command.result} />}
    <CommandOutcome command={command} /></li>)}</ol></details>}{onLoadOlder&&<button type="button" onClick={onLoadOlder}>Load older commands</button>}</section>;
}

/** What a command's terminal state means, in the same words wherever it is shown. */
function CommandOutcome({command}: {command: ServiceCommand}) {
  return <>{command.terminal_code && <p>Code: {command.terminal_code}</p>}{command.terminal_summary && <p>{command.terminal_summary}</p>}
    {command.operation_id === "controller.stop-task" && command.state === "succeeded" && <p>Codex confirmed the exact task ended as interrupted. Inspect the worker for its current Pause status.</p>}
    {command.operation_id === "controller.stop-task" && command.state === "outcome_unknown" && <p>Stop task outcome is unknown: the task may have been interrupted. No automatic retry is performed. Inspect the worker and native conversation before choosing another action.</p>}
    {command.operation_id !== "controller.stop-task" && command.state === "outcome_unknown" && <p>No automatic retry is performed. Inspect provider state before any new command.</p>}{command.state === "failed" && <p>The exact operation failed. No replacement worker or conversation is created.</p>}</>;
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
