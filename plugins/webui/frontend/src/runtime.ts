import type { PluginStatus } from "./types";
import { HTTPError, TransportResponseLostError, type RoomTransport } from "./transport";
import { failureText, OwnWording } from "./failure";
export interface StorageDiagnostics {
    attachments_bytes: number;
    attachments_warn_bytes: number;
}
export interface PluginRelease { plugin_id: string; newest_version: string; versions: string[] }
export interface PluginReleases { releases_state: "available" | "none" | "unreachable"; accepts_releases: boolean; plugins: PluginRelease[] }
interface ReleaseChange { path: string; body: string; pluginID: string; label: "Installing" | "Updating" | "Removing" }
export const lostPluginAnswer = "This change may have finished. Check the version shown before trying again.";
export interface RuntimeView {
    clientNotes?: Record<string, string>;
    releases?: PluginReleases;
    releasesLoading?: boolean;
    releasePending?: ReleaseChange;
    releaseRetry?: ReleaseChange;
    changeError?: string;
    open: boolean;
    loading: boolean;
    loaded: boolean;
    error?: string;
    storage?: StorageDiagnostics;
    storageError?: string;
    plugins: PluginStatus[];
    pluginPending: Record<string, string>;
}
/** Plugin administration only. Worker control belongs to WorkerCommands. */
export class RuntimeController {
    private state: RuntimeView = { open: false, loading: false, loaded: false, plugins: [], pluginPending: {} };
    private listeners = new Set<(state: RuntimeView) => void>();
    private generation = 0;
    private request = 0;
    private releaseRequest = 0;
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
            if (storage) this.storageHolders--;
            if (--this.holders === 0) this.close();
        };
    }
    dismissChangeError() { this.patch({changeError: undefined}); }
    async refreshReleases() {
        if (!this.state.open || this.stopped) return;
        const generation = this.generation, request = ++this.releaseRequest;
        this.patch({releases: undefined, releasesLoading: true});
        let releases: PluginReleases;
        try { releases = await this.transport.fetchJSON<PluginReleases>("/api/v1/plugin-releases"); }
        catch { releases = {releases_state: "unreachable", accepts_releases: false, plugins: []}; }
        if (generation === this.generation && request === this.releaseRequest && !this.stopped)
            this.patch({releases, releasesLoading: false});
    }
    async installRelease(pluginID: string, version: string) {
        return this.releaseChange({path: "/api/v1/plugin-releases:install", body: JSON.stringify({plugin_id: pluginID, version, idempotency_key: crypto.randomUUID()}), pluginID,
            label: this.state.plugins.some(p => p.plugin_id === pluginID) ? "Updating" : "Installing"});
    }
    async removePlugin(plugin: PluginStatus) {
        return this.releaseChange({path: `/api/v1/plugins/${encodeURIComponent(plugin.plugin_id)}:remove`, body: JSON.stringify({idempotency_key: crypto.randomUUID()}), pluginID: plugin.plugin_id, label: "Removing"});
    }
    async retryReleaseChange() { if (this.state.releaseRetry) await this.releaseChange(this.state.releaseRetry); }
    private async releaseChange(change: ReleaseChange) {
        if (this.state.releasePending || Object.keys(this.state.pluginPending).length) return;
        this.patch({releasePending: change, releaseRetry: undefined, changeError: undefined});
        let error: string | undefined, retry: ReleaseChange | undefined;
        try {
            const result = await this.transport.fetchJSON<{outcome?: string; start_failure?: string}>(change.path, {method: "POST", headers: {"Content-Type": "application/json"}, body: change.body});
            if (result.outcome === "start_failed") error = `Installed, but it didn't start: ${result.start_failure}`;
            const note = result.outcome === "updated_restart_in_terminal" ? "Update installed. Stop teamup webui in its terminal, start it again, then reload this page."
                : result.outcome === "installed_run_in_terminal" ? "Installed. Start it with teamup webui in a terminal." : undefined;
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
            if (typeof body?.message === "string" && (!lost || declared)) error = body.message;
            else if (lost) { error = lostPluginAnswer; retry = change; }
            else error = failureText(cause);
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
        this.patch({ loading: true, error: undefined, storageError: undefined });
        const [plugins, storage] = await Promise.allSettled([
            this.transport.fetchJSON<{plugins: PluginStatus[]}>("/api/v1/plugins"),
            readStorage ? this.readStorage() : Promise.resolve(undefined)
        ]);
        if (generation !== this.generation || request !== this.request || this.stopped) return;
        const next: Partial<RuntimeView> = {loading: false};
        if (plugins.status === "fulfilled") {
            next.plugins = plugins.value.plugins;
            next.loaded = true;
        } else next.error = failureText(plugins.reason);
        if (readStorage && this.storageHolders > 0) {
            if (storage.status === "fulfilled") next.storage = storage.value;
            else { next.storage = undefined; next.storageError = failureText(storage.reason); }
        }
        this.patch(next);
    }
    private async readStorage(): Promise<StorageDiagnostics> {
        const value = await this.transport.fetchJSON<StorageDiagnostics>("/api/v1/diagnostics/storage");
        if (!value || !Number.isInteger(value.attachments_bytes) || value.attachments_bytes < 0 ||
            !Number.isSafeInteger(value.attachments_warn_bytes) || value.attachments_warn_bytes < 1048576) {
            throw new Error("The room returned invalid storage diagnostics.");
        }
        return value;
    }
    async pluginEnable(plugin: PluginStatus): Promise<void> {
        if (plugin.component_kind === "client")
            throw new OwnWording("Client plugins are registered and launched manually; project enablement does not apply.");
        if (this.state.releasePending || this.state.pluginPending[plugin.plugin_id])
            throw new OwnWording("Another plugin action is in progress.");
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
            throw new OwnWording("Client plugins have no managed runtime actions.");
        if (this.state.releasePending || this.state.pluginPending[pluginID])
            throw new OwnWording("Another plugin action is in progress.");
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
