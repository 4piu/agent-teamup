import {launcherJSON, type Fetcher, type ProjectEntry} from "./browser-entry";
import {HTTPError, type EventSourceLike, type BrowserSession} from "./transport";
export type AccessState = "activating" | "ready" | "network" | "denied";
export function authDenied(error: unknown): boolean {
  if (!(error instanceof HTTPError) || error.status !== 401) return false;
  return ["unauthenticated", "expired", "activation_required"].includes((error.document as {error?: {code?: string}})?.error?.code ?? "");
}
// Decision: a gate outside React owns activation, not component effects.
// Serves: return-to-visible checks precede acknowledgments/uploads (contract5).
// Evidence: App has independent visibility effects. Alternative: activating in
// App races them. Cost: one generation and shared promise per visible return.
export class BrowserAccess implements BrowserSession {
  csrfToken = "";
  state: AccessState = "activating";
  error = "";
  private generation = 0;
  private visible: boolean;
  private gate: Promise<void> = Promise.resolve();
  private stopped = false;
  private readonly listeners = new Set<() => void>();
  private readonly streams = new Set<EventSourceLike>();
  private checking?: {generation: number; task: Promise<void>};
  constructor(readonly entry: ProjectEntry, readonly path: string, private readonly fetcher: Fetcher, visible = true) {this.visible = visible;}
  subscribe = (listener: () => void) => {this.listeners.add(listener); return () => {this.listeners.delete(listener);};};
  private publish() {for (const listener of this.listeners) listener();}
  async start(): Promise<void> {if (this.generation === 0) this.activate(); await this.wait();}
  visibility(visible: boolean): void {
    if (this.visible === visible || this.stopped) return;
    this.visible = visible;
    if (!visible) {this.generation++; return;}
    this.activate();
  }
  retry(): void {if (!this.stopped && this.state === "network" && this.visible) this.activate();}
  private activate(): void {
    const generation = ++this.generation;
    this.state = "activating"; this.error = "";
    const task = (async () => {
      try {
        const response = await launcherJSON<{project_id: string; client_id: string; csrf_token: string}>(this.fetcher, `${this.path}browser-session:activate`, {method: "POST", headers: {"Content-Type": "application/json"}, body: "{}"});
        if (generation !== this.generation || this.stopped || (!this.visible && generation !== 1)) return;
        if (!response || response.project_id !== this.entry.projectID || typeof response.client_id !== "string" || !/^wcl_[0-9a-f]{32}$/.test(response.client_id) || typeof response.csrf_token !== "string" || !response.csrf_token) throw new Error("The browser activation response is invalid.");
        this.csrfToken = response.csrf_token; this.state = "ready"; this.publish();
      } catch (error) {
        if (generation !== this.generation || this.stopped) return;
        if (authDenied(error)) this.deny(error);
        else {this.state = "network"; this.error = "Could not connect. Try again."; this.publish();}
        throw error;
      }
    })();
    this.gate = task; void task.catch(() => {}); this.publish();
  }
  async wait(): Promise<(error: unknown) => void> {
    for (;;) {
      if (this.stopped) throw new Error("Open the project address to pair this browser again.");
      const gate = this.gate, generation = this.generation;
      await gate;
      if (generation !== this.generation || gate !== this.gate) continue;
      if (this.state !== "ready") throw new Error(this.error || "Browser activation is pending.");
      // Bind refusal to this exact ready gate, before resolving its waiter.
      // Serves: old fetch/XHR denials cannot retire a newer activation.
      // Evidence: held401 ordering repro. Alternative: capture after await races.
      // Cost: one closure per request; no new wire state or replay.
      return error => {if (!this.stopped && generation === this.generation && gate === this.gate) this.refused(error);};
    }
  }
  refused(error: unknown): void {if (authDenied(error)) this.deny(error);}
  dispose(): void {
    if (this.stopped) return;
    this.stopped = true;this.generation++;
    for (const stream of this.streams) stream.close();this.streams.clear();
  }
  deny(error?: unknown): void {
    if (this.stopped) return;
    this.stopped = true; this.generation++; this.state = "denied";
    this.error = error instanceof HTTPError ? (error.document as {error?: {message?: string}})?.error?.message ?? "Pair this browser again from the project address." : "This browser is no longer trusted. Pair it again.";
    for (const stream of this.streams) stream.close(); this.streams.clear(); this.publish();
  }
  track(stream: EventSourceLike): () => void {if (this.stopped) {stream.close();return () => {};}this.streams.add(stream);return () => {this.streams.delete(stream);};}
  // A passive browser-session probe always says activation_required:true.
  // Only an activated-only launcher answer can diagnose lost run activation.
  checkStream(): Promise<void> {
    if (this.checking?.generation === this.generation) return this.checking.task;
    // Decision: each passive check belongs to the ready generation it probes.
    // Serves: visible-return activation cannot be retired by an older reply.
    // Evidence: held old401 after newer activation. Alternative: global singleflight
    // blocks fresh checks. Cost: generation plus identity on the existing task.
    const check = {generation: this.generation, task: undefined as unknown as Promise<void>};
    const task = (async () => {
      try {
        await this.wait();
        if (this.stopped || this.state !== "ready" || this.checking !== check) return;
        check.generation = this.generation;
        await launcherJSON(this.fetcher, `${this.path}pairing-code`);
      } catch (error) {
        if (this.checking === check && check.generation === this.generation && !this.stopped) this.refused(error);
      }
    })();
    check.task = task;this.checking = check;
    void task.finally(() => {if (this.checking === check) this.checking = undefined;});return task;
  }
}
