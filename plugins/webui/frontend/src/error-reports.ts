// AT-400: opt-in error reports. Everything the page decides about reporting is here, apart from the Sentry SDK itself (sentry-port.ts), so
// this module has no import of the SDK and the rules below can be tested without it.
//
// ER-1 Off means off: nothing starts, nothing is listened to and nothing is sent unless the room has a valid address and this browser's
// switch is on. ER-3 is an allow-list: a report is rebuilt from the fields named here, so a field a later SDK version adds is dropped.

/** A Sentry DSN the launcher may forward to: https, a public key, a host with no port, and one decimal project ID. */
export function validAddress(address: string): boolean {
  return /^https:\/\/[A-Za-z0-9]+@[A-Za-z0-9.-]+\/[0-9]+$/.test(address) && !address.includes("?") && !address.includes("#");
}

/** ER-3: an exception value is cut to 200 characters, every quoted part, whatever its length, having been replaced by `…`. */
export function cutValue(value: string): string {
  const replaced = value.replace(/"[^"]*"|'[^']*'|`[^`]*`/g, () => "…");
  return [...replaced].slice(0, 200).join("");
}

/** The last part of a script's path: a stack frame names its file, never a directory or a query. */
const scriptName = (filename: unknown): string | undefined => {
  const name = typeof filename === "string" ? filename.split(/[?#]/)[0].split("/").pop() : undefined;
  return name && /^[\w.-]+\.js$/.test(name) ? name : undefined;
};

export interface PageFacts {
  release: string;
  browser: {name: string; version: string};
  os: {name: string; version: string};
  width: number;
  height: number;
  theme: string;
}

const number = (value: unknown): number | undefined => typeof value === "number" && Number.isFinite(value) ? value : undefined;
const text = (value: unknown): string | undefined => typeof value === "string" ? value : undefined;
/** Drops the keys whose value is undefined, so a report never carries an empty field it was not given. */
const present = <T extends Record<string, unknown>>(record: T): T => Object.fromEntries(Object.entries(record).filter(([, value]) => value !== undefined)) as T;

function common(event: Record<string, unknown>, page: PageFacts) {
  return present({
    event_id: text(event.event_id),
    timestamp: number(event.timestamp),
    platform: "javascript",
    release: page.release,
    environment: "owner",
    contexts: {browser: {name: page.browser.name, version: page.browser.version}, os: {name: page.os.name, version: page.os.version}},
    tags: {viewport: `${page.width}x${page.height}`, theme: page.theme}
  });
}

/** ER-2.1 and 2.2: an error event, rebuilt from what ER-3 keeps. Anything that is not an exception is dropped (null). */
export function redactEvent(event: Record<string, unknown>, page: PageFacts): Record<string, unknown> | null {
  if (event.type === "transaction") return null;
  const values = (event.exception as {values?: unknown[]} | undefined)?.values;
  if (!Array.isArray(values) || values.length === 0) return null;
  return {
    ...common(event, page),
    level: "error",
    exception: {values: values.map((raw) => {
      const exception = raw as {type?: unknown; value?: unknown; stacktrace?: {frames?: unknown[]}};
      const frames = (exception.stacktrace?.frames ?? []).map((frame) => {
        const entry = frame as Record<string, unknown>;
        return present({filename: scriptName(entry.filename), function: text(entry.function), lineno: number(entry.lineno), colno: number(entry.colno)});
      });
      return present({type: text(exception.type), value: cutValue(text(exception.value) ?? ""), stacktrace: frames.length ? {frames} : undefined});
    })}
  };
}

/** ER-2.3: the name of an interaction. The page's own handles name the three it knows; anything else is its event type, never an element's text. */
export function interactionName(op: unknown, target: unknown): string {
  if (op === "ui.long-animation-frame") return "long frame";
  const type = typeof op === "string" ? op.replace(/^ui\.interaction\./, "").replace(/^ui\./, "") || "interaction" : "interaction";
  const where = typeof target === "string" ? target : "";
  if (/panel-resizer/.test(where)) return "drag divider";
  if (/message-scroller/.test(where)) return "scroll conversation";
  if (/composer-text/.test(where)) return `${type} in message box`;
  return type;
}

const interactionOp = /^ui\.(interaction|long-animation-frame)/;
const slowest = 50;

/** ER-2.3: a slow-interaction transaction, rebuilt from the interaction and long-frame spans only. Anything else is dropped (null). */
export function redactTransaction(event: Record<string, unknown>, page: PageFacts): Record<string, unknown> | null {
  if (event.type !== "transaction") return null;
  const trace = (event.contexts as {trace?: Record<string, unknown>} | undefined)?.trace ?? {};
  const op = text(trace.op);
  const target = text(event.transaction);
  const spans = (Array.isArray(event.spans) ? event.spans : []).filter((raw) => {
    const span = raw as Record<string, unknown>;
    const name = text(span.op);
    if (!name || !interactionOp.test(name)) return false;
    return name.startsWith("ui.long-animation-frame") ? duration(span) > slowest : true;
  });
  const interaction = op !== undefined && interactionOp.test(op);
  if (!interaction && spans.length === 0) return null;
  return {
    ...common(event, page),
    type: "transaction",
    start_timestamp: number(event.start_timestamp),
    transaction: interaction ? interactionName(op, target) : "long frame",
    contexts: {
      ...(common(event, page).contexts as Record<string, unknown>),
      trace: present({trace_id: text(trace.trace_id), span_id: text(trace.span_id), op, status: text(trace.status)})
    },
    spans: spans.map((raw) => {
      const span = raw as Record<string, unknown>;
      return present({span_id: text(span.span_id), parent_span_id: text(span.parent_span_id), trace_id: text(span.trace_id), op: text(span.op),
        description: interactionName(span.op, text(span.description)), start_timestamp: number(span.start_timestamp), timestamp: number(span.timestamp)});
    })
  };
}

type Attribute = {value: unknown; type: string};
const spanAttributes = ["sentry.op", "sentry.exclusive_time", "browser.web_vital.inp.value"];
const attributeOf = (attributes: Record<string, Attribute> | undefined, key: string): unknown => attributes?.[key]?.value;

/**
 * ER-2.3: one span of a span item (the SDK sends INP and long frames in this form), rebuilt from what ER-3 keeps: its op, name, timing and
 * the duration attributes, plus the page's facts as attributes. Anything that isn't an interaction or a long frame is dropped (null).
 */
export function redactSpan(span: Record<string, unknown>, page: PageFacts): Record<string, unknown> | null {
  const attributes = span.attributes as Record<string, Attribute> | undefined;
  const op = attributeOf(attributes, "sentry.op");
  if (typeof op !== "string" || !interactionOp.test(op)) return null;
  const start = number(span.start_timestamp), end = number(span.end_timestamp);
  if (start === undefined || end === undefined) return null;
  if (op.startsWith("ui.long-animation-frame") && (end - start) * 1000 <= slowest) return null;
  const kept: Record<string, Attribute> = {};
  for (const key of spanAttributes) {
    const value = attributeOf(attributes, key);
    if (typeof value === "number") kept[key] = {value, type: Number.isInteger(value) ? "integer" : "double"};
  }
  const facts: Record<string, string> = {"sentry.op": op, "sentry.release": page.release, "sentry.environment": "owner", "browser.name": page.browser.name, "browser.version": page.browser.version,
    "os.name": page.os.name, "os.version": page.os.version, viewport: `${page.width}x${page.height}`, theme: page.theme};
  for (const [key, value] of Object.entries(facts)) kept[key] = {value, type: "string"};
  const target = attributeOf(attributes, "browser.web_vital.inp.target");
  return present({
    name: interactionName(op, typeof target === "string" ? target : text(span.name)),
    span_id: text(span.span_id), trace_id: text(span.trace_id), parent_span_id: text(span.parent_span_id),
    start_timestamp: start, end_timestamp: end, is_segment: span.is_segment === true, status: "ok", attributes: kept
  });
}

/**
 * The last gate before a byte leaves the page: the serialized envelope is parsed and rebuilt from allowed items only (ER-3), so what the SDK
 * puts in a header or an item kind this page doesn't name is dropped too. Returns null when nothing is left to send.
 */
export function redactEnvelope(body: string, page: PageFacts, limit?: VolumeLimit, dsn?: string): string | null {
  const lines = body.split("\n");
  let header: Record<string, unknown>;
  try { header = JSON.parse(lines[0]) as Record<string, unknown>; } catch { return null; }
  const items: string[] = [];
  for (let at = 1; at + 1 < lines.length; at += 2) {
    let itemHeader: Record<string, unknown>, payload: Record<string, unknown>;
    try { itemHeader = JSON.parse(lines[at]) as Record<string, unknown>; payload = JSON.parse(lines[at + 1]) as Record<string, unknown>; } catch { continue; }
    const type = text(itemHeader.type);
    if (type === "span") {
      const spans = (Array.isArray(payload.items) ? payload.items : []).map((raw) => redactSpan(raw as Record<string, unknown>, page)).filter((span): span is Record<string, unknown> => span !== null)
        .filter(() => !limit || limit.allowSpans(1));
      if (spans.length) items.push(JSON.stringify({type, item_count: spans.length, content_type: "application/vnd.sentry.items.span.v2+json"}),
        JSON.stringify({version: 2, ingest_settings: {infer_ip: "never", infer_user_agent: "never"}, items: spans}));
      continue;
    }
    const kept = type === "event" ? redactEvent(payload, page) : type === "transaction" ? redactTransaction(payload, page) : null;
    if (!kept) continue;
    if (type === "transaction" && limit && !limit.allowSpans(Array.isArray(kept.spans) ? kept.spans.length + 1 : 1)) continue;
    items.push(JSON.stringify({type}), JSON.stringify(kept));
  }
  if (items.length === 0) return null;
  return [JSON.stringify(present({event_id: text(header.event_id), sent_at: text(header.sent_at), dsn: dsn ?? text(header.dsn)})), ...items].join("\n") + "\n";
}

const duration = (span: Record<string, unknown>): number => ((number(span.timestamp) ?? 0) - (number(span.start_timestamp) ?? 0)) * 1000;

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
  allowEvent(): boolean { this.roll(); if (this.events >= this.maxEvents) return false; this.events += 1; return true; }
  allowSpans(count: number): boolean { this.roll(); if (this.spans + count > this.maxSpans) return false; this.spans += count; return true; }
}

/** What the page needs of the Sentry SDK. The real one is in sentry-port.ts; a test gives its own. */
export interface SdkOptions {
  dsn: string;
  beforeSend: (event: Record<string, unknown>) => Record<string, unknown> | null;
  beforeSendTransaction: (event: Record<string, unknown>) => Record<string, unknown> | null;
  /** Sends one envelope. Resolves to the HTTP status the page was given; a failure is a status of 0. */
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
  facts: () => PageFacts;
  post: (body: string) => Promise<number>;
  window: Pick<Window, "addEventListener" | "removeEventListener">;
  console: {error: (...args: unknown[]) => void};
  now?: () => number;
}

/** ER-1: starts and stops reporting as the address and the switch change. */
export class ErrorReports {
  private running?: {address: string; limit: VolumeLimit; restore: () => void};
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
    const onError = (event: Event) => { const error = (event as ErrorEvent).error; if (limit.allowEvent()) env.sdk.capture(error instanceof Error ? error : new Error("Error")); };
    const onRejection = (event: Event) => { const reason = (event as PromiseRejectionEvent).reason; if (limit.allowEvent()) env.sdk.capture(reason instanceof Error ? reason : new Error("Unhandled rejection")); };
    env.window.addEventListener("error", onError);
    env.window.addEventListener("unhandledrejection", onRejection);
    // ER-2.2: one event per console.error call, the first argument only when it is an Error; otherwise the fixed value `console.error` with the call's stack.
    const original = env.console.error;
    env.console.error = (...args: unknown[]) => {
      try {
        if (limit.allowEvent()) {
          if (args[0] instanceof Error) env.sdk.capture(args[0]);
          else { const fixed = new Error("console.error"); fixed.name = "console.error"; env.sdk.capture(fixed); }
        }
      } catch { /* reporting never changes what the page does (ER-5) */ }
      return original.apply(env.console, args);
    };
    env.sdk.start({
      dsn: address,
      beforeSend: (event) => redactEvent(event, env.facts()),
      beforeSendTransaction: (event) => redactTransaction(event, env.facts()),
      post: async (body) => { const kept = redactEnvelope(body, env.facts(), limit, address); return kept === null ? 202 : env.post(kept); }
    });
    this.running = {address, limit, restore: () => {
      env.window.removeEventListener("error", onError);
      env.window.removeEventListener("unhandledrejection", onRejection);
      env.console.error = original;
    }};
  }

  private stop(): void {
    const running = this.running;
    this.running = undefined;
    running?.restore();
    this.env.sdk.stop();
  }
}

/** The facts ER-3 keeps about the browser, read from what it reports. */
export function readPageFacts(release: string, view: Pick<Window, "innerWidth" | "innerHeight" | "navigator">, theme: string): PageFacts {
  const ua = view.navigator.userAgent;
  const pick = (pattern: RegExp): string | undefined => pattern.exec(ua)?.[1];
  const browser = pick(/Edg\/([\d.]+)/) ? {name: "Edge", version: pick(/Edg\/([\d.]+)/)!}
    : pick(/Firefox\/([\d.]+)/) ? {name: "Firefox", version: pick(/Firefox\/([\d.]+)/)!}
    : pick(/Chrome\/([\d.]+)/) ? {name: "Chrome", version: pick(/Chrome\/([\d.]+)/)!}
    : pick(/Version\/([\d.]+).*Safari/) ? {name: "Safari", version: pick(/Version\/([\d.]+).*Safari/)!}
    : {name: "Other", version: ""};
  const os = /Windows NT ([\d.]+)/.test(ua) ? {name: "Windows", version: pick(/Windows NT ([\d.]+)/)!}
    : /Android ([\d.]+)/.test(ua) ? {name: "Android", version: pick(/Android ([\d.]+)/)!}
    : /(?:iPhone|iPad).*OS ([\d_]+)/.test(ua) ? {name: "iOS", version: pick(/OS ([\d_]+)/)!.replace(/_/g, ".")}
    : /Mac OS X ([\d_.]+)/.test(ua) ? {name: "macOS", version: pick(/Mac OS X ([\d_.]+)/)!.replace(/_/g, ".")}
    : /Linux/.test(ua) ? {name: "Linux", version: ""}
    : {name: "Other", version: ""};
  return {release, browser, os, width: view.innerWidth, height: view.innerHeight, theme};
}
