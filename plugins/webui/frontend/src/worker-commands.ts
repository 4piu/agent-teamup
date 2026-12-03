import type { AddExistingWorkerArgs, CreateWorkerArgs, OpenCommand, WorkerCommand, WorkerHost, WorkerKind } from "./types";
import type { RoomTransport } from "./transport";
import { failureShown } from "./failure";
import type { Text } from "./words";
export interface WorkerView {
    hosts: WorkerHost[];
    hostsLoaded: boolean;
    hostsError?: Text;
    error?: Text;
    commands: Record<string, WorkerCommand>;
    latest: Record<string, string>;
    openCommands: OpenCommand[];
    results: Record<string, {command: WorkerCommand; expiresAt: number}>;
    commandHints: Record<string, number>;
}
export interface CommandHistoryPage {items: WorkerCommand[]; has_more: boolean}
type Reading = {
    dirty: boolean;
    promise?: Promise<void>;
};
/** The P6 room-command owner. Reads follow hints and explicit actions; there is no worker polling loop. */
export class WorkerCommands {
    private view: WorkerView = { hosts: [], hostsLoaded: false, commands: {}, latest: {}, openCommands: [], results: {}, commandHints: {} };
    private listeners = new Set<() => void>();
    private generation = 0;
    private stopped = false;
    private reads = new Map<string, Reading>();
    private serial = 0;
    private versions = new Map<string, number>();
    private latestVersions = new Map<string, number>();
    private resultHints = new Set<string>();
    private held = new Map<string, {
        member: string;
        count: number;
    }>();
    constructor(private readonly transport: RoomTransport,
        private readonly readFailed: (key: string, error: unknown, retry: () => Promise<void>) => void = () => {},
        private readonly readSucceeded: (key: string) => void = () => {},
        readonly now: () => number = Date.now) { }
    current = () => this.view;
    subscribe = (listener: () => void) => { this.listeners.add(listener); return () => { this.listeners.delete(listener); }; };
    stop() { this.stopped = true; ++this.generation; this.reads.clear(); this.resultHints.clear(); }
    history(member: string, before?: string): Promise<CommandHistoryPage> {
        return this.transport.fetchJSON<CommandHistoryPage>(`/api/v1/workers/${encodeURIComponent(member)}/commands?limit=20${before ? `&before=${encodeURIComponent(before)}` : ""}`);
    }
    async create(kind: "create", args: CreateWorkerArgs, key: string): Promise<{
        member_id: string;
        command: WorkerCommand;
    }>;
    async create(kind: "add_existing", args: AddExistingWorkerArgs, key: string): Promise<{
        member_id: string;
        command: WorkerCommand;
    }>;
    async create(kind: "create" | "add_existing", args: CreateWorkerArgs | AddExistingWorkerArgs, key: string) {
        const generation = this.generation, version = ++this.serial;
        const result = await this.transport.fetchJSON<{
            member_id: string;
            command: WorkerCommand;
        }>("/api/v1/workers", this.body(kind, args, key));
        if (this.currentGeneration(generation))
            this.accept(result.command, true, version);
        return result;
    }
    async submit(member: string, kind: WorkerKind, args: Record<string, unknown>, key: string): Promise<WorkerCommand> {
        const generation = this.generation, version = ++this.serial;
        const command = await this.transport.fetchJSON<WorkerCommand>(`/api/v1/workers/${encodeURIComponent(member)}/commands`, this.body(kind, args, key));
        if (this.currentGeneration(generation))
            this.accept(command, true, version);
        return command;
    }
    refreshOpen(): Promise<void> {
        return this.read("open", async generation => {
            const items: OpenCommand[] = [], cursors = new Set<string>();
            let before: string | undefined;
            while (this.currentGeneration(generation)) {
                const page = await this.transport.fetchJSON<{items: OpenCommand[]; has_more: boolean}>(`/api/v1/workers/open-commands${before ? `?before=${encodeURIComponent(before)}` : ""}`);
                if (!this.currentGeneration(generation)) return;
                items.push(...page.items);
                if (!page.has_more) { this.publish({openCommands: items}); return; }
                before = page.items.at(-1)?.command.command_id;
                if (!before || cursors.has(before)) throw new Error("The room returned an invalid open-command cursor.");
                cursors.add(before);
            }
        });
    }
    refreshHosts(): Promise<void> {
        return this.read("hosts", async (generation) => {
            const result = await this.transport.fetchJSON<{
                hosts: WorkerHost[];
            }>("/api/v1/hosts");
            if (this.currentGeneration(generation))
                this.publish({ hosts: result.hosts, hostsLoaded: true, hostsError: undefined });
        });
    }
    /**
     * Asks the room to have the host read its conversation lists now; true only for an answer of 204 within 15 s (SCALEHOST R-9).
     * The 15 s bound covers the whole request, including any wait for the browser session, not only the fetch.
     */
    async requestCandidates(host: string): Promise<boolean> {
        const abort = new AbortController();
        let timer: unknown;
        const deadline = new Promise<boolean>((resolve) => {
            timer = this.transport.later(() => { abort.abort(); resolve(false); }, 15_000);
        });
        // A 204 reaches here as undefined; any other successful answer carries a body and is stale.
        const request = this.transport.fetchJSON<void>(`/api/v1/hosts/${encodeURIComponent(host)}/candidates:refresh`, {method: "POST", signal: abort.signal})
            .then((result) => result === undefined, () => false);
        try {
            return await Promise.race([request, deadline]);
        }
        finally {
            this.transport.cancelLater(timer as number);
        }
    }
    refreshLatest(member: string): Promise<void> {
        return this.read(`latest:${member}`, async (generation) => {
            const version = ++this.serial;
            const hinted = this.resultHints.delete(member);
            const previous = this.view.commands[this.view.latest[member]];
            const result = await this.transport.fetchJSON<{
                items: WorkerCommand[];
                has_more: boolean;
            }>(`/api/v1/workers/${encodeURIComponent(member)}/commands?limit=1`);
            const command = result.items[0];
            if (this.currentGeneration(generation) && command) {
                const accepted = version >= (this.versions.get(command.command_id) ?? 0) && version >= (this.latestVersions.get(member) ?? 0);
                if (accepted && hinted && ["refused", "failed", "unknown"].includes(command.state) && (previous?.command_id !== command.command_id || previous.state === "pending"))
                    this.publish({results: {...this.view.results, [member]: {command, expiresAt: this.now() + 10_000}}});
                this.accept(command, true, version);
            }
        });
    }
    refreshExact(member: string, id: string): Promise<void> {
        return this.read(`command:${id}`, async (generation) => {
            const version = ++this.serial;
            const command = await this.transport.fetchJSON<WorkerCommand>(`/api/v1/workers/${encodeURIComponent(member)}/commands/${encodeURIComponent(id)}`);
            if (this.currentGeneration(generation))
                this.accept(command, false, version);
        });
    }
    commandEvent(member: string, id: string) {
        this.resultHints.add(member);
        this.publish({commandHints: {...this.view.commandHints, [member]: (this.view.commandHints[member] ?? 0) + 1}});
        void this.refreshOpen();
        void this.refreshLatest(member);
        if (this.held.has(id))
            void this.refreshExact(member, id);
    }
    watch(member: string, id: string): () => void {
        const held = this.held.get(id);
        this.held.set(id, { member, count: (held?.count ?? 0) + 1 });
        // A hint can precede the admission response: read once after the dialog registers its ID.
        void this.refreshExact(member, id);
        let released = false;
        return () => { if (released)
            return; released = true; const held = this.held.get(id); if (held && held.count > 1)
            held.count--;
        else
            this.held.delete(id); this.prune(); };
    }
    refreshWatched() { for (const [id, { member }] of this.held)
        void this.refreshExact(member, id); }
    reconcileMembers(ids: Set<string>) {
        const retain = <T,>(items: Record<string, T>) => Object.fromEntries(Object.entries(items).filter(([member]) => ids.has(member)));
        for (const member of this.resultHints) if (!ids.has(member)) this.resultHints.delete(member);
        this.publish({latest: retain(this.view.latest), results: retain(this.view.results), commandHints: retain(this.view.commandHints)});
        this.prune();
    }
    private body(kind: string, args: unknown, key: string) { return { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ kind, args, idempotency_key: key }) }; }
    private currentGeneration(generation: number) { return !this.stopped && generation === this.generation; }
    private accept(command: WorkerCommand, latest: boolean, version: number) {
        if (version < (this.versions.get(command.command_id) ?? 0))
            return;
        this.versions.set(command.command_id, version);
        latest = latest && version >= (this.latestVersions.get(command.member_id) ?? 0);
        if (latest)
            this.latestVersions.set(command.member_id, version);
        this.publish({ commands: { ...this.view.commands, [command.command_id]: command }, ...(latest ? { latest: { ...this.view.latest, [command.member_id]: command.command_id } } : {}) });
        this.prune();
    }
    private prune() { const keep = new Set([...Object.values(this.view.latest), ...this.held.keys()]); const commands = Object.fromEntries(Object.entries(this.view.commands).filter(([id]) => keep.has(id))); for (const id of this.versions.keys())
        if (!keep.has(id))
            this.versions.delete(id); for (const member of this.latestVersions.keys())
        if (!this.view.latest[member])
            this.latestVersions.delete(member); this.publish({ commands }); }
    private read(key: string, operation: (generation: number) => Promise<void>): Promise<void> {
        if (this.stopped)
            return Promise.resolve();
        const held = this.reads.get(key);
        if (held?.promise) {
            held.dirty = true;
            return held.promise;
        }
        const generation = this.generation, reading: Reading = { dirty: false };
        this.reads.set(key, reading);
        reading.promise = (async () => {
            do {
                reading.dirty = false;
                try {
                    await operation(generation);
                    if (this.currentGeneration(generation)) {
                        this.publish({ error: undefined });
                        this.readSucceeded(`worker:${key}`);
                    }
                }
                catch (error) {
                    if (this.currentGeneration(generation)) {
                        this.publish({ error: failureShown(error), ...(key === "hosts" ? { hostsError: failureShown(error) } : {}) });
                        this.readFailed(`worker:${key}`, error, () => this.read(key, operation));
                    }
                }
            } while (reading.dirty && this.currentGeneration(generation));
        })().finally(() => { if (this.reads.get(key) === reading)
            this.reads.delete(key); });
        return reading.promise;
    }
    private publish(patch: Partial<WorkerView>) { this.view = { ...this.view, ...patch }; for (const listener of this.listeners)
        listener(); }
}
