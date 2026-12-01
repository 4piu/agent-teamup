import {describe, expect, it, vi} from "vitest";
import {envelopeCost, ErrorReports, validAddress, VolumeLimit, type SdkOptions, type SdkPort} from "./error-reports";

const dsn = "https://abc123@o1.ingest.sentry.io/42";
const canary = "CANARY-SECRET-MESSAGE-TEXT-0123456789-ABCDEFGHIJKLMNOP";

describe("AT-400 address (ER-1)", () => {
  it.each([[dsn, true], ["", false], ["http://k@h.io/1", false], ["https://h.io/1", false], ["https://k@h.io:8080/1", false], ["https://k@h.io/1?x=1", false], ["https://k@h.io/1#f", false], ["https://k@h.io/abc", false], ["https://k@h.io/1/2", false]])("%s -> %s", (address, ok) => {
    expect(validAddress(address)).toBe(ok);
  });
});

describe("AT-404 what an envelope costs (ER-4), read without changing it", () => {
  const line = (value: unknown) => JSON.stringify(value);
  it("counts events, transactions and span items", () => {
    const body = [line({dsn}), line({type: "event"}), line({x: 1}), line({type: "transaction"}), line({x: 2}), line({type: "span", item_count: 3}), line({items: []}), line({type: "session"}), line({sid: 1})].join("\n") + "\n";
    expect(envelopeCost(body)).toEqual({events: 1, spans: 4});
  });
  it("counts a span item without a count as one, and ignores what it can't read", () => {
    expect(envelopeCost([line({}), line({type: "span"}), line({})].join("\n"))).toEqual({events: 0, spans: 1});
    expect(envelopeCost("not json")).toEqual({events: 0, spans: 0});
  });
});

describe("AT-400 volume (ER-4)", () => {
  it("allows 30 events and 60 spans a minute, then again next minute", () => {
    let now = 0; const limit = new VolumeLimit(() => now);
    expect(Array.from({length: 35}, () => limit.allowEvents(1)).filter(Boolean)).toHaveLength(30);
    expect(Array.from({length: 65}, () => limit.allowSpans(1)).filter(Boolean)).toHaveLength(60);
    now = 60_000;
    expect(limit.allowEvents(1)).toBe(true); expect(limit.allowSpans(1)).toBe(true);
  });
  it("refuses a batch that would go over without using any of the allowance", () => {
    const limit = new VolumeLimit(() => 0);
    expect(limit.allowEvents(31)).toBe(false); expect(limit.allowEvents(30)).toBe(true);
  });
});

function fake() {
  const calls = {start: [] as SdkOptions[], capture: [] as unknown[], stop: 0};
  const sdk: SdkPort = {start: (options) => { calls.start.push(options); }, capture: (error) => { calls.capture.push(error); }, stop: () => { calls.stop += 1; }};
  const original = vi.fn(); const consoleLike = {error: original as (...args: unknown[]) => void};
  const post = vi.fn(async (_body: string) => 202);
  const reports = new ErrorReports({sdk, post, tunnel: () => "/p/c/n/error-reports", console: consoleLike});
  return {reports, calls, consoleLike, original, post};
}

describe("AT-400 switch and stop (ER-1)", () => {
  it("starts nothing while the address is empty or invalid or the switch is off", () => {
    const f = fake();
    f.reports.apply("", true); f.reports.apply("http://nope", true); f.reports.apply(dsn, false);
    expect(f.calls.start).toHaveLength(0); expect(f.consoleLike.error).toBe(f.original); expect(f.reports.active).toBe(false);
  });
  it("starts when both are on, without a reload, and reports console.error once per call as ER-2.2 says", () => {
    const f = fake();
    f.reports.apply(dsn, true);
    expect(f.calls.start).toHaveLength(1); expect(f.calls.start[0].dsn).toBe(dsn); expect(f.calls.start[0].tunnel).toBe("/p/c/n/error-reports");
    f.reports.apply(dsn, true);
    expect(f.calls.start).toHaveLength(1);
    const wrapped = f.consoleLike.error;
    wrapped("a", canary); wrapped(new TypeError("t"));
    expect(f.calls.capture).toHaveLength(2);
    expect((f.calls.capture[0] as Error).message).toBe("console.error"); expect((f.calls.capture[0] as Error).name).toBe("console.error");
    expect(f.calls.capture[1]).toBeInstanceOf(TypeError);
    expect(f.original).toHaveBeenCalledTimes(2);
  });
  it.each([["switch off"], ["address cleared"]])("%s stops at once: sdk stopped, console restored", (name) => {
    const f = fake(); f.reports.apply(dsn, true);
    if (name === "switch off") f.reports.apply(dsn, false); else f.reports.apply("", true);
    expect(f.calls.stop).toBe(1); expect(f.consoleLike.error).toBe(f.original); expect(f.reports.active).toBe(false);
    f.reports.apply(dsn, true);
    expect(f.calls.start).toHaveLength(2);
  });
  it("on, off, on starts and stops once each time", () => {
    const f = fake();
    f.reports.apply(dsn, true); f.reports.apply(dsn, false); f.reports.apply(dsn, true); f.reports.apply("", true);
    expect(f.calls.start).toHaveLength(2); expect(f.calls.stop).toBe(2); expect(f.consoleLike.error).toBe(f.original);
  });
  it("a changed address restarts against the new one", () => {
    const f = fake(); f.reports.apply(dsn, true); f.reports.apply("https://k@h.io/7", true);
    expect(f.calls.stop).toBe(1); expect(f.calls.start.map((o) => o.dsn)).toEqual([dsn, "https://k@h.io/7"]);
  });
});

describe("AT-404 sending: the SDK's report passes through unchanged (ER-3, ER-4, ER-5)", () => {
  const line = (value: unknown) => JSON.stringify(value);
  const envelope = (...items: unknown[]) => [line({event_id: "e", dsn, trace: {trace_id: "t", public_key: "k", transaction: "kept"}, sdk: {name: "x"}}), ...items.map(line)].join("\n") + "\n";
  it("posts the envelope byte for byte and passes the status on", async () => {
    const f = fake(); f.post.mockResolvedValueOnce(403); f.reports.apply(dsn, true);
    const body = envelope({type: "event"}, {exception: {values: [{type: "Error", value: canary}]}, user: {id: "u"}, breadcrumbs: [{message: "click"}]});
    expect(await f.calls.start[0].post(body)).toBe(403);
    expect(f.post).toHaveBeenCalledTimes(1); expect(f.post.mock.calls[0][0]).toBe(body);
  });
  it("drops an envelope over the minute's 30 events whole, answering as if sent, and never rewrites one it sends", async () => {
    const f = fake(); f.reports.apply(dsn, true);
    const one = envelope({type: "event"}, {});
    for (let i = 0; i < 30; i++) await f.calls.start[0].post(one);
    expect(f.post).toHaveBeenCalledTimes(30);
    expect(await f.calls.start[0].post(one)).toBe(202); expect(f.post).toHaveBeenCalledTimes(30);
  });
  it("caps spans at 60 a minute by their count, whatever the item", async () => {
    const f = fake(); f.reports.apply(dsn, true);
    const spans = (n: number) => envelope({type: "span", item_count: n}, {items: []});
    await f.calls.start[0].post(spans(40)); await f.calls.start[0].post(spans(20)); expect(f.post).toHaveBeenCalledTimes(2);
    await f.calls.start[0].post(spans(1)); expect(f.post).toHaveBeenCalledTimes(2);
  });
});
