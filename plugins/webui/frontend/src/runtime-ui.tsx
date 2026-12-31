import {inlineScrollEdges, inlineSign, tabIndexForKey} from "./inline-direction";
import {usePageDirection} from "./language-runtime";
import {useEffect, useId, useLayoutEffect, useMemo, useRef, useState, useSyncExternalStore, type ReactNode, type RefObject} from "react";
import {roomPermissions} from "./admin";
import {activityLabel} from "./composition";
import type {RuntimeView, PluginRelease, StagedPackage} from "./runtime";
import {newerRelease, pluginUpdateAvailable, releaseLabelText, updateWaiting} from "./runtime";
import {Icon, IconButton, TabCue} from "./icons";
import type {RoomController} from "./state";
import type {ManagedAdapter, Member, PluginStatus} from "./types";
import {Alert, Badge, Button, Dialog, InfoTip, Input, Select, Tab, Tabs, TruncatedText} from "./ui";
import {formatTime} from "./time-format";
import {failureShown} from "./failure";
import {attachmentBytes} from "./bytes";
import {ResourcesCard} from "./resources-ui";
import {Presence} from "./presence";
import {PluginSettingsForm} from "./plugin-settings";
import type {ConfigDocument} from "./config-settings";
import {hasKey, i18n, t, useT} from "./i18n";
import {say, valueText, type Text} from "./words";

/** Settings retains plugin administration and diagnostics; worker commands belong to the member controls. */
type SettingsTab = "webui" | "room" | "access" | "attachments" | "plugins" | "diagnostics";
const tabName = (tab: SettingsTab): string => t(`runtime.tab.${tab}`);

/** The tabs shown, in the frozen order General → Room → Access → Attachments → Plugins → Diagnostics; Access follows its own surface, not plugin administration. */
export function settingsTabs(pluginAdministration: boolean, accessAvailable: boolean): SettingsTab[] {
  return ["webui", ...(pluginAdministration ? ["room" as const] : []), ...(accessAvailable ? ["access" as const] : []), ...(pluginAdministration ? ["attachments" as const, "plugins" as const, "diagnostics" as const] : [])];
}

/**
 * Settings, in tabs so this browser's choices, plugins and diagnostics do
 * not mix. Web UI is for everyone; Plugins and
 * Diagnostics appear for a plugin administrator.
 */
/** the small round dot that says a plugin update is waiting; the text is on its owner's name. */
export function UpdateDot({className = ""}: {className?: string}) { return <span className={`update-dot ${className}`.trim()} aria-hidden="true" />; }
/** whether a plugin update is waiting, following the controller's latest reads. */
export function useUpdateWaiting(controller: RoomController): boolean {
  const [runtime, setRuntime] = useState(() => controller.runtime.current());
  useEffect(() => controller.runtime.subscribe(setRuntime), [controller]);
  return updateWaiting(runtime.knownPlugins, runtime.knownReleases);
}

/** the top bar's dot. Only a plugin administrator starts the reads (the room refuses them to anyone else) or sees the dot. */
export function useUpdateDot(controller: RoomController, administrator: boolean): boolean {
  useEffect(() => administrator ? controller.runtime.watchUpdates() : undefined, [controller, administrator]);
  return useUpdateWaiting(controller) && administrator;
}

export function SettingsPanel({controller, close, panelRef, returnTo, webui, access, attachments, headerActions, roomSettings, generalInstructions}: {controller: RoomController; close: () => void; panelRef?: RefObject<HTMLElement | null>; returnTo?: RefObject<HTMLElement | null>; webui: ReactNode; access?: ReactNode; attachments: ReactNode; headerActions?: ReactNode; roomSettings?: ReactNode; generalInstructions?: ReactNode}) {
  const t = useT();
  const pageDirection = usePageDirection();
  const [room, setRoom] = useState(() => controller.current());
  useEffect(() => controller.subscribe(setRoom), [controller]);
  const allowed = Boolean(room.snapshot && roomPermissions(room.snapshot).pluginAdministration);
  const tabs = settingsTabs(allowed, Boolean(access));
  const updateWaitingNow = useUpdateWaiting(controller) && allowed;
  const [tab, setTab] = useState<SettingsTab>("webui");
  const id = useId();
  const shown = tabs.includes(tab) ? tab : "webui";
  const tabStrip = useRef<HTMLDivElement | null>(null);
  // The strip mounts with the dialog's content, after this component, so it is observed once it exists.
  const [stripNode, setStripNode] = useState<HTMLDivElement | null>(null);
  const [edges, setEdges] = useState({before: false, after: false});
  const measureTabs = () => {
    const strip = tabStrip.current;
    if (!strip) return;
    const next = inlineScrollEdges(strip, pageDirection);
    setEdges(previous => previous.before === next.before && previous.after === next.after ? previous : next);
  };
  // An overlay cue, not a new layout row, exposes hidden tabs. It exists only
  // while the open Settings strip overflows; no polling or background work.
  useEffect(() => {
    if (!stripNode) return;
    measureTabs(); if (typeof ResizeObserver === "undefined") return; const observer = new ResizeObserver(measureTabs); observer.observe(stripNode);
    return () => observer.disconnect();
  }, [stripNode, tabs.length, pageDirection]);
  // The selected tab is always in view, on open and when it changes.
  useEffect(() => { document.getElementById(`${id}-${shown}-tab`)?.scrollIntoView?.({block: "nearest", inline: "nearest"}); }, [id, shown, pageDirection]);
  const scrollTabs = (direction: -1 | 1) => { const strip = tabStrip.current; strip?.scrollBy?.({left: direction * inlineSign(pageDirection) * strip.clientWidth * 0.6, behavior: "smooth"}); };
  const move = (index: number) => {
    const next = tabs[index];
    setTab(next);
    requestAnimationFrame(() => {
      const target = document.getElementById(`${id}-${next}-tab`);
      target?.focus(); target?.scrollIntoView({block: "nearest", inline: "nearest"});
    });
  };
  return <Dialog open dialogRef={panelRef} returnTo={returnTo} className="details-panel settings-panel" title={t("runtime.settings")} onClose={close} headerActions={headerActions}>
    {tabs.length > 1 && <div className="settings-tabs-wrap"><Tabs ref={(node) => { tabStrip.current = node; setStripNode(node); }} onScroll={measureTabs} className="settings-tabs" data-scroll="" aria-label={t("runtime.settingsSections")}
      onKeyDown={(event) => {
        // The strip activates a tab as focus moves (the kit's Tabs only move focus when this leaves the key alone).
        const next = tabIndexForKey(event.key, tabs.indexOf(shown), tabs.length, pageDirection);
        if (next >= 0) { event.preventDefault(); move(next); }
      }}>
      {tabs.map((value) => <Tab key={value} id={`${id}-${value}-tab`} className="rounded-none border-0 border-b-2 border-transparent min-[640px]:text-base font-medium after:hidden aria-selected:border-primary" aria-selected={shown === value}
        aria-controls={`${id}-panel`} aria-label={value === "plugins" && updateWaitingNow ? t("runtime.tab.pluginsUpdate") : undefined} onClick={() => setTab(value)}>{tabName(value)}{value === "plugins" && updateWaitingNow && <UpdateDot className="update-dot-tab" />}</Tab>)}
    </Tabs>{edges.before && <Button variant="outline" size="icon-sm" className="settings-tab-cue" data-side="left" aria-hidden="true" tabIndex={-1} onClick={() => scrollTabs(-1)}><TabCue previous /></Button>}{edges.after && <Button variant="outline" size="icon-sm" className="settings-tab-cue" data-side="right" aria-hidden="true" tabIndex={-1} onClick={() => scrollTabs(1)}><TabCue /></Button>}</div>}
    <div id={`${id}-panel`} role={tabs.length > 1 ? "tabpanel" : undefined} aria-labelledby={tabs.length > 1 ? `${id}-${shown}-tab` : undefined} className="settings-body">
      {shown === "webui" ? <>{webui}{!allowed && generalInstructions}</> : shown === "room" ? roomSettings : shown === "access" ? access : shown === "attachments" ? attachments : <RuntimeSections controller={controller} part={shown} />}
    </div>
  </Dialog>;
}

export function RuntimeSections({controller, part}: {controller: RoomController; part: "plugins" | "diagnostics"}) {
  const t = useT();
  const [runtime, setRuntime] = useState<RuntimeView>(() => controller.runtime.current());
  // The room too, so a card's presence and activity follow live updates.
  const [room, setRoom] = useState(() => controller.current());
  const config = useSyncExternalStore(controller.configSettings.subscribe, controller.configSettings.current, controller.configSettings.current);
  const snapshot = room.snapshot;
  const allowed = Boolean(snapshot && roomPermissions(snapshot).pluginAdministration);
  useEffect(() => controller.runtime.subscribe(setRuntime), [controller]);
  useEffect(() => controller.subscribe(setRoom), [controller]);
  useEffect(() => allowed ? controller.runtime.retain(part === "diagnostics") : undefined, [controller, allowed, part]);
  useEffect(() => { if (allowed && part === "plugins") void controller.runtime.refreshReleases(); }, [controller, allowed, part]);
  if (!snapshot || !allowed) return null;
  if (part === "plugins") return <>
    {runtime.error && <Alert tone="error" title={say(runtime.error)} onDismiss={() => controller.runtime.dismissError()} dismissLabel={t("runtime.dismissError")} />}
    <PluginList runtime={runtime} controller={controller} config={config.document} membersAvailable={room.connection==="connected"&&!room.error} />
  </>;
  return <div className="diagnostics">
    {runtime.storageError ? <Alert tone="error" title={say(runtime.storageError)} className="storage-notice" />
      : runtime.storage && runtime.storage.attachments_bytes > runtime.storage.attachments_warn_bytes
        && <Alert tone="warning" title={t("runtime.attachmentsUse", {size: attachmentBytes(runtime.storage.attachments_bytes)})} className="storage-notice" />}
    {runtime.error && <Alert tone="error" title={say(runtime.error)} onDismiss={() => controller.runtime.dismissError()} dismissLabel={t("runtime.dismissError")} />}
    <section className="diagnostics-plugins" aria-labelledby="plugins-heading">
      <div className="runtime-group-heading">
        <h3 id="plugins-heading">{t("runtime.plugins")}</h3>
        <Button variant="outline" size="sm" disabled={runtime.loading} onClick={()=>void controller.runtime.refresh()}>{t("runtime.refresh")}</Button>
      </div>
      <div className="runtime-plugin-list">
        {runtime.plugins.map(plugin => <PluginCard key={plugin.plugin_id} plugin={plugin} runtime={runtime} controller={controller} membersAvailable={room.connection === "connected" && !room.error}/>)}
        <ResourcesCard storage={runtime.storage} storageError={runtime.storageError} resources={runtime.resources} error={runtime.resourcesError}
          plugins={runtime.plugins} members={room.live?.members ?? snapshot.members} pluginName={pluginName}/>
      </div>
    </section>
  </div>;
}

const pluginNameKeys: Record<string, [string, string]> = {
  "teamup.session-manager": ["runtime.plugin.sessionManager", "runtime.plugin.sessionManagerPurpose"],
  "teamup.webui": ["runtime.plugin.webui", "runtime.plugin.webuiPurpose"]
};
/** Teamup's own plugin's plain name and purpose, in the page's language. */
function pluginNames(id: string): [string, string] | undefined {
  const keys = pluginNameKeys[id];
  return keys && [t(keys[0]), t(keys[1])];
}

/** The reasons behind a plugin row's warning. */
function rowWarning(plugin: PluginStatus, client: boolean): ReactNode {
  const stopUnconfirmed = plugin.runtime_reason === "stop_unconfirmed";
  const stoppedAfterProblem = plugin.enabled && !client && !stopUnconfirmed && plugin.runtime_state !== "running"
    && (plugin.last_failure || plugin.runtime_reason);
  const lines = [
    plugin.enabled && !client && plugin.restart_needed ? t("runtime.warn.updateInstalledRestart") : "",
    stopUnconfirmed ? t("runtime.warn.leftover") : "",
    stoppedAfterProblem ? t("runtime.warn.stoppedAfterProblem") : "",
  ].filter(Boolean);
  return lines.length ? lines.map(line => <p key={line}>{line}</p>) : null;
}

/** The reasons behind the details title's ⚠. */
function detailWarning(plugin: PluginStatus): ReactNode {
  const lines = [plugin.restart_needed ? t("runtime.warn.updateInstalled") : "", plugin.runtime_reason === "stop_unconfirmed" ? t("runtime.warn.leftover") : "",
    plugin.registration_changed && !plugin.restart_needed ? t("runtime.warn.bundleChanged") : ""].filter(Boolean);
  return lines.length ? lines.map(line => <p key={line}>{line}</p>) : null;
}

function pluginDisplayName(plugin: Pick<PluginStatus, "plugin_id" | "display_name">): string | undefined {
  return pluginNames(plugin.plugin_id)?.[0] ?? (plugin.display_name?.trim() || undefined);
}

export function pluginName(plugin: Pick<PluginStatus, "plugin_id" | "display_name">): string {
  return pluginDisplayName(plugin) ?? plugin.plugin_id;
}

/**
 * Plugins in plain words: what each does, whether it is on and running,
 * and the actions that apply. Versions, manifests and services are in
 * Diagnostics.
 */
export {newerRelease};

export function PluginList({runtime, controller, config, membersAvailable}: {runtime: RuntimeView; controller: RoomController; config?: ConfigDocument; membersAvailable: boolean}) {
  const t = useT();
  const [error, setError] = useState<Text>();
  const [openSettings, setOpenSettings] = useState<string>();
  const formID = useId();
  const [confirmOff, setConfirmOff] = useState<PluginStatus>();
  const [confirm, setConfirm] = useState<{plugin: PluginStatus; version?: string}>();
  const act = (run: () => Promise<void>) => { setError(undefined); void run().catch((cause) => setError(describe(cause))); };
  const busy = Boolean(runtime.releasePending);
  const releaseRead = runtime.releases;
  const available = releaseRead?.releases_state === "available";
  const allBusy = busy || Object.keys(runtime.pluginPending).length > 0;
  const confirmName = confirm && pluginName(confirm.plugin);
  return <div className="plugin-settings">
    {runtime.releasesLoading ? <p role="status">{t("runtime.checkingReleases")}</p>
      : releaseRead?.releases_state === "none" ? <p role="status">{t("runtime.noReleases")}</p>
      : releaseRead?.releases_state === "unreachable" ? <p role="status">{t("runtime.releasesUnreachable")} <Button variant="outline" disabled={busy} onClick={() => void controller.runtime.refreshReleases()}>{t("runtime.retry")}</Button></p> : null}
    {(error || runtime.changeError) && <Alert tone="error" title={say(runtime.changeError ?? error!)} onDismiss={() => {setError(undefined); controller.runtime.dismissChangeError();}} dismissLabel={t("runtime.dismissError")} detail={runtime.releaseRetry && <Button variant="outline" disabled={allBusy} onClick={() => act(() => controller.runtime.retryReleaseChange())}>{t("runtime.retry")}</Button>} />}
    {runtime.plugins.length === 0 ? <p>{runtime.loading ? t("runtime.loading") : t("runtime.noPlugins")}</p> : <ul className="plugin-list">{runtime.plugins.map((plugin) => {
      const name = pluginName(plugin);
      const names = pluginNames(plugin.plugin_id);
      const purpose = names?.[1] ?? (name === plugin.plugin_id ? "" : plugin.plugin_id);
      const builtFromSource = names !== undefined && plugin.source_kind === "dir";
      const pending = runtime.pluginPending[plugin.plugin_id];
      const changing = runtime.releasePending?.pluginID === plugin.plugin_id ? runtime.releasePending.label : undefined;
      const disabled = busy || Boolean(pending);
      const client = plugin.component_kind === "client";
      const webui = plugin.plugin_id === "teamup.webui";
      const release = available && releaseRead.plugins.find(p => p.plugin_id === plugin.plugin_id);
      const newer = release && pluginUpdateAvailable(plugin, release);
      const settings = config?.plugin_settings?.[plugin.plugin_id];
      const expanded = openSettings === plugin.plugin_id;
      const warning = rowWarning(plugin, client);
      const running = !changing && !pending && plugin.runtime_reason !== "stop_unconfirmed"
        && (client ? webui : plugin.enabled && plugin.runtime_state === "running");
      return <li key={plugin.plugin_id} className="plugin-row">
        <div className="plugin-copy"><strong>{name}</strong>{warning ? <InfoTip kind="warning" label={name}>{warning}</InfoTip> : runtime.clientNotes?.[plugin.plugin_id] ? <InfoTip kind="info" label={name}>{say(runtime.clientNotes[plugin.plugin_id])}</InfoTip> : null}{purpose && <span className="hint"> {purpose}</span>}</div>
        <Badge className="plugin-state" tone={running ? "success" : "neutral"}>{changing ? t("runtime.pendingLabel", {label: releaseLabelText(changing)}) : pending ? t("runtime.pendingLabel", {label: valueText("runtime.pending", pending)}) : pluginStateText(plugin)}</Badge>
        {plugin.observed_version && <p className="hint plugin-version">{!client && plugin.running_version && plugin.running_version !== plugin.observed_version ? t("runtime.versionRunning", {version: plugin.observed_version, running: plugin.running_version}) : t("runtime.version", {version: plugin.observed_version})}</p>}
        {(!client || newer || builtFromSource || !webui || settings) && <div className="plugin-actions">
          {!client && <>
            {!plugin.enabled && <Button variant="outline" type="button" disabled={disabled} onClick={() => act(() => controller.runtime.pluginEnable(plugin))}>{t("runtime.enable")}</Button>}
            {plugin.enabled && !webui && <Button variant="outline" type="button" disabled={disabled} onClick={() => setConfirmOff(plugin)}>{t("runtime.disable")}</Button>}
            {plugin.enabled && (plugin.plugin_id==="teamup.session-manager"?<ManagerRestartButton plugin={plugin} controller={controller} disabled={disabled} membersAvailable={membersAvailable}/>:<Button variant="outline" type="button" disabled={disabled} onClick={() => act(() => controller.runtime.pluginAction(plugin.plugin_id, "restart"))}>{t("runtime.restart")}</Button>)}
          </>}
          {newer && <Button variant="outline" disabled={allBusy} onClick={() => setConfirm({plugin, version: release.newest_version})}>{t("runtime.updateTo", {version: release.newest_version})}</Button>}
          {builtFromSource && <span className="hint self-center">{t("runtime.builtFromSource")}</span>}
          {!webui && <Button variant="outline" className="plugin-remove" disabled={allBusy} onClick={() => setConfirm({plugin})}>{t("runtime.remove")}</Button>}
          {settings && <Button variant="outline" aria-expanded={expanded} aria-controls={expanded ? formID : undefined}
            onClick={() => setOpenSettings(expanded ? undefined : plugin.plugin_id)}>
            {t("runtime.settings")} <Icon name="caret-down" />
          </Button>}
        </div>}
        {expanded && settings && config && <PluginSettingsForm id={formID} pluginID={plugin.plugin_id}
          revision={config.revision} section={settings} store={controller.configSettings} />}
      </li>;
    })}</ul>}
    {available && releaseRead.plugins.some(p => !runtime.plugins.some(installed => installed.plugin_id === p.plugin_id)) && <>
      <h3 className="runtime-subheading">{t("runtime.available")}</h3><ul className="plugin-list">{releaseRead.plugins.filter(p => !runtime.plugins.some(installed => installed.plugin_id === p.plugin_id)).map(release => <AvailablePlugin key={release.plugin_id} release={release} pending={runtime.releasePending?.pluginID === release.plugin_id} disabled={allBusy} onInstall={version => act(() => controller.runtime.installRelease(release.plugin_id, version))}/>)}</ul>
    </>}
    <PackageSource runtime={runtime} controller={controller} membersAvailable={membersAvailable}/>
    <Presence>{confirmOff && <Dialog open actions="footer" title={t("runtime.disableTitle", {name: pluginName(confirmOff)})} context={pluginDisplayName(confirmOff) ? undefined : <bdi dir="ltr">{confirmOff.plugin_id}</bdi>} confirmLabel={t("runtime.disable")} confirmVariant="destructive" onClose={() => setConfirmOff(undefined)}
      onConfirm={() => { const plugin = confirmOff; setConfirmOff(undefined); act(() => controller.runtime.pluginAction(plugin.plugin_id, "disable")); }}>
      {confirmOff.plugin_id === "teamup.session-manager"
        ? <p>{t("runtime.disableManager")}</p>
        : <p>{t("runtime.disableOther")}</p>}
    </Dialog>}</Presence>
    <Presence>{confirm && <Dialog open actions="footer" title={confirm.version ? t("runtime.updateTitle", {name: confirm.plugin.plugin_id === "teamup.webui" ? t("runtime.theWebUi") : confirmName, version: confirm.version}) : confirm.plugin.plugin_id === "teamup.session-manager" ? t("runtime.removeManagerTitle") : t("runtime.removeTitle", {name: confirmName})} confirmLabel={confirm.version ? t("runtime.update") : t("runtime.remove")} confirmVariant={confirm.version ? "default" : "destructive"} onClose={() => setConfirm(undefined)}
      onConfirm={() => { const change = confirm; setConfirm(undefined); act(() => change.version ? controller.runtime.installRelease(change.plugin.plugin_id, change.version) : controller.runtime.removePlugin(change.plugin)); }}>
      {confirm.version ? <PluginUpdateEffect pluginID={confirm.plugin.plugin_id} enabled={Boolean(confirm.plugin.enabled)} controller={controller} membersAvailable={membersAvailable}/>
        : <p>{confirm.plugin.plugin_id === "teamup.session-manager" ? t("runtime.removeManagerEffect") : t("runtime.removeOtherEffect")}</p>}
    </Dialog>}</Presence>
  </div>;
}

function packageName(pack: StagedPackage) { return pluginNames(pack.plugin_id)?.[0] ?? pack.display_name; }

function PackageSource({runtime, controller, membersAvailable}: {runtime: RuntimeView; controller: RoomController; membersAvailable: boolean}) {
  const t = useT();
  const file = useRef<HTMLInputElement>(null);
  const addressID = useId();
  const pack = runtime.stagedPackage;
  const pending = runtime.releasePending;
  const installing = pending?.package && pending.label === "Installing" ? pending.package : undefined;
  const disabled = Boolean(runtime.packageChecking || pending || Object.keys(runtime.pluginPending).length);
  return <section className="plugin-source" aria-labelledby={`${addressID}-heading`}>
    <h3 id={`${addressID}-heading`}>{t("runtime.installPlugin")}</h3>
    <div className="plugin-source-box">
      <label htmlFor={addressID}>{t("runtime.packageAddress")}</label>
      <div className="plugin-source-controls">
        <Input className="ui-input" id={addressID} type="text" placeholder={t("runtime.packagePlaceholder")} value={runtime.packageAddress ?? ""} onChange={event => controller.runtime.setPackageAddress(event.target.value)}/>
        <Button variant="outline" disabled={disabled || !runtime.packageAddress} onClick={() => void controller.runtime.checkPackageAddress()}>{t("runtime.check")}</Button>
        <Button variant="outline" disabled={disabled} onClick={() => file.current?.click()}>{t("runtime.chooseFile")}</Button>
        <Input ref={file} type="file" hidden disabled={disabled} accept=".tar.gz,.tgz,.zip,application/gzip,application/zip" onChange={event => {
          const selected = event.target.files?.[0]; event.target.value = "";
          if (selected) void controller.runtime.checkPackageFile(selected);
        }}/>
      </div>
      <p role="status">{runtime.packageChecking ? t("runtime.checkingPackage") : installing ? t("runtime.installingPackage", {name: packageName(installing), version: installing.plugin_version}) : ""}</p>
      {runtime.packageError && <p role="alert">{say(runtime.packageError)}</p>}
      <Presence>{pack && <PackageConfirmation key={pack.package_id} pack={pack} runtime={runtime} controller={controller} membersAvailable={membersAvailable}/>}</Presence>
    </div>
  </section>;
}

function PackageConfirmation({pack, runtime, controller, membersAvailable}: {pack: StagedPackage; runtime: RuntimeView; controller: RoomController; membersAvailable: boolean}) {
  const t = useT();
  const installed = pack.installed_version !== null;
  const plugin = runtime.plugins.find(entry => entry.plugin_id === pack.plugin_id);
  const previousEnabled = useRef(Boolean(plugin?.enabled));
  const enabled = membersAvailable && plugin ? Boolean(plugin.enabled) : previousEnabled.current;
  useLayoutEffect(() => {previousEnabled.current = enabled;}, [enabled]);
  const name = packageName(pack);
  const webui = pack.plugin_id === "teamup.webui";
  const host = pack.source.kind === "url" ? new URL(pack.source.reference).host : null;
  // Normalize both authorities alike: host case and explicit HTTPS port 443
  // do not imply a different serving host. Keep the original text for display.
  const servedHost = pack.served_by ? new URL(`https://${pack.served_by}`).host : null;
  return <Dialog open actions="footer" title={installed ? t("runtime.replaceTitle", {name, installed: pack.installed_version, version: pack.plugin_version}) : t("runtime.installTitle", {name, version: pack.plugin_version})}
    confirmLabel={installed ? t("runtime.replace") : t("runtime.install")} onClose={() => void controller.runtime.discardPackage()} onConfirm={() => void controller.runtime.installPackage()}>
    <p className="plugin-source-reference">{t("runtime.pluginLine", {id: pack.plugin_id})}</p>
    <p className="plugin-source-reference">{t("runtime.fromLine", {source: pack.source.reference})}</p>
    {pack.served_by && servedHost !== host && <p className="plugin-source-reference">{t("runtime.servedByLine", {host: pack.served_by})}</p>}
    <p>{t("runtime.fingerprint")} <code dir="ltr" className="plugin-source-fingerprint">{pack.archive_sha256}</code></p>
    {installed ? <PluginUpdateEffect pluginID={pack.plugin_id} enabled={enabled} controller={controller} membersAvailable={membersAvailable} retainImpact/>
      : <p>{webui ? t("runtime.startWebui") : t("runtime.enabledAfterInstall")}</p>}
    <p>{t("runtime.trustWarning")}</p>
  </Dialog>;
}

function PluginUpdateEffect({pluginID, enabled, controller, membersAvailable, retainImpact}: {pluginID: string; enabled: boolean; controller: RoomController; membersAvailable: boolean; retainImpact?: boolean}) {
  const t = useT();
  return pluginID === "teamup.webui" ? <p>{t("runtime.webuiUpdateEffect")}</p>
    : pluginID === "teamup.session-manager" ? <ManagerUpdateImpact controller={controller} membersAvailable={membersAvailable} retainImpact={retainImpact}/>
    : <p>{enabled ? t("runtime.restartsToApply") : t("runtime.staysDisabled")}</p>;
}

function AvailablePlugin({release,pending,disabled,onInstall}: {release:PluginRelease;pending:boolean;disabled:boolean;onInstall:(version:string)=>void}) {
  const t = useT();
  const [selected,setSelected] = useState(release.newest_version);
  const version = release.versions.includes(selected) ? selected : release.newest_version;
  const [name,purpose] = pluginNames(release.plugin_id) ?? [release.plugin_id, ""];
  return <li className="plugin-row"><div><strong>{name}</strong><span className="hint"> {purpose}</span></div>{pending && <Badge className="plugin-state">{t("runtime.installing")}</Badge>}
    <div className="plugin-actions"><Select aria-label={t("runtime.versionLabel")} value={version} disabled={disabled} onChange={event => setSelected(event.target.value)}>{release.versions.map(v => <option key={v} value={v}>{v}</option>)}</Select><Button variant="outline" disabled={disabled} onClick={() => onInstall(version)}>{t("runtime.install")}</Button></div>
  </li>;
}

function ManagerUpdateImpact({controller, membersAvailable, retainImpact}: {controller: RoomController; membersAvailable: boolean; retainImpact?: boolean}) {
  const [room, setRoom] = useState(() => controller.current());
  useEffect(() => controller.subscribe(setRoom), [controller]);
  const members = membersAvailable && room.snapshot ? room.live?.members : undefined;
  const lastMembers = useRef(members);
  useLayoutEffect(() => {
    if (retainImpact && members) lastMembers.current = members;
  }, [retainImpact, members]);
  // An open package confirmation keeps its last live impact until fresh members are available again.
  return <ManagerImpactText impact={restartImpact(members ?? (retainImpact ? lastMembers.current : undefined))}/>;
}

function pluginAvailabilityText(availability: string): string {
  const key = `runtime.availability.${availability}`;
  return t(hasKey(key) ? key : "runtime.availability.unknown");
}

export function pluginStateText(plugin: PluginStatus): string {
  if (plugin.runtime_reason === "stop_unconfirmed") return t("runtime.state.stopUnconfirmed");
  if (plugin.component_kind === "client") {
    return t(plugin.plugin_id === "teamup.webui" ? "runtime.state.running" : "runtime.state.fromTerminal");
  }
  if (!plugin.enabled) return t("runtime.state.off");
  if (plugin.runtime_state === "running") {
    const availability = plugin.service_availability;
    return availability && availability !== "ready"
      ? t("runtime.state.onAvail", {availability: pluginAvailabilityText(availability)})
      : t("runtime.state.on");
  }
  return t("runtime.state.notRunning");
}

/** The card's `Running version` row. */
export function runningVersionText(plugin: PluginStatus): string {
  if (plugin.component_kind === "client") return t("runtime.notApplicable");
  return plugin.runtime_state === "running" ? plugin.running_version ?? t("runtime.unknown") : plugin.pinned_version ?? t("runtime.notRunningShort");
}
/** The card's `Runtime` row. */
export function runtimeRowText(plugin: PluginStatus): string {
  if (plugin.component_kind === "client") return t("runtime.state.fromTerminal");
  if (plugin.runtime_reason === "stop_unconfirmed") return t("runtime.state.stopUnconfirmed");
  const state = plugin.runtime_state ? valueText("runtime.runtimeState", plugin.runtime_state) : t("runtime.notStarted");
  return plugin.runtime_reason ? t("runtime.stateReason", {state, reason: plugin.runtime_reason}) : state;
}

export function PluginCard({plugin, runtime, controller,membersAvailable}: {plugin: PluginStatus; runtime: RuntimeView; controller: RoomController;membersAvailable:boolean}) {
  const t = useT();
  const [error, setError] = useState<Text>();
  const rtl = usePageDirection() === "rtl";
  const card = useRef<HTMLDivElement>(null), name = useRef<HTMLSpanElement>(null);
  const [tipAt, setTipAt] = useState<{start: number; top: number}>();
  useLayoutEffect(() => {
    const box = card.current, text = name.current;
    if (!box || !text || typeof ResizeObserver === "undefined") return;
    // The inline end of the last line of the name, so a wrapped name keeps its icon on the last line.
    const place = () => {
      const lines = text.getClientRects(), last = lines[lines.length - 1], at = box.getBoundingClientRect();
      if (last) setTipAt({start: rtl ? at.right - last.left : last.right - at.left, top: last.top + last.height / 2 - at.top - box.clientTop});
    };
    place();
    const watch = new ResizeObserver(place);
    watch.observe(box);
    return () => watch.disconnect();
  }, [plugin.display_name, plugin.plugin_id, rtl]);
  const pending = runtime.pluginPending[plugin.plugin_id];
  const act = async (action: "disable" | "stop" | "restart") => {
    if (action === "disable" && plugin.plugin_id === "teamup.session-manager" && !window.confirm(t("runtime.confirmDisableManager"))) return;
    setError(undefined); try { await controller.runtime.pluginAction(plugin.plugin_id, action); } catch (cause) { setError(describe(cause)); }
  };
  const warning = detailWarning(plugin);
  // The ⚠ is a button, so it can't sit inside the summary (axe nested-interactive); it is placed right after the name instead. It comes first in the DOM, so in the tab order it sits next to the summary.
  return <div className={warning ? "runtime-card runtime-card-warned" : "runtime-card"} ref={card}>{warning && <span className="runtime-card-tip" style={tipAt ? {insetInlineStart: tipAt.start, insetBlockStart: tipAt.top} : undefined}><InfoTip kind="warning" label={pluginName(plugin)}>{warning}</InfoTip></span>}<details><summary className="ui-details-summary"><Icon name="caret-down" /><strong><span ref={name} dir={pluginDisplayName(plugin) ? "auto" : "ltr"}>{pluginName(plugin)}</span></strong><Badge>{plugin.enabled ? t("runtime.stateEnabled", {state: valueText("runtime.pluginState", plugin.state)}) : valueText("runtime.pluginState", plugin.state)}</Badge></summary>
    <dl className="detail-grid"><dt>{t("runtime.kind")}</dt><dd>{plugin.component_kind ? valueText("runtime.kind", plugin.component_kind) : t("runtime.unknown")}</dd><dt>{t("runtime.selectedVersion")}</dt><dd>{plugin.observed_version ?? t("runtime.none")}</dd><dt>{t("runtime.selectedManifest")}</dt><dd>{plugin.manifest_path ? <bdi dir="ltr">{plugin.manifest_path}</bdi> : t("runtime.none")}</dd><dt>{t("runtime.runningVersion")}</dt><dd>{runningVersionText(plugin)}</dd><dt>{t("runtime.pinnedManifest")}</dt><dd>{plugin.pinned_manifest_path ? <bdi dir="ltr">{plugin.pinned_manifest_path}</bdi> : t("runtime.none")}</dd><dt>{t("runtime.enabledRow")}</dt><dd>{plugin.enabled ? t("runtime.yes") : t("runtime.no")}</dd><dt>{t("runtime.runtime")}</dt><dd>{runtimeRowText(plugin)}</dd><dt>{t("runtime.serviceAvailability")}</dt><dd>{plugin.enabled && plugin.component_kind === "service" ? plugin.service_availability ? pluginAvailabilityText(plugin.service_availability) : t("runtime.unknown") : t("runtime.notApplicable")}</dd></dl>
    {plugin.last_failure && <p className="validation-error">{t("runtime.lastFailure", {failure: plugin.last_failure})}</p>}
    <p>{t("runtime.managedAdapters", {adapters: plugin.managed_adapters.map(adapterLabel).join(", ") || t("runtime.none")})}</p>
    {plugin.resource_disclosures && <details><summary className="ui-details-summary"><Icon name="caret-down" />{t("runtime.resourceDisclosure")}</summary><pre dir="ltr">{JSON.stringify(plugin.resource_disclosures, null, 2)}</pre></details>}
    {plugin.component_kind !== "client" ? <>
    {error && <Alert tone="error" title={say(error)} onDismiss={() => setError(undefined)} dismissLabel={t("runtime.dismissError")} />}{pending && <p role="status">{t("runtime.pendingStatus", {pending: valueText("runtime.pending", pending)})}</p>}
    <div className="message-actions">{!plugin.enabled && <Button variant="outline" type="button" disabled={Boolean(pending)} onClick={() => { setError(undefined); void controller.runtime.pluginEnable(plugin).catch((cause) => setError(describe(cause))); }}>{t("runtime.enable")}</Button>}
      {plugin.enabled && <><Button variant="outline" type="button" disabled={Boolean(pending)} onClick={() => void act("disable")}>{t("runtime.disable")}</Button><Button variant="outline" type="button" disabled={Boolean(pending)} onClick={() => void act("stop")}>{t("runtime.stopOwned")}</Button>{plugin.plugin_id==="teamup.session-manager"?<ManagerRestartButton plugin={plugin} controller={controller} disabled={Boolean(pending)} label={t("runtime.restartExplicitly")} membersAvailable={membersAvailable}/>:<Button variant="outline" type="button" disabled={Boolean(pending)} onClick={() => void act("restart")}>{t("runtime.restartExplicitly")}</Button>}</>}</div></> : <p>{t("runtime.clientNote")}</p>}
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

export function ManagerRestartButton({plugin,controller,disabled,label,membersAvailable}:{plugin:PluginStatus;controller:RoomController;disabled?:boolean;label?:string;membersAvailable?:boolean}){
  const t=useT();
  const [open,setOpen]=useState(false),[room,setRoom]=useState(()=>controller.current()),[error,setError]=useState<Text>();
  useEffect(()=>open?controller.subscribe(setRoom):undefined,[controller,open]);
  const available=membersAvailable??(room.connection==="connected"&&!room.error);
  const impact=restartImpact(available&&room.snapshot&&room.live?room.live.members:undefined);
  const restart=()=>{setOpen(false);setError(undefined);void controller.runtime.pluginAction(plugin.plugin_id,"restart").catch(cause=>setError(describe(cause)));};
  return <>{error&&<Alert tone="error" title={say(error)} onDismiss={() => setError(undefined)} dismissLabel={t("runtime.dismissError")} />}<Button variant="outline" type="button" disabled={disabled} onClick={()=>{setRoom(controller.current());setOpen(true);}}>{label ?? t("runtime.restart")}</Button>{open&&<Dialog open actions="footer" title={plugin.restart_needed?t("runtime.restartApplyTitle"):t("runtime.restartManagerTitle")} confirmLabel={t("runtime.restart")} onClose={()=>setOpen(false)} onConfirm={restart}>
    <ManagerImpactText impact={impact}/>
  </Dialog>}</>;
}

function ManagerImpactText({impact}:{impact:RestartImpact}) { const t=useT(); return <>
    <p>{t("runtime.restartImpact")}</p>
    {!impact.loaded?<p>{t("runtime.impactUnknown")}</p>:impact.managed===0?<p>{t("runtime.noManaged")}</p>:<>
      {impact.working.length>0&&<p><strong>{t("runtime.workingNow")}</strong> {impact.working.join(", ")}</p>}
      {impact.unknown.length>0&&<p><strong>{t("runtime.activityUnknown")}</strong> {impact.unknown.join(", ")}</p>}
      {impact.idle>0&&<p><strong>{t("runtime.idle")}</strong> {impact.idle}</p>}
      {impact.offline>0&&<p><strong>{t("runtime.notConnected")}</strong> {t("runtime.notConnectedAfter", {count: impact.offline})}</p>}
    </>}
  </>; }

function adapterLabel(adapter: ManagedAdapter): string { return `${adapter.adapter_id}/${adapter.adapter_version}/${adapter.subject_namespace}`; }


function describe(error:unknown):Text {return failureShown(error);}
