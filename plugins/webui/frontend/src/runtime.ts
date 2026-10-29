import type { PluginStatus } from "./types";
import type { RoomTransport } from "./transport";
import { failureText, OwnWording } from "./failure";
export interface RuntimeView {
    open: boolean;
    loading: boolean;
    loaded: boolean;
    error?: string;
    plugins: PluginStatus[];
    pluginPending: Record<string, string>;
}
/** Plugin administration only. Worker control belongs to WorkerCommands. */
export class RuntimeController {
    private state: RuntimeView = { open: false, loading: false, loaded: false, plugins: [], pluginPending: {} };
    private listeners = new Set<(state: RuntimeView) => void>();
    private generation = 0;
    private request = 0;
    private holders = 0;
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
    retain() { if (this.holders++ === 0)
        void this.open(); let released = false; return () => { if (released)
        return; released = true; if (--this.holders === 0)
        this.close(); }; }
    async refresh() {
        if (!this.state.open || this.stopped)
            return;
        const generation = this.generation, request = ++this.request;
        this.patch({ loading: true, error: undefined });
        try {
            const result = await this.transport.fetchJSON<{
                plugins: PluginStatus[];
            }>("/api/v1/plugins");
            if (generation === this.generation && request === this.request && !this.stopped)
                this.patch({ plugins: result.plugins, loading: false, loaded: true });
        }
        catch (error) {
            if (generation === this.generation && request === this.request && !this.stopped)
                this.patch({ loading: false, error: failureText(error) });
        }
    }
    async pluginEnable(plugin: PluginStatus): Promise<void> {
        if (plugin.component_kind === "client")
            throw new OwnWording("Client plugins are registered and launched manually; project enablement does not apply.");
        if (this.state.pluginPending[plugin.plugin_id])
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
        if (this.state.pluginPending[pluginID])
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
