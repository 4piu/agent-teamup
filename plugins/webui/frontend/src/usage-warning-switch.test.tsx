// @vitest-environment jsdom
import {act} from "react";
import {createRoot, type Root} from "react-dom/client";
import {afterEach, beforeEach, expect, it, vi} from "vitest";
import {ConfigSettingsStore, type ConfigDocument} from "./config-settings";
import type {RoomTransport} from "./transport";
import type {Member, RuntimeLimitWindow} from "./types";
import {useUsageSummary, type UsageSummary} from "./usage-ui";

// B-11 / A-10: with the usage warning off no notice and no warning tone show, with the meter's lines still there; turning it on warns at once.
(globalThis as {IS_REACT_ACT_ENVIRONMENT?: boolean}).IS_REACT_ACT_ENVIRONMENT = true;
const NOW = Date.parse("2026-11-10T12:00:00Z");
const window95: RuntimeLimitWindow = {bucket_id: "claude", bucket_label: null, slot: "five_hour", kind: "five_hour", window_minutes: 300, used_percent: 95,
  resets_at: new Date(NOW + 3_600_000).toISOString(), observed_at: new Date(NOW - 60_000).toISOString(), source: "claude.get_usage", historical: false};
const members = [{id: "a", kind: "agent", display_name: "a", membership: "active", control_mode: "managed", worker: {limits: [window95]}, runtime: null} as unknown as Member];
const document = (on: boolean): ConfigDocument => ({revision: "r", problems: [], templates: {}, plugins: {}, entries: [
  {key: "usage_warning", label: "Usage warning", group: "usage", unit: "boolean", minimum: null, maximum: null, never_value: null, saved: on, running: on, default: true, start_only: false, applies_at_next_start: false, meaning: "m", shown_with: null},
  {key: "usage_warn_percent", label: "Warn at", group: "usage", unit: "percent", minimum: 1, maximum: 100, never_value: null, saved: 80, running: 80, default: 80, start_only: false, applies_at_next_start: false, meaning: "m", shown_with: "usage_warning"}]});
let host: HTMLDivElement, root: Root;
beforeEach(() => { host = globalThis.document.createElement("div"); globalThis.document.body.append(host); root = createRoot(host); });
afterEach(async () => { await act(async () => root.unmount()); host.remove(); });

it("shows warnings only while the room's usage warning is on, without a reload, and keeps the lines", async () => {
  let current = document(true);
  const store = new ConfigSettingsStore({fetchJSON: vi.fn(async () => current)} as unknown as RoomTransport);
  let summary!: UsageSummary;
  const Probe = () => { summary = useUsageSummary(members, store, () => NOW); return null; };
  await act(async () => { root.render(<Probe />); await store.load(); });
  expect(summary.notices).toHaveLength(1);
  expect(summary.lines[0].warn).toBe(true);
  current = document(false);
  await act(async () => { await store.load(); });
  expect(summary.notices).toHaveLength(0);
  expect(summary.lines).toHaveLength(1);
  expect(summary.lines[0]).toMatchObject({percent: 95, warn: false});
  current = document(true);
  await act(async () => { await store.load(); });
  expect(summary.notices).toHaveLength(1);
});
