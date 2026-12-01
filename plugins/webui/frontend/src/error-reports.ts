// AT-400/AT-404: opt-in error reports. The page decides only when reporting runs (ER-1), what it captures beyond the SDK's own handlers (ER-2.2)
// and how much it sends (ER-4). What a report contains is the Sentry SDK's own, unchanged by the page (ER-3); the SDK itself is in sentry-port.ts.

/** A Sentry DSN the launcher may forward to: https, a public key, a host with no port, and one decimal project ID. */
export function validAddress(address: string): boolean {
  return /^https:\/\/[A-Za-z0-9]+@[A-Za-z0-9.-]+\/[0-9]+$/.test(address) && !address.includes("?") && !address.includes("#");
}

/** ER-4: at most `events` events and `spans` spans in any one minute; beyond that the page drops until the minute ends. */
export class VolumeLimit {
  private minute = -1;
  private events = 0;
  private spans = 0;
  constructor(private readonly now: () => number = Date.now, private readonly maxEvents = 30, private readonly maxSpans = 60) {}
  private roll() {
    const minute = Math.floor(this.now() / 60_000);
    if (minute !== this.minute) {this.minute = minute; this.events = 0; this.spans = 0;}
  }
  allowEvents(count: number): boolean { this.roll(); if (this.events + count > this.maxEvents) return false; this.events += count; return true; }
  allowSpans(count: number): boolean { this.roll(); if (this.spans + count > this.maxSpans) return false; this.spans += count; return true; }
}

/** What an envelope costs against ER-4: events and spans, read from its item headers without changing it. */
export function envelopeCost(body: string): {events: number; spans: number} {
  const cost = {events: 0, spans: 0};
  const lines = body.split("\n");
  for (let at = 1; at < lines.length; at += 2) {
    let header: {type?: unknown; item_count?: unknown};
    try { header = JSON.parse(lines[at]) as typeof header; } catch { continue; }
    if (header.type === "event") cost.events += 1;
    else if (header.type === "transaction") cost.spans += 1;
    else if (header.type === "span") cost.spans += typeof header.item_count === "number" ? header.item_count : 1;
  }
  return cost;
}

/** What the page needs of the Sentry SDK. The real one is in sentry-port.ts; a test gives its own. */
export interface SdkOptions {
  dsn: string;
  /** The launcher's `POST /error-reports` URL: the SDK's `tunnel`, which makes it write the DSN into each envelope's header. */
  tunnel: string;
  /** Sends one envelope, unchanged. Resolves to the HTTP status the page was given; a failure is a status of 0. */
  post: (body: string) => Promise<number>;
}
export interface SdkPort {
  /** Starts sending with these options. The SDK itself is started at most once per page load (it can't be torn down); a later start re-enables it. */
  start(options: SdkOptions): void;
  capture(error: unknown): void;
  /** Nothing is sent from this call on; anything queued is dropped. */
  stop(): void;
}
export interface ReportsEnv {
  sdk: SdkPort;
  post: (body: string) => Promise<number>;
  tunnel: () => string;
  console: {error: (...args: unknown[]) => void};
  now?: () => number;
}

/** ER-1: starts and stops reporting as the DSN and the switch change. */
export class ErrorReports {
  private running?: {address: string; restore: () => void};
  constructor(private readonly env: ReportsEnv) {}
  get active(): boolean { return this.running !== undefined; }

  apply(address: string, enabled: boolean): void {
    const wanted = enabled && validAddress(address) ? address : undefined;
    if (this.running && this.running.address === wanted) return;
    if (this.running) this.stop();
    if (wanted) this.start(wanted);
  }

  private start(address: string): void {
    const {env} = this;
    const limit = new VolumeLimit(env.now);
    // ER-2.2: one event per console.error call, the first argument only when it is an Error; otherwise the fixed value `console.error` with the call's stack.
    const original = env.console.error;
    env.console.error = (...args: unknown[]) => {
      try {
        if (args[0] instanceof Error) env.sdk.capture(args[0]);
        else { const fixed = new Error("console.error"); fixed.name = "console.error"; env.sdk.capture(fixed); }
      } catch { /* reporting never changes what the page does (ER-5) */ }
      return original.apply(env.console, args);
    };
    env.sdk.start({dsn: address, tunnel: env.tunnel(), post: async (body) => {
      // ER-4: an envelope over the minute's allowance is dropped whole; nothing in it is rewritten.
      const cost = envelopeCost(body);
      if ((cost.events && !limit.allowEvents(cost.events)) || (cost.spans && !limit.allowSpans(cost.spans))) return 202;
      return env.post(body);
    }});
    this.running = {address, restore: () => { env.console.error = original; }};
  }

  private stop(): void {
    const running = this.running;
    this.running = undefined;
    running?.restore();
    this.env.sdk.stop();
  }
}
