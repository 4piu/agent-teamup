import {launcherJSON, type Fetcher, type ProjectEntry} from "./browser-entry";
import {HTTPError, reconnectDelay, type EventSourceLike, type BrowserSession} from "./transport";
import {t} from "./i18n";
import {isKey, say, words, type Text} from "./words";
export type AccessState = "activating" | "ready" | "network" | "denied";
export function authDenied(error: unknown): boolean {
  if (!(error instanceof HTTPError) || error.status !== 401) return false;
  return ["unauthenticated", "expired", "activation_required"].includes((error.document as {error?: {code?: string}})?.error?.code ?? "");
}
/** The room answered this tab's request 401 `replaced`: a newer load of the same tab took over (R-38). */
export function tabReplaced(error: unknown): boolean {
  return error instanceof HTTPError && error.status === 401 && (error.document as {error?: {code?: string}} | null | undefined)?.error?.code === "replaced";
}
/** The refusal the session makes locally once replaced: the room answers 401 `replaced` and this mimics only its code. The page shows its own catalog sentence (`app.replaced`); this body's text is never shown, so it carries none. */
function replacedRefusal(): HTTPError {
  return new HTTPError(401, {error: {code: "replaced"}});
}
/** One activation attempt is abandoned after this long and counts as a network failure. */
export const activationTimeoutMs = 10_000;
/** After one failed attempt a single silent retry follows this long later; only a second failure shows the overlay. */
export const activationRetryDelayMs = 1_000;
export const unreachableMessage = () => words("browserSession.unreachable");
const selfRevokedMessage = () => words("browserSession.revoked");
const invalidActivation = () => t("browserSession.invalidActivation");
// Decision: a gate outside React owns activation, not component effects, and it is never left "activating" for ever.
// Serves: visible-return activation finishes before Seen writes/uploads, and a trusted browser goes straight to the app.
// Evidence: the old gate dropped an answer or failure that arrived while the tab was hidden (case A to C) and had no bound on
// a POST that never answers (case D), so the "Connecting…" overlay could stay until a reload. Alternative: activating in App
// races the independent visibility effects. Cost: one generation and shared promise per episode, and an answer can be applied
// while the tab is hidden (activation is idempotent on the server, which only records the time).
// An episode is one run of attempts: the first, then at most one silent retry 1 s later, ending ready, network or denied.
export class BrowserAccess implements BrowserSession {
  readonly tabID: string;
  storageUnavailable = false;
  readonly loadID = randomBrowserID();
  csrfToken = "";
  state: AccessState = "activating";
  error: Text = "";
  private generation = 0;
  private visible: boolean;
  private gate: Promise<void> = Promise.resolve();
  private settle: () => void = () => {};
  private retried = false;
  private retryTimer?: ReturnType<typeof setTimeout>;
  private attemptTimer?: ReturnType<typeof setTimeout>;
  private abort?: AbortController;
  private stopped = false;
  /** R-38: a newer load of this tab took over. Terminal: no renewal, no activation and no room request follows. */
  private replaced = false;
  private readonly replacedListeners = new Set<() => void>();
  onReplaced = (listener: () => void): void => {if (this.replaced) listener(); else this.replacedListeners.add(listener);};
  /** The generation a refused room request last started; a refusal inside it denies (AT-122 A2), so recovery cannot loop. */
  private recovered = 0;
  private readonly listeners = new Set<() => void>();
  private readonly streams = new Set<EventSourceLike>();
  private checking?: {generation: number; task: Promise<void>};
  private leaseTimer?: ReturnType<typeof setTimeout>;
  private leaseCadence = 30_000;
  private leaseEstablished = false;
  private leaseRetry = 0;
  private readonly pageShow = () => {if (!this.stopped && !this.replaced && this.state === "ready") this.scheduleLease(0);};
  constructor(readonly entry: ProjectEntry, readonly path: string, private readonly fetcher: Fetcher, visible = true) {
    const key=tabStorageKey(entry.projectID);
    let stored: string | null = null;
    try {stored = sessionStorage.getItem(key);} catch {this.storageUnavailable = true;}
    if (stored!==null && !/^[0-9a-f]{32}$/.test(stored)) stored=null;
    this.tabID=stored??randomBrowserID();
    if(stored===null && !this.storageUnavailable) {try {sessionStorage.setItem(key,this.tabID);} catch {this.storageUnavailable = true;}}
    this.visible = visible;if (typeof window !== "undefined") window.addEventListener("pageshow", this.pageShow);}
  forgetTabID(): void {try {sessionStorage.removeItem(tabStorageKey(this.entry.projectID));} catch {this.storageUnavailable = true;}}
  subscribe = (listener: () => void) => {this.listeners.add(listener); return () => {this.listeners.delete(listener);};};
  private publish() {for (const listener of this.listeners) listener();}
  async start(): Promise<void> {if (this.generation === 0) this.episode(); await this.wait();}
  /**
   * Hiding changes nothing: an attempt in flight finishes and its answer is applied. A return to visible while ready or in
   * network starts one silent episode; while an episode is running (an attempt in flight, or its 1 s pause) the return
   * coalesces into it. "network" is stable: only a return or Try again starts a new episode.
   */
  visibility(visible: boolean): void {
    if (this.visible === visible || this.stopped) return;
    this.visible = visible;
    if (visible && (this.state === "ready" || this.state === "network")) this.episode();
  }
  retry(): void {if (!this.stopped && this.state === "network") this.episode();}
  private clearRetry(): void {if (this.retryTimer !== undefined) {clearTimeout(this.retryTimer); this.retryTimer = undefined;}}
  /** Ends the episode's machinery at once: the attempt's abort and 10 s timer and the 1 s pause (dispose and deny, before anything settles). */
  private cancelAttempt(): void {
    this.clearRetry();
    if (this.attemptTimer !== undefined) {clearTimeout(this.attemptTimer); this.attemptTimer = undefined;}
    this.abort?.abort();
  }
  private episode(): void {
    this.generation++;
    this.state = "activating"; this.error = ""; this.retried = false;
    this.gate = new Promise<void>(resolve => {this.settle = resolve;});
    this.attempt();
    this.publish();
  }
  private attempt(): void {
    const generation = this.generation;
    const controller = new AbortController();
    this.abort = controller;
    const timeout = setTimeout(() => controller.abort(), activationTimeoutMs);
    this.attemptTimer = timeout;
    void (async () => {
      try {
        const response = await launcherJSON<{project_id: string; client_id: string; csrf_token: string}>(this.fetcher, `${this.path}browser-session:activate`, {method: "POST", headers: {"Content-Type": "application/json"}, body: "{}", signal: controller.signal});
        if (generation !== this.generation || this.stopped) return;
        if (!response || response.project_id !== this.entry.projectID || typeof response.client_id !== "string" || !/^wcl_[0-9a-f]{32}$/.test(response.client_id) || typeof response.csrf_token !== "string" || !response.csrf_token) {this.fail(false); return;}
        this.csrfToken = response.csrf_token; this.state = "ready"; this.settle(); this.publish(); this.scheduleLease(0);
      } catch (error) {
        if (generation !== this.generation || this.stopped) return;
        if (authDenied(error)) this.deny(error); else this.fail(true);
      } finally {
        clearTimeout(timeout);
        if (this.attemptTimer === timeout) this.attemptTimer = undefined;
      }
    })();
  }
  /** A failed attempt: one silent retry for a transient failure, then the overlay. A malformed answer is not transient. */
  private fail(transient: boolean): void {
    if (transient && !this.retried) {
      this.retried = true;
      this.retryTimer = setTimeout(() => {this.retryTimer = undefined; this.attempt();}, activationRetryDelayMs);
      return;
    }
    this.state = "network"; this.error = unreachableMessage(); this.settle(); this.publish();
  }
  async wait(): Promise<(error: unknown) => void> {
    for (;;) {
      if (this.replaced) throw replacedRefusal();
      if (this.stopped) throw new Error(t("browserSession.openAddress"));
      const gate = this.gate, generation = this.generation;
      await gate;
      if (generation !== this.generation || gate !== this.gate) continue;
      if (this.state !== "ready") throw new Error(say(this.error) || t("browserSession.pending"));
      // Bind refusal to this exact ready gate, before resolving its waiter.
      // Serves: old fetch/XHR denials cannot retire a newer activation.
      // Evidence: held401 ordering repro. Alternative: capture after await races.
      // Cost: one closure per request; no new wire state or replay.
      return error => {if (!this.stopped && generation === this.generation && gate === this.gate) this.refused(error);};
    }
  }
  /**
   * A 401 with an auth code on a room request, a stream or the lease means the launcher lost this tab's activation (it restarted
   * and forgot it), not that trust ended: the trust cookie is still valid. So it starts one silent activation episode, and only
   * a refused activation POST denies (AT-122 A2). If the episode succeeds and the next request in that same generation is
   * refused again, that one denies, so there is no loop.
   */
  refused(error: unknown): void {
    if (tabReplaced(error)) {this.replace(); return;}
    if (this.stopped || !authDenied(error)) return;
    if (this.generation === this.recovered) {this.deny(error); return;}
    this.episode();
    this.recovered = this.generation;
  }
  /**
   * R-38: a 401 `replaced` on a guarded request or on the lease ends this tab's use of the room. It is not a denial (the browser
   * is still trusted), so the state stays; every timer and stream stops and every later request is refused here with the same
   * answer, which the room's guarded transport turns into the "replaced" notice. Reload starts a new tab ID.
   */
  private replace(): void {
    if (this.replaced || this.stopped) return;
    this.replaced = true; this.generation++; this.cancelAttempt(); this.settle();
    if (this.leaseTimer !== undefined) {clearTimeout(this.leaseTimer); this.leaseTimer = undefined;}
    if (typeof window !== "undefined") window.removeEventListener("pageshow", this.pageShow);
    for (const stream of this.streams) stream.close();
    this.streams.clear();
    const listeners = [...this.replacedListeners]; this.replacedListeners.clear();
    for (const listener of listeners) listener();
  }
  dispose(): void {
    if (this.stopped) return;
    this.stopped = true;this.generation++;this.cancelAttempt();this.settle();if (this.leaseTimer !== undefined) clearTimeout(this.leaseTimer);if (typeof window !== "undefined") window.removeEventListener("pageshow", this.pageShow);
    for (const stream of this.streams) stream.close();this.streams.clear();
  }
  deny(error?: unknown): void {
    if (this.stopped) {
      // A confirmed self-revoke receipt can arrive after its cancelled stream
      // has already denied access. Keep that receipt's wording without reopening
      // the gate or running shutdown again. Failed/uncertain writes never call it.
      if (this.state === "denied" && error === undefined && !isKey(this.error, "browserSession.revoked")) {
        this.error = selfRevokedMessage(); this.publish();
      }
      return;
    }
    this.stopped = true; this.generation++; this.state = "denied"; this.cancelAttempt(); this.settle();if (this.leaseTimer !== undefined) clearTimeout(this.leaseTimer);if (typeof window !== "undefined") window.removeEventListener("pageshow", this.pageShow);
    if (error !== undefined) console.warn("Teamup browser access denied", error);
    const code = error instanceof HTTPError ? (error.document as {error?: {code?: string}})?.error?.code : undefined;
    this.error = error === undefined ? selfRevokedMessage()
      : code === "unauthenticated" ? words("browserSession.notTrusted")
      : code === "expired" ? words("browserSession.expired")
      : code === "activation_required" ? words("browserSession.activationRequired")
      : words("browserSession.pairAgain");
    for (const stream of this.streams) stream.close(); this.streams.clear(); this.publish();
  }
  track(stream: EventSourceLike): () => void {if (this.stopped || this.replaced) {stream.close();return () => {};}this.streams.add(stream);return () => {this.streams.delete(stream);};}
  private scheduleLease(milliseconds: number): void {
    if (this.stopped || this.replaced) return;
    if (this.leaseTimer !== undefined) clearTimeout(this.leaseTimer);
    this.leaseTimer = setTimeout(() => {this.leaseTimer = undefined;void this.renewLease();}, milliseconds);
  }
  private async renewLease(): Promise<void> {
    if (this.stopped || this.replaced || this.state === "denied") return;
    let next = this.leaseCadence;
    const generation = this.generation;
    try {
      const response = await launcherJSON<{renew_after_ms: number}>(this.fetcher, `${this.path}browser-session:alive`, {
        method: "POST", headers: {"Content-Type": "application/json", "X-Teamup-CSRF": this.csrfToken}, body: JSON.stringify({tab: this.tabID, load: this.loadID})
      });
      if (!Number.isFinite(response?.renew_after_ms) || response.renew_after_ms <= 0) throw new Error(t("browserSession.renewalInvalid"));
      this.leaseCadence = response.renew_after_ms;this.leaseEstablished = true;this.leaseRetry = 0;next = this.leaseCadence;
    } catch (error) {
      if (tabReplaced(error)) {this.replace();return;}
      if (authDenied(error)) {if (generation === this.generation) this.refused(error);return;}
      next = this.leaseEstablished ? this.leaseCadence : reconnectDelay(this.leaseRetry++);
    }
    this.scheduleLease(next);
  }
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

export function tabStorageKey(projectID: string): string {return `teamup:browser-tab:${projectID}`;}
function randomBrowserID(): string {return Array.from(crypto.getRandomValues(new Uint8Array(16)),value=>value.toString(16).padStart(2,"0")).join("");}
