// @vitest-environment jsdom
import {act} from "react";
import {createRoot, type Root} from "react-dom/client";
import {afterEach, beforeEach, describe, expect, it} from "vitest";
import {PluginCard, PluginList} from "./runtime-ui";
import type {RuntimeView} from "./runtime";
import type {RoomController} from "./state";
import type {PluginStatus} from "./types";
(globalThis as {IS_REACT_ACT_ENVIRONMENT?: boolean}).IS_REACT_ACT_ENVIRONMENT = true;

// the plugin list row and the details card show their reasons behind ⚠ and their notes behind ⓘ.
let host: HTMLDivElement, root: Root;
beforeEach(() => { host = document.createElement("div"); document.body.append(host); root = createRoot(host); });
afterEach(async () => { await act(async () => root.unmount()); host.remove(); document.body.replaceChildren(); });
const plugin = (id: string, patch: Partial<PluginStatus> = {}) => ({plugin_id: id, display_name: "Thing", enabled: true, component_kind: "service", pinned_version: "0.1.0", observed_version: "0.1.0", managed_adapters: [], runtime_state: "running", state: "running", ...patch}) as PluginStatus;
const controller = {runtime: {}, current: () => ({})} as unknown as RoomController;
const view = (plugins: PluginStatus[], extra: Partial<RuntimeView> = {}) => ({open: true, loading: false, loaded: true, plugins, pluginPending: {}, releases: {releases_state: "available", plugins: []} as never, ...extra}) as RuntimeView;
const list = (plugins: PluginStatus[], extra: Partial<RuntimeView> = {}) => act(async () => root.render(<PluginList runtime={view(plugins, extra)} controller={controller} membersAvailable={false} />));
const card = (value: PluginStatus) => act(async () => root.render(<PluginCard plugin={value} runtime={view([value])} controller={controller} membersAvailable={false} />));
const description = (button: Element) => document.getElementById(button.getAttribute("aria-describedby")!)!.textContent;
const tips = (kind: "warning" | "info") => [...host.querySelectorAll(`.ui-info-tip-${kind}`)];

describe("plugin list row", () => {
  it("shows a restart-needed plugin's reason behind one ⚠ on its name, with no hint line", async () => {
    await list([plugin("custom.restart", {restart_needed: true})]);
    expect(tips("warning")).toHaveLength(1);
    expect(tips("warning")[0].getAttribute("aria-label")).toBe("Why Thing is unavailable");
    expect(description(tips("warning")[0])).toBe("Update installed — Restart to apply");
    expect(host.querySelector(".hint")?.textContent ?? "").not.toContain("Restart to apply");
  });
  it("shows the leftover-process reason behind the ⚠", async () => {
    await list([plugin("custom.stuck", {runtime_state: "stopping", runtime_reason: "stop_unconfirmed"})]);
    expect(tips("warning")).toHaveLength(1);
    expect(description(tips("warning")[0])).toBe("Check for a leftover process, then Restart again.");
    expect(host.textContent).not.toContain("leftover");
  });
  it("lists both reasons, each in its own line, when both apply", async () => {
    await list([plugin("custom.both", {restart_needed: true, runtime_state: "stopping", runtime_reason: "stop_unconfirmed"})]);
    expect([...document.getElementById(tips("warning")[0].getAttribute("aria-describedby")!)!.querySelectorAll("p")].map((p) => p.textContent)).toEqual(["Update installed — Restart to apply", "Check for a leftover process, then Restart again."]);
  });
  it.each([
    {last_failure: "unexpected_process_exit"},
    {runtime_reason: "future_reason"},
    {last_failure: "unexpected_process_exit", runtime_reason: "future_reason"},
  ])("explains a stopped plugin without exposing its codes on the row (%o)", async codes => {
    await list([plugin("custom.failed", {runtime_state: "exited", ...codes})]);
    expect(host.querySelector(".plugin-state")?.textContent).toBe("Enabled · Stopped");
    expect(tips("warning")).toHaveLength(1);
    expect(description(tips("warning")[0])).toBe(
      "It stopped after a problem. Restart it to try again; Diagnostics has the details.",
    );
  });
  it.each([
    {enabled: false, runtime_state: "exited", last_failure: "unexpected_process_exit"},
    {runtime_state: "running", last_failure: "unexpected_process_exit"},
    {runtime_state: "stopped"},
  ] satisfies Partial<PluginStatus>[])("omits the failure note when it does not apply (%o)", async state => {
    await list([plugin("custom.plugin", state)]);
    expect(tips("warning")).toHaveLength(0);
  });
  it("shows no ⚠ for a healthy plugin", async () => {
    await list([plugin("custom.fine")]);
    expect(tips("warning")).toHaveLength(0);
  });
  it("puts a client's answer note behind an ⓘ on its name", async () => {
    await list([plugin("teamup.webui", {component_kind: "client"})], {clientNotes: {"teamup.webui": "Installed. Start it with teamup open in a terminal."}});
    expect(tips("info")).toHaveLength(1);
    expect(description(tips("info")[0])).toBe("Installed. Start it with teamup open in a terminal.");
  });
});

describe("plugin details", () => {
  it("shows the reported failure and reason codes in diagnostics", async () => {
    await card(plugin("custom.failed", {
      runtime_state: "exited", last_failure: "unexpected_process_exit", runtime_reason: "future_reason",
    }));
    expect(host.textContent).toContain("unexpected_process_exit");
    expect(host.textContent).toContain("future_reason");
  });
  it("puts the update notice behind a ⚠ on the title", async () => {
    await card(plugin("custom.restart", {restart_needed: true}));
    expect(tips("warning")).toHaveLength(1);
    expect(host.querySelector("summary")!.contains(tips("warning")[0])).toBe(false);
    expect(host.querySelector("summary button")).toBeNull();
    expect(description(tips("warning")[0])).toBe("An update is installed. Restarting this plugin applies it.");
    expect(host.querySelector(".notice.warning")).toBeNull();
  });
  it("puts the changed-bundle notice behind the ⚠ only when no restart is pending", async () => {
    await card(plugin("custom.bundle", {registration_changed: true}));
    expect(description(tips("warning")[0])).toBe("The selected bundle changed since this plugin was enabled.");
    await card(plugin("custom.bundle", {registration_changed: true, restart_needed: true}));
    expect(description(tips("warning")[0])).toBe("An update is installed. Restarting this plugin applies it.");
  });
  it("the ⚠ is outside the summary: clicking it opens its bubble and leaves the card closed", async () => {
    await card(plugin("custom.restart", {restart_needed: true}));
    const details = host.querySelector("details")!;
    expect(details.open).toBe(false);
    await act(async () => tips("warning")[0].dispatchEvent(new MouseEvent("click", {bubbles: true, cancelable: true})));
    expect(tips("warning")[0].getAttribute("aria-expanded")).toBe("true");
    expect(details.open).toBe(false);
  });
});
