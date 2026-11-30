import {describe, expect, it, vi} from "vitest";
import {cutValue, ErrorReports, interactionName, readPageFacts, redactEnvelope, redactEvent, redactSpan, redactTransaction, validAddress, VolumeLimit, type PageFacts, type SdkOptions, type SdkPort} from "./error-reports";
import {readReportDsn} from "./error-reports-runtime";

const page: PageFacts = {release: "teamup-webui@1", browser: {name: "Chrome", version: "130.0"}, os: {name: "Linux", version: ""}, width: 1440, height: 900, theme: "dark"};
const dsn = "https://abc123@o1.ingest.sentry.io/42";
const canary = "CANARY-SECRET-MESSAGE-TEXT-0123456789-ABCDEFGHIJKLMNOP";

describe("AT-400 address (ER-1)", () => {
  it.each([[dsn, true], ["", false], ["http://k@h.io/1", false], ["https://h.io/1", false], ["https://k@h.io:8080/1", false], ["https://k@h.io/1?x=1", false], ["https://k@h.io/1#f", false], ["https://k@h.io/abc", false], ["https://k@h.io/1/2", false]])("%s -> %s", (address, ok) => {
    expect(validAddress(address)).toBe(ok);
  });
});

describe("AT-400 exception value (ER-3)", () => {
  it.each([
    ["short quoted part is replaced too", "Cannot read 'x' of undefined", "Cannot read … of undefined"],
    ["long quoted part is replaced", `Failed "${canary}" now`, "Failed … now"],
    ["empty and short quotes", `a "" b "y" c`, "a … b … c"],
    ["single and back quotes too", `'${"y".repeat(41)}' \`${"z".repeat(41)}\``, "… …"],
    ["cut to 200", "w".repeat(500), "w".repeat(200)]
  ])("%s", (_name, input, output) => { expect(cutValue(input)).toBe(output); });
});

describe("AT-400 allow-list (ER-3): fields in, fields out", () => {
  const raw = {
    event_id: "e1", timestamp: 1700000000.5, platform: "javascript", level: "fatal", release: "other", environment: "prod",
    user: {id: "u1", ip_address: "1.2.3.4", email: "a@b.c"}, request: {url: "https://room/#/channel/chn_1", headers: {Cookie: "x"}},
    breadcrumbs: [{message: canary}], extra: {message: canary}, tags: {channel: "chn_secret"}, server_name: "host", sdk: {name: "sentry"},
    contexts: {device: {model: "x"}, trace: {trace_id: "t"}}, message: canary, transaction: "mem_123",
    exception: {values: [{type: "TypeError", value: `bad "${canary}" ${"v".repeat(300)}`, mechanism: {type: "x"}, stacktrace: {frames: [
      {filename: "https://room/p/assets/app.js?v=1", function: "f", lineno: 3, colno: 4, abs_path: "https://room/secret/path", vars: {a: canary}, context_line: canary}]}}]}
  };
  const out = redactEvent(raw, page)!;
  it("keeps only the named fields", () => {
    expect(Object.keys(out).sort()).toEqual(["contexts", "environment", "event_id", "exception", "level", "platform", "release", "tags", "timestamp"]);
    expect(out.release).toBe("teamup-webui@1");
    expect(out.environment).toBe("owner");
    expect(out.level).toBe("error");
    expect(out.contexts).toEqual({browser: {name: "Chrome", version: "130.0"}, os: {name: "Linux", version: ""}});
    expect(out.tags).toEqual({viewport: "1440x900", theme: "dark"});
  });
  it("rebuilds exceptions and frames", () => {
    const value = (out.exception as {values: {type: string; value: string; stacktrace: {frames: unknown[]}}[]}).values[0];
    expect(value.type).toBe("TypeError");
    expect(value.value.length).toBeLessThanOrEqual(200);
    expect(value.stacktrace.frames).toEqual([{filename: "app.js", function: "f", lineno: 3, colno: 4}]);
    const anonymous = redactEvent({exception: {values: [{type: "E", value: "v", stacktrace: {frames: [{filename: "<anonymous>", function: "g"}]}}]}}, page)!;
    expect(JSON.stringify(anonymous)).not.toContain("anonymous");
  });
  it("carries no canary, id, url or address anywhere", () => {
    const text = JSON.stringify(out);
    for (const bad of [canary, "chn_", "mem_", "1.2.3.4", "a@b.c", "Cookie", "room/", "secret"]) expect(text).not.toContain(bad);
  });
  it("drops what is not an exception", () => {
    expect(redactEvent({message: canary}, page)).toBeNull();
    expect(redactEvent({type: "transaction", exception: {values: [{}]}}, page)).toBeNull();
  });
});

describe("AT-400 slow interactions (ER-2.3)", () => {
  it.each([
    ["ui.interaction.click", "body > div > button.settings-save", "click"],
    ["ui.interaction.keydown", "body > textarea.composer-text", "keydown in message box"],
    ["ui.interaction.drag", "div.panel-resizer", "drag divider"],
    ["ui.interaction.scroll", "div.message-scroller", "scroll conversation"]
  ])("%s on %s is named %s", (op, target, name) => { expect(interactionName(op, target)).toBe(name); });
  const attr = (value: unknown, type = "string") => ({value, type});
  const span = (op: string, ms: number, target = "body > textarea.composer-text") => ({name: `Secret ${canary}`, span_id: "s", trace_id: "t", start_timestamp: 10, end_timestamp: 10 + ms / 1000, is_segment: true, status: "ok",
    attributes: {"sentry.op": attr(op), "sentry.exclusive_time": attr(ms, "integer"), "browser.web_vital.inp.value": attr(ms, "integer"), "browser.web_vital.inp.target": attr(target), "sentry.segment.name": attr(canary), "url.full": attr("https://room/x"), "user.id": attr(canary)}});
  it("keeps INP spans and only long frames over 50 ms, with nothing else", () => {
    const kept = redactSpan(span("ui.interaction.keydown", 300), page)!;
    expect(kept.name).toBe("keydown in message box");
    expect(Object.keys(kept.attributes as object).sort()).toEqual(["browser.name", "browser.version", "browser.web_vital.inp.value", "os.name", "os.version", "sentry.environment", "sentry.exclusive_time", "sentry.op", "sentry.release", "theme", "viewport"]);
    expect(JSON.stringify(kept)).not.toContain(canary);
    expect(JSON.stringify(kept)).not.toContain("room/");
    expect(redactSpan(span("ui.long-animation-frame", 40), page)).toBeNull();
    expect(redactSpan(span("ui.long-animation-frame", 300), page)).not.toBeNull();
    expect(redactSpan(span("http.client", 900), page)).toBeNull();
  });
  it("sends a span item rebuilt, with the server told not to infer an address", () => {
    const body = [JSON.stringify({sent_at: "now", dsn, trace: {public_key: "k"}}), JSON.stringify({type: "span", item_count: 2, content_type: "application/vnd.sentry.items.span.v2+json"}),
      JSON.stringify({version: 2, ingest_settings: {infer_ip: "auto"}, items: [span("ui.long-animation-frame", 300), span("resource.fetch", 900)]})].join("\n") + "\n";
    const out = redactEnvelope(body, page)!.split("\n");
    expect(JSON.parse(out[1])).toEqual({type: "span", item_count: 1, content_type: "application/vnd.sentry.items.span.v2+json"});
    const payload = JSON.parse(out[2]);
    expect(payload.ingest_settings).toEqual({infer_ip: "never", infer_user_agent: "never"});
    expect(payload.items).toHaveLength(1);
    expect(out.join("")).not.toContain(canary);
  });
  it("keeps a long-frame trace under the name long frame", () => {
    const kept = redactTransaction({type: "transaction", transaction: "long frame", start_timestamp: 5, timestamp: 5.3, contexts: {trace: {op: "ui.long-animation-frame", trace_id: "t", span_id: "p"}}, spans: []}, page)!;
    expect(kept.transaction).toBe("long frame");
    expect([kept.start_timestamp, kept.timestamp]).toEqual([5, 5.3]);
  });
  it("rebuilds a transaction from its slow spans and drops page loads", () => {
    const v1 = (op: string, ms: number) => ({span_id: "s", trace_id: "t", op, description: canary, start_timestamp: 10, timestamp: 10 + ms / 1000, data: {url: "x"}});
    const transaction = {type: "transaction", transaction: "/", contexts: {trace: {op: "pageload", trace_id: "t", span_id: "p"}}, request: {url: "x"}, spans: [v1("resource.script", 90), v1("ui.long-animation-frame", 300)]};
    const kept = redactTransaction(transaction, page)!;
    expect((kept.spans as unknown[]).length).toBe(1);
    expect(JSON.stringify(kept)).not.toContain("request");
    expect(redactTransaction({type: "transaction", transaction: "/", contexts: {trace: {op: "pageload"}}, spans: [v1("resource.script", 90)]}, page)).toBeNull();
  });
});

describe("AT-400 envelope gate", () => {
  const line = (value: unknown) => JSON.stringify(value);
  const body = [line({event_id: "e", sent_at: "now", dsn, sdk: {name: "sentry"}, trace: {public_key: "k"}}),
    line({type: "event"}), line({exception: {values: [{type: "Error", value: "x"}]}, user: {id: canary}}),
    line({type: "session"}), line({sid: canary}), line({type: "client_report"}), line({discarded_events: []}),
    line({type: "attachment"}), line({x: canary})].join("\n") + "\n";
  it("rebuilds the header and drops other item kinds", () => {
    const out = redactEnvelope(body, page)!;
    expect(out).not.toContain(canary);
    expect(JSON.parse(out.split("\n")[0])).toEqual({event_id: "e", sent_at: "now", dsn});
    expect(out.match(/"type":"/g)?.length).toBe(2);
    expect(out).not.toContain("session");
  });
  it("sends nothing when nothing is allowed", () => {
    expect(redactEnvelope([line({}), line({type: "session"}), line({sid: "s"})].join("\n"), page)).toBeNull();
    expect(redactEnvelope("not json", page)).toBeNull();
  });
});

describe("AT-400 volume (ER-4)", () => {
  it("allows 30 events and 60 spans a minute, then again next minute", () => {
    let now = 0; const limit = new VolumeLimit(() => now);
    expect(Array.from({length: 35}, () => limit.allowEvent()).filter(Boolean)).toHaveLength(30);
    expect(Array.from({length: 65}, () => limit.allowSpans(1)).filter(Boolean)).toHaveLength(60);
    now = 60_000;
    expect(limit.allowEvent()).toBe(true); expect(limit.allowSpans(1)).toBe(true);
  });
});

function fake() {
  const listeners = new Map<string, Set<(event: Event) => void>>();
  const calls = {init: [] as SdkOptions[], capture: [] as unknown[], close: 0};
  const sdk: SdkPort = {start: (options) => { calls.init.push(options); }, capture: (error) => { calls.capture.push(error); }, stop: () => { calls.close += 1; }};
  const win = {addEventListener: (type: string, fn: (event: Event) => void) => { (listeners.get(type) ?? listeners.set(type, new Set()).get(type)!).add(fn); }, removeEventListener: (type: string, fn: (event: Event) => void) => { listeners.get(type)?.delete(fn); }};
  const original = vi.fn(); const consoleLike = {error: original as (...args: unknown[]) => void};
  const post = vi.fn(async (_body: string) => 202);
  const reports = new ErrorReports({sdk, facts: () => page, post, window: win, console: consoleLike});
  const count = () => [...listeners.values()].reduce((sum, set) => sum + set.size, 0);
  return {reports, calls, win, listeners, consoleLike, original, post, count};
}

describe("AT-400 switch and stop (ER-1)", () => {
  it("starts nothing while the address is empty or invalid or the switch is off", () => {
    const f = fake();
    f.reports.apply("", true); f.reports.apply("http://nope", true); f.reports.apply(dsn, false);
    expect(f.calls.init).toHaveLength(0); expect(f.count()).toBe(0); expect(f.consoleLike.error).toBe(f.original); expect(f.reports.active).toBe(false);
  });
  it("starts when both are on, without a reload, and reports console.error once per call", () => {
    const f = fake();
    f.reports.apply(dsn, true);
    expect(f.calls.init).toHaveLength(1); expect(f.calls.init[0].dsn).toBe(dsn); expect(f.count()).toBe(2);
    f.reports.apply(dsn, true);
    expect(f.calls.init).toHaveLength(1);
    const wrapped = f.consoleLike.error;
    wrapped("a", canary); wrapped(new TypeError("t"));
    expect(f.calls.capture).toHaveLength(2);
    expect((f.calls.capture[0] as Error).message).toBe("console.error"); expect(JSON.stringify((f.calls.capture[0] as Error).message)).not.toContain(canary);
    expect(f.calls.capture[1]).toBeInstanceOf(TypeError);
    expect(f.original).toHaveBeenCalledTimes(2);
  });
  it("captures uncaught errors and rejections", () => {
    const f = fake(); f.reports.apply(dsn, true);
    for (const fn of f.listeners.get("error")!) fn({error: new RangeError("r")} as unknown as Event);
    for (const fn of f.listeners.get("unhandledrejection")!) fn({reason: new Error("q")} as unknown as Event);
    expect(f.calls.capture).toHaveLength(2);
  });
  it.each([["switch off", "", false], ["address cleared", "", true]])("%s stops at once: sdk stopped, no listener, console restored", (_name, _a, _e) => {
    const f = fake(); f.reports.apply(dsn, true);
    if (_name === "switch off") f.reports.apply(dsn, false); else f.reports.apply("", true);
    expect(f.calls.close).toBe(1); expect(f.count()).toBe(0); expect(f.consoleLike.error).toBe(f.original); expect(f.reports.active).toBe(false);
    f.reports.apply(dsn, true);
    expect(f.calls.init).toHaveLength(2);
  });
  it("on, off, on adds one set of listeners each time and none stay while off", () => {
    const f = fake();
    f.reports.apply(dsn, true); expect(f.count()).toBe(2);
    f.reports.apply(dsn, false); expect(f.count()).toBe(0);
    f.reports.apply(dsn, true); expect(f.count()).toBe(2);
    f.reports.apply("", true); expect(f.count()).toBe(0);
    expect(f.calls.init).toHaveLength(2); expect(f.calls.close).toBe(2);
  });
  it("a changed address restarts against the new one", () => {
    const f = fake(); f.reports.apply(dsn, true); f.reports.apply("https://k@h.io/7", true);
    expect(f.calls.close).toBe(1); expect(f.calls.init.map((o) => o.dsn)).toEqual([dsn, "https://k@h.io/7"]);
  });
  it("sends a thrown string or a rejected value as a fixed Error, never as itself", () => {
    const f = fake(); f.reports.apply(dsn, true);
    for (const fn of f.listeners.get("error")!) fn({error: canary} as unknown as Event);
    for (const fn of f.listeners.get("unhandledrejection")!) fn({reason: {note: canary}} as unknown as Event);
    expect(f.calls.capture).toHaveLength(2);
    for (const captured of f.calls.capture) { expect(captured).toBeInstanceOf(Error); expect(JSON.stringify((captured as Error).message)).not.toContain(canary); }
  });
  it("limits events to 30 a minute", () => {
    const f = fake(); f.reports.apply(dsn, true);
    for (let i = 0; i < 40; i++) f.consoleLike.error("x");
    expect(f.calls.capture).toHaveLength(30);
  });
});

describe("AT-400 sending (ER-5)", () => {
  const body = [JSON.stringify({event_id: "e", dsn}), JSON.stringify({type: "event"}), JSON.stringify({exception: {values: [{type: "Error", value: canary.repeat(1)}]}})].join("\n") + "\n";
  it("sends the redacted envelope through the page's sender and passes its status on", async () => {
    const f = fake(); f.post.mockResolvedValueOnce(403); f.reports.apply(dsn, true);
    expect(await f.calls.init[0].post(body)).toBe(403);
    expect(f.post).toHaveBeenCalledTimes(1);
  });
  it("puts the room's current address in the envelope header, whatever the SDK started with", async () => {
    const f = fake(); f.reports.apply("https://k@h.io/7", true);
    await f.calls.init[0].post(body);
    expect(JSON.parse(f.post.mock.calls[0][0].split("\n")[0]).dsn).toBe("https://k@h.io/7");
  });
  it("sends nothing for an envelope with nothing allowed", async () => {
    const f = fake(); f.reports.apply(dsn, true);
    await f.calls.init[0].post([JSON.stringify({}), JSON.stringify({type: "session"}), JSON.stringify({})].join("\n"));
    expect(f.post).not.toHaveBeenCalled();
  });
});

describe("AT-400 page facts and room address", () => {
  it("reads browser, OS and viewport", () => {
    const facts = readPageFacts("r", {innerWidth: 390, innerHeight: 800, navigator: {userAgent: "Mozilla/5.0 (Linux; Android 14) AppleWebKit/537.36 Chrome/131.0.0.0 Mobile Safari/537.36"}} as Window, "light");
    expect(facts).toMatchObject({browser: {name: "Chrome", version: "131.0.0.0"}, os: {name: "Android", version: "14"}, width: 390, height: 800, theme: "light"});
  });
  it("reads the launcher's DSN from its bootstrap answer, and nothing when it is missing, invalid or unreadable", async () => {
    const answer = (body: unknown, ok = true) => vi.fn(async () => ({ok, json: async () => body}) as Response);
    const session = {wait: async () => () => undefined};
    expect(await readReportDsn(session, "/p/c/n/", answer({project_id: "p", error_reports_dsn: dsn}))).toBe(dsn);
    expect(await readReportDsn(session, "/p/c/n/", answer({project_id: "p"}))).toBe("");
    expect(await readReportDsn(session, "/p/c/n/", answer({error_reports_dsn: "http://k@h.io/1"}))).toBe("");
    expect(await readReportDsn(session, "/p/c/n/", answer({error_reports_dsn: dsn}, false))).toBe("");
    expect(await readReportDsn(session, "/p/c/n/", vi.fn(async () => { throw new Error("offline"); }))).toBe("");
  });
});
