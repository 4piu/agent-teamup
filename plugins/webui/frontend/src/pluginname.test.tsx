// @vitest-environment jsdom
import {act} from "react";
import {createRoot, type Root} from "react-dom/client";
import {afterEach, describe, expect, it} from "vitest";
import {PluginList, pluginName} from "./runtime-ui";
import type {RuntimeView} from "./runtime";
import type {PluginStatus} from "./types";
import type {RoomController} from "./state";

(globalThis as {IS_REACT_ACT_ENVIRONMENT?: boolean}).IS_REACT_ACT_ENVIRONMENT = true;
const plugin = (id: string, patch: Partial<PluginStatus> = {}) => ({plugin_id: id, enabled: true, component_kind: "service", runtime_state: "running", restart_needed: false, ...patch}) as PluginStatus;
const long = "L".repeat(256);
const plugins = [
  plugin("teamup.session-manager", {display_name: "Teamup Session Manager"}),
  plugin("p2.fixture", {display_name: "Fixture service"}),
  plugin("p3.blank", {display_name: "   "}),
  plugin("p4.missing"),
  plugin("p5.same", {display_name: "Twin"}),
  plugin("p6.same", {display_name: "Twin"}),
  plugin("p7.long", {display_name: long}),
];
// jsdom has no native modal dialog; the title is what is under test.
HTMLDialogElement.prototype.showModal = function (this: HTMLDialogElement) { this.setAttribute("open", ""); };
HTMLDialogElement.prototype.close = function (this: HTMLDialogElement) { this.removeAttribute("open"); };
let host: HTMLElement | undefined;
let root: Root | undefined;
function render(installed = plugins) {
  host = document.createElement("div");
  document.body.append(host);
  const runtime = {open: true, loading: false, loaded: true, plugins: installed, pluginPending: {}, releases: {releases_state: "none", plugins: []}} as unknown as RuntimeView;
  root = createRoot(host);
  act(() => root!.render(<PluginList runtime={runtime} controller={{runtime: {}, current: () => ({})} as unknown as RoomController} membersAvailable={false}/>));
  return host;
}
afterEach(() => {
  act(() => root?.unmount());
  root = undefined;
  host?.remove();
  host = undefined;
});
const rows = (h: HTMLElement) => Object.fromEntries([...h.querySelectorAll("li.plugin-row")].map(li => [li.querySelector("strong")!.textContent!, li.querySelector("div")!.textContent!]));
describe("PLUGINNAME U-1", () => {
  it("PN-1 names", () => {
    expect(pluginName(plugins[0])).toBe("Agent manager");
    expect(pluginName(plugins[1])).toBe("Fixture service");
    expect(pluginName(plugins[2])).toBe("p3.blank");
    expect(pluginName(plugins[3])).toBe("p4.missing");
  });
  it("PN-2 rows", () => {
    const h = render();
    const r = [...h.querySelectorAll("li.plugin-row")].map(li => li.querySelector("div")!);
    const text = r.map(d => d.textContent);
    expect(text[0]).toBe("Agent manager Runs managed agents.");
    expect(text[1]).toBe("Fixture service p2.fixture");
    expect(r[1].querySelector(".hint")!.textContent).toBe(" p2.fixture");
    expect(text[2]).toBe("p3.blank");
    expect(text[3]).toBe("p4.missing");
    expect(r[3].querySelector(".hint")).toBeNull();
    expect(text[4]).toBe("Twin p5.same");
    expect(text[5]).toBe("Twin p6.same");
    expect(r[6].querySelector("strong")!.textContent).toBe(long);
    expect(rows(h)["Fixture service"]).toBeDefined();
  });
  it("L-3 explains what disabling managed agents keeps", () => {
    const h = render();
    const row = h.querySelector("li.plugin-row")!;
    act(() => { [...row.querySelectorAll("button")].find(b => b.textContent === "Disable")!.click(); });
    expect(document.querySelector("dialog > p")?.textContent).toBe("Managed agents stop. Conversations and history are kept.");
  });
  it.each([
    ["teamup.session-manager", undefined, undefined],
    ["teamup.discord-bridge", undefined, undefined],
    ["third-party.named", "Named plugin", undefined],
    ["third-party.unnamed", "   ", "third-party.unnamed"],
  ])("shows the Disable context for %s only when its ID is its name", (id, display_name, context) => {
    const h = render([plugin(id, {display_name})]);
    act(() => { [...h.querySelectorAll<HTMLButtonElement>("li.plugin-row button")].find(b => b.textContent === "Disable")!.click(); });
    const dialog = document.querySelector("dialog[open]")!;
    expect(dialog.querySelector(".ui-dialog-context")?.textContent).toBe(context);
  });
  it("PN-3 dialog titles", () => {
    const h = render();
    const row = h.querySelectorAll("li.plugin-row")[1];
    const click = (label: string) => act(() => { [...row.querySelectorAll("button")].find(b => b.textContent === label)!.click(); });
    click("Disable");
    expect(document.body.textContent).toContain("Disable Fixture service?");
    expect(document.body.textContent).toContain("It stops until you enable it again. Room history is kept.");
    act(() => { [...document.querySelectorAll("button")].find(b => b.textContent === "Cancel")?.click(); });
    click("Remove");
    expect(document.body.textContent).toContain("Remove Fixture service?");
  });
});
