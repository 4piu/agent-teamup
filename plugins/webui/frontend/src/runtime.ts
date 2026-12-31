import {newRequestKey} from "./request-key";
import type { PluginStatus } from "./types";
import { HTTPError, TransportResponseLostError, type RoomTransport } from "./transport";
import { failureShown, OwnWording } from "./failure";
import { t } from "./i18n";
import { words, type Text } from "./words";
export type StoragePart = {bytes: number} | {error: string};
export const storagePartNames = ["database", "attachments", "logs", "programs", "other"] as const;
export interface StorageDiagnostics {
    attachments_bytes: number;
    attachments_warn_bytes: number;
    parts: Record<typeof storagePartNames[number], StoragePart>;
}
export interface ResourceGroup {
    kind: "room" | "plugin" | "worker";
    plugin_id?: string;
    member_id?: string;
    state: "measured" | "not_running" | "unavailable";
    reason?: string;
    cpu_percent?: number;
    memory_bytes?: number;
    processes?: number;
}
export interface ResourceDiagnostics { measured_at: string; sample_ms: number; groups: ResourceGroup[] }
/** how often the page measures again while a place that shows resources is open. */
export const resourceInterval = 30000;
export interface PluginRelease { plugin_id: string; newest_version: string; versions: string[] }
export interface PluginReleases { releases_state: "available" | "none" | "unreachable"; plugins: PluginRelease[] }
// newerRelease: Semantic Versioning 2.0 precedence, so a dev
// is older than the stable it leads to and newer than the previous one.
export function newerRelease(release: string, pinned?: string): boolean {
  const parse = (v: string) => /^v?(0|[1-9]\d*)\.(0|[1-9]\d*)\.(0|[1-9]\d*)(?:-([0-9A-Za-z.-]+))?(?:\+[0-9A-Za-z.-]+)?$/.exec(v);
  const next = parse(release), current = pinned && parse(pinned);
  if (!next || !current) return false;
  for (let i = 1; i <= 3; i++) {
    const a = BigInt(next[i]), b = BigInt(current[i]);
    if (a !== b) return a > b;
  }
  if (!next[4] || !current[4]) return !next[4] && Boolean(current[4]);
  const a = next[4].split("."), b = current[4].split(".");
  for (let i = 0; i < Math.min(a.length, b.length); i++) {
    if (a[i] === b[i]) continue;
    const numA = /^\d+$/.test(a[i]), numB = /^\d+$/.test(b[i]);
    if (numA && numB) return BigInt(a[i]) > BigInt(b[i]);
    if (numA !== numB) return numB;
    return a[i] > b[i];
  }
  return a.length > b.length;
}

export function pluginUpdateAvailable(plugin: Pick<PluginStatus, "observed_version" | "source_kind">, release: PluginRelease): boolean {
    return plugin.source_kind !== "dir" && newerRelease(release.newest_version, plugin.observed_version);
}

/** The dot shows when an installed plugin has an available update. */
export function updateWaiting(installed: Pick<PluginStatus, "plugin_id" | "observed_version" | "source_kind">[] | undefined, releases: PluginReleases | undefined): boolean {
    if (!installed || releases?.releases_state !== "available") return false;
    return releases.plugins.some(release => installed.some(plugin => plugin.plugin_id === release.plugin_id && pluginUpdateAvailable(plugin, release)));
}
/** how often the page asks again while open. */
export const updateCheckInterval = 24 * 60 * 60 * 1000;
export interface StagedPackage {
    package_id: string; plugin_id: string; display_name: string; plugin_version: string;
    component_kind: "service" | "connector" | "client";
    source: {kind: "url" | "upload"; reference: string};
    served_by: string | null; archive_sha256: string; installed_version: string | null;
}
interface ReleaseChange { package?: StagedPackage; path: string; body: string; pluginID: string; label: "Installing" | "Updating" | "Removing" }
/** What a person reads for a pending change; `label` itself stays a stable code. */
export const releaseLabelText = (label: ReleaseChange["label"]): string => t(`runtime.release.${label}`);
export interface RuntimeView {
    packageAddress?: string;
    packageChecking?: boolean;
    packageError?: Text;
    stagedPackage?: StagedPackage;
    clientNotes?: Record<string, Text>;
    releases?: PluginReleases;
    releasesLoading?: boolean;
    releasePending?: ReleaseChange;
    releaseRetry?: ReleaseChange;
    changeError?: Text;
    open: boolean;
    loading: boolean;
    loaded: boolean;
    error?: Text;
    storage?: StorageDiagnostics;
    storageError?: Text;
    resources?: ResourceDiagnostics;
    resourcesError?: Text;
    plugins: PluginStatus[];
    pluginPending: Record<string, string>;
    /** The latest answers behind the update dot; a failed read leaves them undefined. */
    knownReleases?: PluginReleases;
    knownPlugins?: {plugin_id: string; observed_version?: string}[];
}
/** Plugin administration only. Worker control belongs to WorkerCommands. */
export class RuntimeController {
    private state: RuntimeView = { open: false, loading: false, loaded: false, plugins: [], pluginPending: {} };
    private listeners = new Set<(state: RuntimeView) => void>();
    private generation = 0;
    private request = 0;
    private resourceRequest = 0;
    private releaseRequest = 0;
    private knownSeq = 0;
    private holders = 0;
    private storageHolders = 0;
    private stopped = false;
    private timer?: number;
    constructor(private readonly transport: RoomTransport) { }
    current = () => this.state;
    subscribe = (listener: (state: RuntimeView) => void) => { this.listeners.add(listener); listener(this.state); return () => { this.listeners.delete(listener); }; };
    async open() { if (this.stopped)
        return; const generation = ++this.generation; this.patch({ open: true }); await this.refresh(); this.poll(generation); }
    close() { ++this.generation; if (this.timer !== undefined)
        this.transport.cancelLater(this.timer); this.timer = undefined; this.patch({ open: false }); }
    stop() { this.stopped = true; this.close(); }
    retain(storage = false) {
        if (storage) this.storageHolders++;
        if (this.holders++ === 0) void this.open();
        else if (storage && this.storageHolders === 1) void this.refresh();
        let released = false;
        return () => {
            if (released) return;
            released = true;
            if (storage && --this.storageHolders === 0) {
                ++this.resourceRequest;
                this.patch({storage: undefined, storageError: undefined, resources: undefined, resourcesError: undefined});
            }
            if (--this.holders === 0) this.close();
        };
    }
    /** reads the releases and installed plugins once now and every 24 hours until released; a failed read clears the dot. */
    watchUpdates() {
        if (this.stopped) return () => {};
        let live = true, timer: number | undefined;
        const read = async () => {
            timer = undefined;
            const seq = ++this.knownSeq;
            try {
                const [releases, plugins] = await Promise.all([
                    this.transport.fetchJSON<PluginReleases>("/api/v1/plugin-releases"),
                    this.transport.fetchJSON<{plugins: PluginStatus[]}>("/api/v1/plugins")]);
                // A read that began before a later one (this watch's or the Plugins tab's) never overwrites it.
                if (live && !this.stopped && seq === this.knownSeq) this.patch({knownReleases: releases, knownPlugins: plugins.plugins});
            } catch { if (live && !this.stopped && seq === this.knownSeq) this.patch({knownReleases: undefined}); }
            if (live && !this.stopped) timer = this.transport.later(() => void read(), updateCheckInterval);
        };
        void read();
        return () => { live = false; if (timer !== undefined) this.transport.cancelLater(timer); };
    }
    setPackageAddress(packageAddress: string) { this.patch({packageAddress}); }
    packageControlsBusy() { return Boolean(this.state.packageChecking || this.state.releasePending || Object.keys(this.state.pluginPending).length); }
    async checkPackageAddress() {
        if (this.packageControlsBusy()) return;
        const url = this.state.packageAddress ?? "";
        // URL.search/hash omit an empty ?/#; URL also normalizes missing hosts.
        let valid = false;
        try { const parsed = new URL(url); valid = /^https:\/\/[^/]/i.test(url) && parsed.protocol === "https:" && Boolean(parsed.host) && !parsed.username && !parsed.password && !url.includes("?") && !url.includes("#") && !/^https:\/\/[^/]*@/i.test(url) && new TextEncoder().encode(url).length <= 2048; } catch { /* invalid URL */ }
        if (!valid) { this.patch({packageError: words("runtime.badAddress")}); return; }
        await this.stagePackage({method: "POST", headers: {"Content-Type": "application/json"}, body: JSON.stringify({url})});
    }
    async checkPackageFile(file: File) {
        if (this.packageControlsBusy()) return;
        if (file.size > 128 * 1024 * 1024) { this.patch({packageError: words("runtime.tooLarge")}); return; }
        const nameBytes = new TextEncoder().encode(file.name).length;
        if (nameBytes < 1 || nameBytes > 255 || /[\u0000-\u001f\u007f/\\]/u.test(file.name)) {
            this.patch({packageError: words("runtime.badFileName")}); return;
        }
        const body = new FormData(); body.append("package", file);
        await this.stagePackage({method: "POST", body});
    }
    private async stagePackage(init: RequestInit) {
        this.patch({packageChecking: true, packageError: undefined});
        try {
            const stagedPackage = await this.transport.fetchJSON<StagedPackage>("/api/v1/plugin-packages", init);
            this.patch({stagedPackage});
        } catch (cause) {
            const arrived = cause instanceof TransportResponseLostError ? cause.cause : cause;
            const body = arrived instanceof HTTPError ? (arrived.document as {error?: {code?: string; message?: unknown}})?.error : undefined;
            const declared = arrived instanceof HTTPError && ((arrived.status >= 400 && arrived.status < 500) || (arrived.status === 502 && body?.code === "package_download_failed"));
            this.patch({packageError: declared && typeof body?.message === "string" ? body.message : words("runtime.checkFailed")});
        } finally { this.patch({packageChecking: false}); }
    }
    async discardPackage() {
        const pack = this.state.stagedPackage;
        this.patch({stagedPackage: undefined});
        if (pack) try { await this.transport.fetchJSON(`/api/v1/plugin-packages/${pack.package_id}`, {method: "DELETE"}); } catch { /* The room keeps at most one staged package. */ }
    }
    async installPackage() {
        const pack = this.state.stagedPackage;
        if (!pack || this.state.releasePending || Object.keys(this.state.pluginPending).length) return;
        this.patch({stagedPackage: undefined});
        await this.releaseChange({path: `/api/v1/plugin-packages/${pack.package_id}:install`, body: JSON.stringify({idempotency_key: newRequestKey()}), pluginID: pack.plugin_id,
            label: this.state.plugins.some(p => p.plugin_id === pack.plugin_id) ? "Updating" : "Installing", package: pack});
    }
    dismissChangeError() { this.patch({changeError: undefined}); }
    async refreshReleases() {
        if (!this.state.open || this.stopped) return;
        const generation = this.generation, request = ++this.releaseRequest, seq = ++this.knownSeq;
        this.patch({releases: undefined, releasesLoading: true});
        let releases: PluginReleases;
        try { releases = await this.transport.fetchJSON<PluginReleases>("/api/v1/plugin-releases"); }
        catch { releases = {releases_state: "unreachable", plugins: []}; }
        if (this.stopped) return;
        // The dot follows the newest-started read even when Settings closed meanwhile; the panel's own view only the current opening's.
        const newest = seq === this.knownSeq;
        if (generation === this.generation && request === this.releaseRequest)
            this.patch({releases, releasesLoading: false, ...(newest ? {knownReleases: releases} : {})});
        else if (newest) this.patch({knownReleases: releases});
    }
    async installRelease(pluginID: string, version: string) {
        return this.releaseChange({path: "/api/v1/plugin-releases:install", body: JSON.stringify({plugin_id: pluginID, version, idempotency_key: newRequestKey()}), pluginID,
            label: this.state.plugins.some(p => p.plugin_id === pluginID) ? "Updating" : "Installing"});
    }
    async removePlugin(plugin: PluginStatus) {
        return this.releaseChange({path: `/api/v1/plugins/${encodeURIComponent(plugin.plugin_id)}:remove`, body: JSON.stringify({idempotency_key: newRequestKey()}), pluginID: plugin.plugin_id, label: "Removing"});
    }
    async retryReleaseChange() { if (this.state.releaseRetry) await this.releaseChange(this.state.releaseRetry); }
    private async releaseChange(change: ReleaseChange) {
        if (this.state.releasePending || Object.keys(this.state.pluginPending).length) return;
        this.patch({releasePending: change, releaseRetry: undefined, changeError: undefined});
        let error: Text | undefined, retry: ReleaseChange | undefined;
        try {
            const result = await this.transport.fetchJSON<{outcome?: string; start_failure?: string}>(change.path, {method: "POST", headers: {"Content-Type": "application/json"}, body: change.body});
            if (change.package) this.patch({packageAddress: ""});
            if (result.outcome === "start_failed") error = words("runtime.startFailed", {reason: result.start_failure});
            const note = result.outcome === "updated_restart_in_terminal" ? words("runtime.updatedRestart")
                : result.outcome === "installed_run_in_terminal" ? words("runtime.installedRun") : undefined;
            if (note) this.patch({clientNotes: {...this.state.clientNotes, [change.pluginID]: note}});
        } catch (cause) {
            const lost = cause instanceof TransportResponseLostError;
            const arrived = lost && cause.cause instanceof HTTPError ? cause.cause : cause;
            const body = arrived instanceof HTTPError ? (arrived.document as {error?: {code?: string; message?: unknown}})?.error : undefined;
            // Only declared room failures prove an answer arrived. A proxy's
            // upstream failure leaves admission unknown and needs exact Retry.
            const declared = change.path === "/api/v1/plugin-releases:install"
                ? ["release_unreachable", "release_download_failed", "release_checksum_mismatch"].includes(body?.code ?? "")
                : body?.code === "plugin_stop_failed";
            if (change.package) {
                const refused = arrived instanceof HTTPError && arrived.status >= 400 && arrived.status < 500;
                if (refused && typeof body?.message === "string") error = body.message;
                else { error = words("runtime.lostAnswer"); retry = change; }
            }
            else if (typeof body?.message === "string" && (!lost || declared)) error = body.message;
            else if (lost) { error = words("runtime.lostAnswer"); retry = change; }
            else error = failureShown(cause);
        } finally {
            await this.refresh();
            this.patch({releasePending: undefined, releaseRetry: retry, changeError: error});
        }
    }
    dismissError() { this.patch({error: undefined}); }
    async refresh() {
        if (!this.state.open || this.stopped) return;
        const generation = this.generation, request = ++this.request;
        const readStorage = this.storageHolders > 0;
        this.patch({ loading: true, error: undefined });
        // The process sample takes a moment; its answer lands on its own and never holds up the rest.
        if (readStorage) void this.refreshResources(generation);
        const [plugins] = await Promise.allSettled([
            this.transport.fetchJSON<{plugins: PluginStatus[]}>("/api/v1/plugins"),
            readStorage ? this.refreshStorage(generation, request) : undefined
        ]);
        if (generation !== this.generation || request !== this.request || this.stopped) return;
        const next: Partial<RuntimeView> = {loading: false};
        if (plugins.status === "fulfilled") {
            next.plugins = plugins.value.plugins;
            next.knownPlugins = plugins.value.plugins;
            next.loaded = true;
        } else next.error = failureShown(plugins.reason);
        this.patch(next);
    }
    private async refreshStorage(generation: number, request: number) {
        const [storage] = await Promise.allSettled([this.readStorage()]);
        if (generation !== this.generation || request !== this.request || this.stopped || this.storageHolders === 0) return;
        if (storage.status === "fulfilled") this.patch({storage: storage.value, storageError: undefined});
        else this.patch({storage: undefined, storageError: failureShown(storage.reason)});
    }
    private async readStorage(): Promise<StorageDiagnostics> {
        const value = await this.transport.fetchJSON<StorageDiagnostics>("/api/v1/diagnostics/storage");
        if (!value || !Number.isInteger(value.attachments_bytes) || value.attachments_bytes < 0 ||
            !Number.isSafeInteger(value.attachments_warn_bytes) || value.attachments_warn_bytes < 1048576) {
            throw new Error("The room returned invalid storage diagnostics.");
        }
        const parts = value.parts as Record<string, {bytes?: unknown; error?: unknown} | undefined> | undefined;
        const invalid = () => new Error("The room returned invalid storage diagnostics.");
        if (!parts || typeof parts !== "object" || Object.keys(parts).length !== storagePartNames.length) throw invalid();
        for (const name of storagePartNames) {
            const part = parts[name];
            if (!part || typeof part !== "object" || Object.keys(part).length !== 1) throw invalid();
            const counted = Number.isSafeInteger(part.bytes) && (part.bytes as number) >= 0;
            const failed = typeof part.error === "string" && part.error !== "";
            if (!counted && !failed) throw invalid();
        }
        // The attachments part is the same measure as the warning's own count.
        if (parts.attachments?.bytes !== value.attachments_bytes) throw invalid();
        return value;
    }
    private async refreshResources(generation: number) {
        const request = ++this.resourceRequest;
        const [value] = await Promise.allSettled([this.readResources()]);
        if (generation !== this.generation || request !== this.resourceRequest || this.stopped || this.storageHolders === 0) return;
        if (value.status === "fulfilled") this.patch({resources: value.value, resourcesError: undefined});
        else this.patch({resources: undefined, resourcesError: failureShown(value.reason)});
    }
    private async readResources(): Promise<ResourceDiagnostics> {
        const value = await this.transport.fetchJSON<ResourceDiagnostics>("/api/v1/diagnostics/resources");
        const invalid = () => new Error("The room returned invalid resource diagnostics.");
        if (!value || typeof value.measured_at !== "string" || !Array.isArray(value.groups)) throw invalid();
        for (const group of value.groups) {
            if (!group || !["room", "plugin", "worker"].includes(group.kind) || !["measured", "not_running", "unavailable"].includes(group.state)) throw invalid();
            if (group.state === "measured" && (!Number.isFinite(group.cpu_percent) || !Number.isSafeInteger(group.memory_bytes))) throw invalid();
        }
        return value;
    }
    /**
     * Measures once now and every 30 seconds until released, for a place that shows one worker's resources.
     * Each answer goes to `onRead`. A failed read gives the shared failure text; an answer after release is dropped.
     */
    watchResources(onRead: (resources: ResourceDiagnostics | undefined, error?: Text) => void) {
        if (this.stopped) return () => {};
        let live = true, timer: number | undefined;
        const read = async () => {
            timer = undefined;
            if (!live || this.stopped) return;
            let value: ResourceDiagnostics | undefined;
            let error: Text | undefined;
            try { value = await this.readResources(); } catch (cause) { if (live && !this.stopped) error = failureShown(cause); }
            if (!live || this.stopped) return;
            onRead(value, error);
            timer = this.transport.later(() => void read(), resourceInterval);
        };
        void read();
        return () => { live = false; if (timer !== undefined) this.transport.cancelLater(timer); };
    }
    async pluginEnable(plugin: PluginStatus): Promise<void> {
        if (plugin.component_kind === "client")
            throw new OwnWording(words("runtime.clientManual"));
        if (this.state.releasePending || this.state.pluginPending[plugin.plugin_id])
            throw new OwnWording(words("runtime.actionInProgress"));
        this.patch({ pluginPending: { ...this.state.pluginPending, [plugin.plugin_id]: "enable" } });
        try {
            await this.transport.fetchJSON(`/api/v1/plugins/${encodeURIComponent(plugin.plugin_id)}/enablement`, { method: "PUT", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ expected_revision: plugin.enablement_revision ?? 0 }) });
            await this.refresh();
        }
        finally {
            this.clearPluginPending(plugin.plugin_id, "enable");
        }
    }
    async pluginAction(pluginID: string, action: "disable" | "stop" | "restart"): Promise<void> {
        if (this.state.plugins.find((plugin) => plugin.plugin_id === pluginID)?.component_kind === "client")
            throw new OwnWording(words("runtime.clientNoActions"));
        if (this.state.releasePending || this.state.pluginPending[pluginID])
            throw new OwnWording(words("runtime.actionInProgress"));
        this.patch({ pluginPending: { ...this.state.pluginPending, [pluginID]: action } });
        try {
            await this.transport.fetchJSON(`/api/v1/plugins/${encodeURIComponent(pluginID)}:${action}`, { method: "POST" });
            await this.refresh();
        }
        finally {
            this.clearPluginPending(pluginID, action);
        }
    }
    private clearPluginPending(id: string, expected: string) { if (this.state.pluginPending[id] !== expected)
        return; const pluginPending = { ...this.state.pluginPending }; delete pluginPending[id]; this.patch({ pluginPending }); }
    private poll(generation: number) { if (!this.state.open || this.stopped || generation !== this.generation)
        return; this.timer = this.transport.later(() => { this.timer = undefined; void this.refresh().finally(() => this.poll(generation)); }, 30000); }
    private patch(patch: Partial<RuntimeView>) { this.state = { ...this.state, ...patch }; for (const listener of this.listeners)
        listener(this.state); }
}
