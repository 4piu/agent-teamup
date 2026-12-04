import {renderToStaticMarkup} from "react-dom/server";
import {describe, expect, it} from "vitest";
import {UsageDismissals, usageLines, usageWarnPercent, usageWarningOn} from "./usage-summary";
import {UsageMeter} from "./usage-ui";
import type {Member, RuntimeLimitWindow} from "./types";

const NOW = Date.parse("2026-11-10T12:00:00Z");
const ago = (minutes: number) => new Date(NOW - minutes * 60_000).toISOString();
const ahead = (minutes: number) => new Date(NOW + minutes * 60_000).toISOString();
const win = (patch: Partial<RuntimeLimitWindow> = {}): RuntimeLimitWindow => ({bucket_id: "claude", bucket_label: null, slot: "five_hour", kind: "five_hour", window_minutes: 300,
  used_percent: 42, resets_at: ahead(120), observed_at: ago(2), source: "claude.get_usage", historical: false, ...patch});
const member = (id: string, limits: RuntimeLimitWindow[], managed = true): Member => ({id, kind: "agent", display_name: id, avatar_seed: null, membership: "active", authority_epoch: 1,
  presence: "online", activity: {status: "idle", reason: null, observed_at: ago(1), historical: false}, mail_paused: false, control_mode: managed ? "managed" : "byoc",
  worker: managed ? {limits} as never : null, runtime: managed ? null : {limits} as never, revision: 1, created_at: ago(9), updated_at: ago(9), last_online_at: ago(1)} as Member);

describe("the usage summary", () => {
  it("shows one line per window, from the freshest reading across managed and owner-run members", () => {
    const lines = usageLines([member("a", [win({used_percent: 40, observed_at: ago(8)})]), member("b", [win({used_percent: 42, observed_at: ago(2)})]), member("c", [win({used_percent: 50, observed_at: ago(1)})], false)], NOW, 80);
    expect(lines).toHaveLength(1);
    expect(lines[0]).toMatchObject({percent: 50, fresh: true, warn: false});
    expect(lines[0].text).toMatch(/^Claude · 5-hour 50%, resets /);
  });
  it("names a 43200-minute window monthly (QS-7)", () => {
    const lines = usageLines([member("a", [win({bucket_id: "copilot", slot: "other", kind: "other", window_minutes: 43200, used_percent: 30})])], NOW, 80);
    expect(lines.map((line) => line.text.replace(/, resets .*$/, ""))).toEqual(["Copilot · monthly 30%"]);
  });
  it("greys readings that are historical, older than 15 minutes or past their reset, and never warns on them", () => {
    for (const patch of [{historical: true}, {observed_at: ago(16)}, {resets_at: ago(1)}]) {
      const [line] = usageLines([member("a", [win({used_percent: 95, ...patch})])], NOW, 80);
      expect(line).toMatchObject({fresh: false, warn: false});
      expect(line.text).toMatch(/^Claude · 5-hour 95% as of /);
    }
  });
  it("prefers a fresh reading over a newer stale one, and shows the latest stale one when none is fresh", () => {
    const fresh = usageLines([member("a", [win({used_percent: 10, observed_at: ago(14)})]), member("b", [win({used_percent: 70, observed_at: ago(1), historical: true})])], NOW, 80);
    expect(fresh[0]).toMatchObject({percent: 10, fresh: true});
    const stale = usageLines([member("a", [win({used_percent: 10, observed_at: ago(30)})]), member("b", [win({used_percent: 70, observed_at: ago(20)})])], NOW, 80);
    expect(stale[0]).toMatchObject({percent: 70, fresh: false});
  });
  it("orders by app, then 5-hour, weekly and other by length, with the layout sheet's labels", () => {
    const lines = usageLines([member("a", [
      win({bucket_id: "codex", bucket_label: "Codex", slot: "secondary", kind: "other", window_minutes: 1440, used_percent: 5}),
      win({bucket_id: "claude", slot: "seven_day", kind: "weekly", window_minutes: 10080, used_percent: 30}),
      win({bucket_id: "codex", bucket_label: "Codex", slot: "primary", kind: "five_hour", used_percent: 20, resets_at: null}),
      win()])], NOW, 80);
    expect(lines.map((line) => line.text.replace(/, resets .*$/, ""))).toEqual(["Claude · 5-hour 42%", "Claude · weekly 30%", "Codex · 5-hour 20%", "Codex · 1440-minute 5%"]);
    expect(lines[2].text).toBe("Codex · 5-hour 20%");
  });
  it("names the app from the label, the known harnesses, or the bucket", () => {
    const text = (bucket_id: string, bucket_label: string | null) => usageLines([member("a", [win({bucket_id, bucket_label, resets_at: null})])], NOW, 80)[0].text;
    expect(text("x", "Plan X")).toBe("Plan X · 5-hour 42%");
    expect(text("opencode", null)).toBe("OpenCode · 5-hour 42%");
    expect(text("weird", null)).toBe("weird · 5-hour 42%");
  });
  it("groups Antigravity windows by app and sorts by kind and shortened group (UW-6)", () => {
    const lines = usageLines([member("a", [
      win({bucket_id: "antigravity.a", bucket_label: " Gemini Models ", slot: "weekly", kind: "weekly", window_minutes: 10080, used_percent: 85}),
      win({bucket_id: "antigravity.z", bucket_label: "Claude and GPT models", slot: "weekly", kind: "weekly", window_minutes: 10080}),
      win({bucket_id: "antigravity.z", bucket_label: "Claude and GPT models"}),
      win({bucket_id: "antigravity.long", bucket_label: "Atlas and Nova and Orion MODELS", slot: "other", kind: "other", window_minutes: 43200}),
      win({bucket_id: "antigravity.short", bucket_label: "Gemini Models", slot: "other", kind: "other", window_minutes: 1440}),
    ])], NOW, 80);
    expect(lines.map(({app, window}) => [app, window])).toEqual([
      ["Antigravity", "5-hour (Claude/GPT)"],
      ["Antigravity", "weekly (Claude/GPT)"],
      ["Antigravity", "weekly (Gemini)"],
      ["Antigravity", "monthly (Atlas/Nova/Orion)"],
      ["Antigravity", "1440-minute (Gemini)"],
    ]);
    expect(lines[2]).toMatchObject({warn: true, noticeTitle: "Antigravity's weekly (Gemini) limit is 85% used."});
  });
  it("warns at the setting and not below it", () => {
    expect(usageLines([member("a", [win({used_percent: 79})])], NOW, 80)[0].warn).toBe(false);
    const [line] = usageLines([member("a", [win({used_percent: 80})])], NOW, 80);
    expect(line).toMatchObject({warn: true, noticeTitle: "Claude's 5-hour limit is 80% used."});
    expect(line.noticeDetail).toMatch(/^It resets at /);
    expect(usageLines([member("a", [win({used_percent: 80, resets_at: null})])], NOW, 80)[0].noticeDetail).toBeUndefined();
  });
  it("warns on the rounded value the line shows", () => {
    const [line] = usageLines([member("a", [win({used_percent: 79.6})])], NOW, 80);
    expect(line).toMatchObject({warn: true, percent: 80});
    expect(line.text).toMatch(/^Claude · 5-hour 80%/);
    expect(usageLines([member("a", [win({used_percent: 79.4})])], NOW, 80)[0].warn).toBe(false);
  });
  it("keeps a dismissal while the reset stays within 60 s of the dismissed one and has not passed", () => {
    const dismissals = new UsageDismissals();
    const at = (resets_at: string | null) => usageLines([member("a", [win({used_percent: 85, resets_at})])], NOW, 80)[0];
    const base = Date.parse(ahead(120));
    const iso = (ms: number) => new Date(ms).toISOString();
    dismissals.dismiss(at(iso(base + 829)));
    expect(dismissals.isDismissed(at(iso(base + 433)), NOW)).toBe(true);
    expect(dismissals.isDismissed(at(iso(Math.floor(base / 1000) * 1000)), NOW)).toBe(true);
    expect(dismissals.isDismissed(at(iso(base + 829 + 59_999)), NOW)).toBe(true);
    expect(dismissals.isDismissed(at(iso(base + 829 - 59_999)), NOW)).toBe(true);
    expect(dismissals.isDismissed(at(iso(base + 829 + 60_000)), NOW)).toBe(false);
    expect(dismissals.isDismissed(at(iso(base + 829)), base + 1000)).toBe(false);
  });
  it("holds a dismissal without a reset until its group stops warning", () => {
    const dismissals = new UsageDismissals();
    const line = usageLines([member("a", [win({used_percent: 85, resets_at: null})])], NOW, 80)[0];
    dismissals.dismiss(line);
    dismissals.settle(new Set([line.key]));
    expect(dismissals.isDismissed(line, NOW)).toBe(true);
    const withReset = usageLines([member("a", [win({used_percent: 85})])], NOW, 80)[0];
    expect(dismissals.isDismissed(withReset, NOW)).toBe(true);
    dismissals.settle(new Set());
    expect(dismissals.isDismissed(line, NOW)).toBe(false);
  });
  it("uses 80 when the setting can't be read, and the running value otherwise", () => {
    expect(usageWarnPercent(undefined)).toBe(80);
    expect(usageWarnPercent([])).toBe(80);
    expect(usageWarnPercent([{key: "usage_warn_percent", running: "90"}])).toBe(80);
    // B-11: the warning switch is on unless the room says false; on while it can't be read.
    expect(usageWarningOn(undefined)).toBe(true);
    expect(usageWarningOn([])).toBe(true);
    expect(usageWarningOn([{key: "usage_warning", running: true}])).toBe(true);
    expect(usageWarningOn([{key: "usage_warning", running: false}])).toBe(false);
    expect(usageWarnPercent([{key: "usage_warn_percent", running: 90}])).toBe(90);
  });
  it("renders the gauge from the fresh maximum, or nothing without windows", () => {
    expect(renderToStaticMarkup(<UsageMeter lines={[]} />)).toBe("");
    const html = renderToStaticMarkup(<UsageMeter lines={usageLines([member("a", [win({used_percent: 85}), win({slot: "seven_day", kind: "weekly", window_minutes: 10080, used_percent: 99, observed_at: ago(30)})])], NOW, 80)} />);
    expect(html).toContain('aria-label="Usage: 85% highest"');
    expect(html).toContain('data-warn="true"');
    expect(html).not.toContain('data-historical="true"');
    const stale = renderToStaticMarkup(<UsageMeter lines={usageLines([member("a", [win({observed_at: ago(30)})])], NOW, 80)} />);
    expect(stale).toContain('data-historical="true"');
    expect(stale).not.toContain('data-warn="true"');
  });
});
