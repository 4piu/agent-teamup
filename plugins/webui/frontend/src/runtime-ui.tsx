import {useEffect, useId, useLayoutEffect, useMemo, useRef, useState, type ReactNode, type RefObject} from "react";
import {roomPermissions} from "./admin";
import {activityLabel, humanize} from "./composition";
import type {RuntimeView, PluginRelease, StagedPackage} from "./runtime";
import {Icon, IconButton} from "./icons";
import type {RoomController} from "./state";
import type {ManagedAdapter, Member, PluginStatus} from "./types";
import {Alert, Badge, Button, Dialog, InfoTip, Input, Select, Tab, Tabs, TruncatedText} from "./ui";
import {formatTime} from "./time-format";
import {failureText} from "./failure";
import {attachmentBytes} from "./bytes";
import {Presence} from "./presence";

/** Settings retains plugin administration and diagnostics; worker commands belong to the member controls. */
type SettingsTab = "webui" | "room" | "access" | "attachments" | "plugins" | "diagnostics";
const tabNames: Record<SettingsTab, string> = {webui: "General", room: "Room", access: "Access", attachments: "Attachments", plugins: "Plugins", diagnostics: "Diagnostics"};

/** The tabs shown, in the frozen order General → Room → Access → Attachments → Plugins → Diagnostics; Access follows its own surface, not plugin administration. */
export function settingsTabs(pluginAdministration: boolean, accessAvailable: boolean): SettingsTab[] {
  return ["webui", ...(pluginAdministration ? ["room" as const] : []), ...(accessAvailable ? ["access" as const] : []), ...(pluginAdministration ? ["attachments" as const, "plugins" as const, "diagnostics" as const] : [])];
}

/**
 * Settings, in tabs so this browser's choices, plugins and diagnostics do
 * not mix (owner, 2026-10-13). Web UI is for everyone; Plugins and
 * Diagnostics appear for a plugin administrator.
 */
export function SettingsPanel({controller, close, panelRef, returnTo, webui, access, attachments, headerActions, roomSettings, generalInstructions}: {controller: RoomController; close: () => void; panelRef?: RefObject<HTMLElement | null>; returnTo?: RefObject<HTMLElement | null>; webui: ReactNode; access?: ReactNode; attachments: ReactNode; headerActions?: ReactNode; roomSettings?: ReactNode; generalInstructions?: ReactNode}) {
  const [room, setRoom] = useState(() => controller.current());
  useEffect(() => controller.subscribe(setRoom), [controller]);
  const allowed = Boolean(room.snapshot && roomPermissions(room.snapshot).pluginAdministration);
  const tabs = settingsTabs(allowed, Boolean(access));
  const [tab, setTab] = useState<SettingsTab>("webui");
  const id = useId();
  const shown = tabs.includes(tab) ? tab : "webui";
  const tabStrip = useRef<HTMLDivElement | null>(null);
  // The strip mounts with the dialog's content, after this component, so it is observed once it exists.
  const [stripNode, setStripNode] = useState<HTMLDivElement | null>(null);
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
    if (!stripNode) return;
    measureTabs(); if (typeof ResizeObserver === "undefined") return; const observer = new ResizeObserver(measureTabs); observer.observe(stripNode);
    return () => observer.disconnect();
  }, [stripNode, tabs.length]);
  // The selected tab is always in view, on open and when it changes.
  useEffect(() => { document.getElementById(`${id}-${shown}-tab`)?.scrollIntoView?.({block: "nearest", inline: "nearest"}); }, [id, shown]);
  const scrollTabs = (direction: -1 | 1) => { const strip = tabStrip.current; strip?.scrollBy?.({left: direction * strip.clientWidth * 0.6, behavior: "smooth"}); };
  const move = (offset: number) => {
    const next = tabs[(tabs.indexOf(shown) + offset + tabs.length) % tabs.length];
    setTab(next);
    requestAnimationFrame(() => {
      const target = document.getElementById(`${id}-${next}-tab`);
      target?.focus(); target?.scrollIntoView({block: "nearest", inline: "nearest"});
    });
  };
  return <Dialog open dialogRef={panelRef} returnTo={returnTo} className="details-panel settings-panel" title="Settings" onClose={close} headerActions={headerActions}>
    {tabs.length > 1 && <div className="settings-tabs-wrap"><Tabs ref={(node) => { tabStrip.current = node; setStripNode(node); }} onScroll={measureTabs} className="settings-tabs" data-scroll="" aria-label="Settings sections"
      onKeyDown={(event) => {
        // The strip activates a tab as focus moves (the kit's Tabs only move focus when this leaves the key alone).
        if (event.key === "ArrowRight") { event.preventDefault(); move(1); }
        else if (event.key === "ArrowLeft") { event.preventDefault(); move(-1); }
        else if (event.key === "Home") { event.preventDefault(); move(-tabs.indexOf(shown)); }
        else if (event.key === "End") { event.preventDefault(); move(tabs.length - 1 - tabs.indexOf(shown)); }
      }}>
      {tabs.map((value) => <Tab key={value} id={`${id}-${value}-tab`} className="rounded-none border-0 border-b-2 border-transparent min-[640px]:text-base font-medium after:hidden aria-selected:border-primary" aria-selected={shown === value}
        aria-controls={`${id}-panel`} onClick={() => setTab(value)}>{tabNames[value]}</Tab>)}
    </Tabs>{edges.left && <Button variant="ghost" size="icon-sm" className="settings-tab-cue" data-side="left" aria-hidden="true" tabIndex={-1} onClick={() => scrollTabs(-1)}><span className="text-2xl leading-none">‹</span></Button>}{edges.right && <Button variant="ghost" size="icon-sm" className="settings-tab-cue" data-side="right" aria-hidden="true" tabIndex={-1} onClick={() => scrollTabs(1)}><span className="text-2xl leading-none">›</span></Button>}</div>}
    <div id={`${id}-panel`} role={tabs.length > 1 ? "tabpanel" : undefined} aria-labelledby={tabs.length > 1 ? `${id}-${shown}-tab` : undefined} className="settings-body">
      {shown === "webui" ? <>{webui}{!allowed && generalInstructions}</> : shown === "room" ? roomSettings : shown === "access" ? access : shown === "attachments" ? attachments : <RuntimeSections controller={controller} part={shown} />}
    </div>
  </Dialog>;
}

export function RuntimeSections({controller, part}: {controller: RoomController; part: "plugins" | "diagnostics"}) {
  const [runtime, setRuntime] = useState<RuntimeView>(() => controller.runtime.current());
  // The room too, so a card's presence and activity follow live updates.
  const [room, setRoom] = useState(() => controller.current());
  const snapshot = room.snapshot;
  const allowed = Boolean(snapshot && roomPermissions(snapshot).pluginAdministration);
  useEffect(() => controller.runtime.subscribe(setRuntime), [controller]);
  useEffect(() => controller.subscribe(setRoom), [controller]);
  useEffect(() => allowed ? controller.runtime.retain(part === "diagnostics") : undefined, [controller, allowed, part]);
  useEffect(() => { if (allowed && part === "plugins") void controller.runtime.refreshReleases(); }, [controller, allowed, part]);
  if (!snapshot || !allowed) return null;
  if (part === "plugins") return <>
    {runtime.error && <Alert tone="error" title={runtime.error} onDismiss={() => controller.runtime.dismissError()} dismissLabel="Dismiss error" />}
    <PluginList runtime={runtime} controller={controller} membersAvailable={room.connection==="connected"&&!room.error} />
  </>;
  return <div className="diagnostics">
    {runtime.storageError ? <Alert tone="error" title={runtime.storageError} className="storage-notice" />
      : runtime.storage && runtime.storage.attachments_bytes > runtime.storage.attachments_warn_bytes
        && <Alert tone="warning" title={`Attachments use ${attachmentBytes(runtime.storage.attachments_bytes)}. Nothing is removed automatically.`} className="storage-notice" />}
    {runtime.error && <Alert tone="error" title={runtime.error} onDismiss={() => controller.runtime.dismissError()} dismissLabel="Dismiss error" />}
    <section className="diagnostics-plugins" aria-labelledby="plugins-heading"><div className="runtime-group-heading"><h3 id="plugins-heading">Plugins</h3><Button variant="outline" size="sm" disabled={runtime.loading} onClick={()=>void controller.runtime.refresh()}>Refresh runtime</Button></div><div className="runtime-plugin-list">{runtime.plugins.map(plugin=><PluginCard key={plugin.plugin_id} plugin={plugin} runtime={runtime} controller={controller} membersAvailable={room.connection==="connected"&&!room.error}/>)}</div></section>
  </div>;
}

const pluginNames: Record<string, [string, string]> = {
  "teamup.session-manager": ["Managed agents", "Runs managed agents."],
  "teamup.discord-bridge": ["Discord bridge", "Mirrors channels to Discord."],
  "teamup.webui": ["Web UI", "This page."]
};

/** PN-1: Teamup's own plugins by their plain names, any other by its package's display name, else its ID. */
/** The reasons behind a plugin row's ⚠ (AT-426): what to do about an installed update or a process that may be left over. */
function rowWarning(plugin: PluginStatus, client: boolean): ReactNode {
  const lines = [plugin.enabled && !client && plugin.restart_needed ? "Update installed — Restart to apply" : "", plugin.runtime_reason === "stop_unconfirmed" ? "Check for a leftover process, then Restart again." : ""].filter(Boolean);
  return lines.length ? lines.map(line => <p key={line}>{line}</p>) : null;
}

/** The reasons behind the details title's ⚠ (AT-426). */
function detailWarning(plugin: PluginStatus): ReactNode {
  const lines = [plugin.restart_needed ? "An update is installed. Restarting this plugin applies it." : "", plugin.runtime_reason === "stop_unconfirmed" ? "Check for a leftover process, then Restart again." : "",
    plugin.registration_changed && !plugin.restart_needed ? "The selected bundle changed since this plugin was enabled." : ""].filter(Boolean);
  return lines.length ? lines.map(line => <p key={line}>{line}</p>) : null;
}

function pluginDisplayName(plugin: Pick<PluginStatus, "plugin_id" | "display_name">): string | undefined {
  return pluginNames[plugin.plugin_id]?.[0] ?? (plugin.display_name?.trim() || undefined);
}

export function pluginName(plugin: Pick<PluginStatus, "plugin_id" | "display_name">): string {
  return pluginDisplayName(plugin) ?? plugin.plugin_id;
}

/**
 * Plugins in plain words: what each does, whether it is on and running,
 * and the actions that apply. Versions, manifests and services are in
 * Diagnostics.
 */
export function newerRelease(release: string, pinned?: string): boolean {
  const parse = (v: string) => /^v?(0|[1-9]\d*)\.(0|[1-9]\d*)\.(0|[1-9]\d*)(?:-([0-9A-Za-z.-]+))?(?:\+[0-9A-Za-z.-]+)?$/.exec(v);
  const next = parse(release), current = pinned && parse(pinned);
  if (!next || !current) return false;
  for (let i = 1; i <= 3; i++) {
    const a = BigInt(next[i]), b = BigInt(current[i]);
    if (a !== b) return a > b;
  }
  // The release list contains stable versions only.
  return !next[4] && Boolean(current[4]);
}

export function PluginList({runtime, controller,membersAvailable}: {runtime: RuntimeView; controller: RoomController;membersAvailable:boolean}) {
  const [error, setError] = useState<string>();
  const [confirmOff, setConfirmOff] = useState<PluginStatus>();
  const [confirm, setConfirm] = useState<{plugin: PluginStatus; version?: string}>();
  const act = (run: () => Promise<void>) => { setError(undefined); void run().catch((cause) => setError(describe(cause))); };
  const busy = Boolean(runtime.releasePending);
  const releaseRead = runtime.releases;
  const available = releaseRead?.releases_state === "available";
  const allBusy = busy || Object.keys(runtime.pluginPending).length > 0;
  const confirmName = confirm && pluginName(confirm.plugin);
  return <div className="plugin-settings">
    {runtime.releasesLoading ? <p role="status">Checking for Teamup releases…</p>
      : releaseRead?.releases_state === "none" ? <p role="status">No Teamup releases are available yet.</p>
      : releaseRead?.releases_state === "unreachable" ? <p role="status">Couldn't check for Teamup releases. <Button variant="outline" disabled={busy} onClick={() => void controller.runtime.refreshReleases()}>Retry</Button></p> : null}
    {(error || runtime.changeError) && <Alert tone="error" title={runtime.changeError ?? error!} onDismiss={() => {setError(undefined); controller.runtime.dismissChangeError();}} dismissLabel="Dismiss error" detail={runtime.releaseRetry && <Button variant="outline" disabled={allBusy} onClick={() => act(() => controller.runtime.retryReleaseChange())}>Retry</Button>} />}
    {runtime.plugins.length === 0 ? <p>{runtime.loading ? "Loading…" : "No plugins are installed."}</p> : <ul className="plugin-list">{runtime.plugins.map((plugin) => {
      const name = pluginName(plugin);
      const purpose = pluginNames[plugin.plugin_id]?.[1] ?? (name === plugin.plugin_id ? "" : plugin.plugin_id);
      const pending = runtime.pluginPending[plugin.plugin_id];
      const changing = runtime.releasePending?.pluginID === plugin.plugin_id ? runtime.releasePending.label : undefined;
      const disabled = busy || Boolean(pending);
      const client = plugin.component_kind === "client";
      const webui = plugin.plugin_id === "teamup.webui";
      const release = available && releaseRead.plugins.find(p => p.plugin_id === plugin.plugin_id);
      const newer = release && newerRelease(release.newest_version, plugin.observed_version);
      return <li key={plugin.plugin_id} className="plugin-row">
        <div className="plugin-copy"><strong>{name}</strong>{/* A warning outranks a client note on the row: row warnings need a room-run plugin (`!client`) or a stopped-unconfirmed one, which a client's answer note never accompanies. */}{rowWarning(plugin, client) ? <InfoTip kind="warning" label={name}>{rowWarning(plugin, client)}</InfoTip> : runtime.clientNotes?.[plugin.plugin_id] ? <InfoTip kind="info" label={name}>{runtime.clientNotes[plugin.plugin_id]}</InfoTip> : null}{purpose && <span className="hint"> {purpose}</span>}</div>
        <Badge className="plugin-state">{changing ? `${changing}…` : pending ? `${pending}…` : pluginStateText(plugin)}</Badge>
        {plugin.observed_version && <p className="hint plugin-version">Version {plugin.observed_version}{!client && plugin.running_version && plugin.running_version !== plugin.observed_version ? ` (running ${plugin.running_version})` : ""}</p>}
        {(!client || newer || !webui) && <div className="plugin-actions">
          {!client && <>
            {!plugin.enabled && <Button variant="outline" type="button" disabled={disabled} onClick={() => act(() => controller.runtime.pluginEnable(plugin))}>Turn on</Button>}
            {plugin.enabled && !webui && <Button variant="outline" type="button" disabled={disabled} onClick={() => setConfirmOff(plugin)}>Turn off</Button>}
            {plugin.enabled && (plugin.plugin_id==="teamup.session-manager"?<ManagerRestartButton plugin={plugin} controller={controller} disabled={disabled} membersAvailable={membersAvailable}/>:<Button variant="outline" type="button" disabled={disabled} onClick={() => act(() => controller.runtime.pluginAction(plugin.plugin_id, "restart"))}>Restart</Button>)}
          </>}
          {newer && <Button variant="outline" disabled={allBusy} onClick={() => setConfirm({plugin, version: release.newest_version})}>Update to {release.newest_version}</Button>}
          {!webui && <Button variant="outline" className="plugin-remove" disabled={allBusy} onClick={() => setConfirm({plugin})}>Remove</Button>}
        </div>}
      </li>;
    })}</ul>}
    {available && releaseRead.plugins.some(p => !runtime.plugins.some(installed => installed.plugin_id === p.plugin_id)) && <>
      <h3 className="runtime-subheading">Available</h3><ul className="plugin-list">{releaseRead.plugins.filter(p => !runtime.plugins.some(installed => installed.plugin_id === p.plugin_id)).map(release => <AvailablePlugin key={release.plugin_id} release={release} pending={runtime.releasePending?.pluginID === release.plugin_id} disabled={allBusy} onInstall={version => act(() => controller.runtime.installRelease(release.plugin_id, version))}/>)}</ul>
    </>}
    <PackageSource runtime={runtime} controller={controller} membersAvailable={membersAvailable}/>
    <Presence>{confirmOff && <Dialog open actions="footer" title={`Turn off ${pluginName(confirmOff)}?`} context={pluginDisplayName(confirmOff) ? undefined : confirmOff.plugin_id} confirmLabel="Turn off" confirmVariant="destructive" onClose={() => setConfirmOff(undefined)}
      onConfirm={() => { const plugin = confirmOff; setConfirmOff(undefined); act(() => controller.runtime.pluginAction(plugin.plugin_id, "disable")); }}>
      {confirmOff.plugin_id === "teamup.session-manager"
        ? <p>Managed agents stop. Conversations and history are kept.</p>
        : <p>It stops until you turn it on again. Room history is kept.</p>}
    </Dialog>}</Presence>
    <Presence>{confirm && <Dialog open actions="footer" title={confirm.version ? `Update ${confirm.plugin.plugin_id === "teamup.webui" ? "the Web UI" : confirmName} to ${confirm.version}?` : confirm.plugin.plugin_id === "teamup.session-manager" ? "Remove the session manager?" : `Remove ${confirmName}?`} confirmLabel={confirm.version ? "Update" : "Remove"} confirmVariant={confirm.version ? "default" : "destructive"} onClose={() => setConfirm(undefined)}
      onConfirm={() => { const change = confirm; setConfirm(undefined); act(() => change.version ? controller.runtime.installRelease(change.plugin.plugin_id, change.version) : controller.runtime.removePlugin(change.plugin)); }}>
      {confirm.version ? <PluginUpdateEffect pluginID={confirm.plugin.plugin_id} enabled={Boolean(confirm.plugin.enabled)} controller={controller} membersAvailable={membersAvailable}/>
        : <p>{confirm.plugin.plugin_id === "teamup.session-manager" ? "Managed agents stop. Conversations and settings are kept." : "Its settings are kept."}</p>}
    </Dialog>}</Presence>
  </div>;
}

function packageName(pack: StagedPackage) { return pluginNames[pack.plugin_id]?.[0] ?? pack.display_name; }

function PackageSource({runtime, controller, membersAvailable}: {runtime: RuntimeView; controller: RoomController; membersAvailable: boolean}) {
  const file = useRef<HTMLInputElement>(null);
  const addressID = useId();
  const pack = runtime.stagedPackage;
  const pending = runtime.releasePending;
  const installing = pending?.package && pending.label === "Installing" ? pending.package : undefined;
  const disabled = Boolean(runtime.packageChecking || pending || Object.keys(runtime.pluginPending).length);
  return <section className="plugin-source" aria-labelledby={`${addressID}-heading`}>
    <h3 id={`${addressID}-heading`}>Install a plugin</h3>
    <div className="plugin-source-box">
      <label htmlFor={addressID}>Package address</label>
      <div className="plugin-source-controls">
        <Input className="ui-input" id={addressID} type="text" placeholder="https://…" value={runtime.packageAddress ?? ""} onChange={event => controller.runtime.setPackageAddress(event.target.value)}/>
        <Button variant="outline" disabled={disabled || !runtime.packageAddress} onClick={() => void controller.runtime.checkPackageAddress()}>Check</Button>
        <Button variant="outline" disabled={disabled} onClick={() => file.current?.click()}>Choose a file…</Button>
        <Input ref={file} type="file" hidden disabled={disabled} accept=".tar.gz,.tgz,application/gzip" onChange={event => {
          const selected = event.target.files?.[0]; event.target.value = "";
          if (selected) void controller.runtime.checkPackageFile(selected);
        }}/>
      </div>
      <p role="status">{runtime.packageChecking ? "Checking the package…" : installing ? `Installing ${packageName(installing)} ${installing.plugin_version}…` : ""}</p>
      {runtime.packageError && <p role="alert">{runtime.packageError}</p>}
      <Presence>{pack && <PackageConfirmation pack={pack} runtime={runtime} controller={controller} membersAvailable={membersAvailable}/>}</Presence>
    </div>
  </section>;
}

function PackageConfirmation({pack, runtime, controller, membersAvailable}: {pack: StagedPackage; runtime: RuntimeView; controller: RoomController; membersAvailable: boolean}) {
  const installed = pack.installed_version !== null;
  const plugin = runtime.plugins.find(p => p.plugin_id === pack.plugin_id);
  const name = packageName(pack);
  const webui = pack.plugin_id === "teamup.webui";
  const host = pack.source.kind === "url" ? new URL(pack.source.reference).host : null;
  // Normalize both authorities alike: host case and explicit HTTPS port 443
  // do not imply a different serving host. Keep the original text for display.
  const servedHost = pack.served_by ? new URL(`https://${pack.served_by}`).host : null;
  return <Dialog open actions="footer" title={installed ? `Replace ${name} ${pack.installed_version} with ${pack.plugin_version}?` : `Install ${name} ${pack.plugin_version}?`}
    confirmLabel={installed ? "Replace" : "Install"} onClose={() => void controller.runtime.discardPackage()} onConfirm={() => void controller.runtime.installPackage()}>
    <p className="plugin-source-reference">Plugin: {pack.plugin_id}</p>
    <p className="plugin-source-reference">From: {pack.source.reference}</p>
    {pack.served_by && servedHost !== host && <p className="plugin-source-reference">Served by: {pack.served_by}</p>}
    <p>Fingerprint (SHA-256): <code className="plugin-source-fingerprint">{pack.archive_sha256}</code></p>
    {installed ? <PluginUpdateEffect pluginID={pack.plugin_id} enabled={Boolean(plugin?.enabled)} controller={controller} membersAvailable={membersAvailable}/>
      : <p>{webui ? "Start it with teamup open in a terminal." : "It is turned on after it installs."}</p>}
    <p>Plugins run with your permissions. Install only plugins you trust.</p>
  </Dialog>;
}

function PluginUpdateEffect({pluginID, enabled, controller, membersAvailable}: {pluginID: string; enabled: boolean; controller: RoomController; membersAvailable: boolean}) {
  return pluginID === "teamup.webui" ? <p>The update is installed now. This page keeps the current version until you stop teamup open in its terminal, start it again and reload this page.</p>
    : pluginID === "teamup.session-manager" ? <ManagerUpdateImpact controller={controller} membersAvailable={membersAvailable}/>
    : <p>{enabled ? "It restarts to apply the update." : "It stays off until you turn it on."}</p>;
}

function AvailablePlugin({release,pending,disabled,onInstall}: {release:PluginRelease;pending:boolean;disabled:boolean;onInstall:(version:string)=>void}) {
  const [selected,setSelected] = useState(release.newest_version);
  const version = release.versions.includes(selected) ? selected : release.newest_version;
  const [name,purpose] = pluginNames[release.plugin_id] ?? [release.plugin_id, ""];
  return <li className="plugin-row"><div><strong>{name}</strong><span className="hint"> {purpose}</span></div>{pending && <Badge className="plugin-state">Installing…</Badge>}
    <div className="plugin-actions"><Select aria-label="Version" value={version} disabled={disabled} onChange={event => setSelected(event.target.value)}>{release.versions.map(v => <option key={v} value={v}>{v}</option>)}</Select><Button variant="outline" disabled={disabled} onClick={() => onInstall(version)}>Install</Button></div>
  </li>;
}

function ManagerUpdateImpact({controller,membersAvailable}:{controller:RoomController;membersAvailable:boolean}) {
  const [room,setRoom] = useState(() => controller.current());
  useEffect(() => controller.subscribe(setRoom), [controller]);
  const impact = restartImpact(membersAvailable && room.snapshot && room.live ? room.live.members : undefined);
  return <ManagerImpactText impact={impact}/>;
}

export function pluginStateText(plugin:PluginStatus):string {
  if(plugin.runtime_reason==="stop_unconfirmed")return "Stopping — the old process isn't confirmed gone, so nothing was started";
  if(plugin.component_kind==="client")return "Started from the terminal";
  if(!plugin.enabled)return "Off";
  if(plugin.runtime_state==="running")return plugin.service_availability&&plugin.service_availability!=="ready"?`On, ${plugin.service_availability}`:"On";
  return `On, not running${plugin.last_failure?` (${plugin.last_failure})`:""}${plugin.runtime_reason?` — ${plugin.runtime_reason}`:""}`;
}

/** The card's `Running version` row (page.md §18.4). */
export function runningVersionText(plugin: PluginStatus): string {
  if (plugin.component_kind === "client") return "not applicable";
  return plugin.runtime_state === "running" ? plugin.running_version ?? "unknown" : plugin.pinned_version ?? "not running";
}
/** The card's `Runtime` row (page.md §18.4). */
export function runtimeRowText(plugin: PluginStatus): string {
  if (plugin.component_kind === "client") return "Started from the terminal";
  if (plugin.runtime_reason === "stop_unconfirmed") return "Stopping — the old process isn't confirmed gone, so nothing was started";
  return `${plugin.runtime_state ?? "not started"}${plugin.runtime_reason ? ` — ${plugin.runtime_reason}` : ""}`;
}

export function PluginCard({plugin, runtime, controller,membersAvailable}: {plugin: PluginStatus; runtime: RuntimeView; controller: RoomController;membersAvailable:boolean}) {
  const [error, setError] = useState<string>();
  const card = useRef<HTMLDivElement>(null), name = useRef<HTMLSpanElement>(null);
  const [tipAt, setTipAt] = useState<{left: number; top: number}>();
  useLayoutEffect(() => {
    const box = card.current, text = name.current;
    if (!box || !text || typeof ResizeObserver === "undefined") return;
    // Right after the last line of the name, so a wrapped name keeps its icon on the last line.
    const place = () => {
      const lines = text.getClientRects(), last = lines[lines.length - 1], at = box.getBoundingClientRect();
      if (last) setTipAt({left: last.right - at.left, top: last.top + last.height / 2 - at.top - box.clientTop});
    };
    place();
    const watch = new ResizeObserver(place);
    watch.observe(box);
    return () => watch.disconnect();
  }, [plugin.display_name, plugin.plugin_id]);
  const pending = runtime.pluginPending[plugin.plugin_id];
  const act = async (action: "disable" | "stop" | "restart") => {
    if (action === "disable" && plugin.plugin_id === "teamup.session-manager" && !window.confirm("Disable session manager and stop its owned controllers? The active controller count is unknown and may change. Native conversations and room history remain.")) return;
    setError(undefined); try { await controller.runtime.pluginAction(plugin.plugin_id, action); } catch (cause) { setError(describe(cause)); }
  };
  const warning = detailWarning(plugin);
  // The ⚠ is a button, so it can't sit inside the summary (axe nested-interactive); it is placed right after the name instead. It comes first in the DOM, so in the tab order it sits next to the summary.
  return <div className={warning ? "runtime-card runtime-card-warned" : "runtime-card"} ref={card}>{warning && <span className="runtime-card-tip" style={tipAt ? {insetInlineStart: tipAt.left, insetBlockStart: tipAt.top} : undefined}><InfoTip kind="warning" label={pluginName(plugin)}>{warning}</InfoTip></span>}<details><summary className="ui-details-summary"><Icon name="caret-down" /><strong><span ref={name}>{pluginName(plugin)}</span></strong><Badge>{plugin.state}{plugin.enabled ? " · enabled" : ""}</Badge></summary>
    <dl className="detail-grid"><dt>Kind</dt><dd>{plugin.component_kind ?? "unknown"}</dd><dt>Selected version</dt><dd>{plugin.observed_version ?? "none"}</dd><dt>Selected manifest</dt><dd>{plugin.manifest_path ?? "none"}</dd><dt>Running version</dt><dd>{runningVersionText(plugin)}</dd><dt>Pinned manifest</dt><dd>{plugin.pinned_manifest_path ?? "none"}</dd><dt>Enabled</dt><dd>{plugin.enabled ? "yes" : "no"}</dd><dt>Runtime</dt><dd>{runtimeRowText(plugin)}</dd><dt>Service availability</dt><dd>{plugin.enabled && plugin.component_kind === "service" ? plugin.service_availability ?? "unknown" : "not applicable"}</dd></dl>
    {plugin.last_failure && <p className="validation-error">Last service failure: {plugin.last_failure}</p>}
    <p>Managed adapters: {plugin.managed_adapters.map(adapterLabel).join(", ") || "none"}</p>
    {plugin.resource_disclosures && <details><summary className="ui-details-summary"><Icon name="caret-down" />Informational resource disclosure</summary><pre>{JSON.stringify(plugin.resource_disclosures, null, 2)}</pre></details>}
    {plugin.component_kind !== "client" ? <>
    {error && <Alert tone="error" title={error} onDismiss={() => setError(undefined)} dismissLabel="Dismiss error" />}{pending && <p role="status">Pending: {pending}</p>}
    <div className="message-actions">{!plugin.enabled && <Button variant="outline" type="button" disabled={Boolean(pending)} onClick={() => { setError(undefined); void controller.runtime.pluginEnable(plugin).catch((cause) => setError(describe(cause))); }}>Enable</Button>}{!plugin.enabled && plugin.plugin_id === "teamup.discord-bridge" && <InfoTip kind="info" label="Enable">Configure Discord settings in a terminal with <code>teamup plugin configure teamup.discord-bridge</code> before enabling. Settings are project-local.</InfoTip>}
      {plugin.enabled && <><Button variant="outline" type="button" disabled={Boolean(pending)} onClick={() => void act("disable")}>Disable</Button><Button variant="outline" type="button" disabled={Boolean(pending)} onClick={() => void act("stop")}>Stop owned process</Button>{plugin.plugin_id==="teamup.session-manager"?<ManagerRestartButton plugin={plugin} controller={controller} disabled={Boolean(pending)} label="Restart explicitly" membersAvailable={membersAvailable}/>:<Button variant="outline" type="button" disabled={Boolean(pending)} onClick={() => void act("restart")}>Restart explicitly</Button>}</>}</div></> : <p>This client is registration-only and manually launched. Project enablement and managed runtime actions do not apply.</p>}
  </details></div>;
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
  return <>{error&&<Alert tone="error" title={error} onDismiss={() => setError(undefined)} dismissLabel="Dismiss error" />}<Button variant="outline" type="button" disabled={disabled} onClick={()=>{setRoom(controller.current());setOpen(true);}}>{label}</Button>{open&&<Dialog open actions="footer" title={plugin.restart_needed?"Restart to apply the update?":"Restart the session manager?"} confirmLabel="Restart" onClose={()=>setOpen(false)} onConfirm={restart}>
    <ManagerImpactText impact={impact}/>
  </Dialog>}</>;
}

function ManagerImpactText({impact}:{impact:RestartImpact}) { return <>
    <p>Restarting stops every managed agent's controller. Work in progress is interrupted and isn't re-run. Agents set to run come back with their conversation; you may need to ask them to continue.</p>
    {!impact.loaded?<p>Couldn't check which agents are working</p>:impact.managed===0?<p>No managed agents.</p>:<>
      {impact.working.length>0&&<p><strong>Working now:</strong> {impact.working.join(", ")}</p>}
      {impact.unknown.length>0&&<p><strong>Activity unknown:</strong> {impact.unknown.join(", ")}</p>}
      {impact.idle>0&&<p><strong>Idle:</strong> {impact.idle}</p>}
      {impact.offline>0&&<p><strong>Not connected now:</strong> {impact.offline}. They have no running controller now; agents set to run may start after the restart.</p>}
    </>}
  </>; }

function adapterLabel(adapter: ManagedAdapter): string { return `${adapter.adapter_id}/${adapter.adapter_version}/${adapter.subject_namespace}`; }


function describe(error:unknown):string {return failureText(error);}
