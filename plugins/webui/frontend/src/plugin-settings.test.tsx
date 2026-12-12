// @vitest-environment jsdom
import {act, useSyncExternalStore} from "react";
import {createRoot} from "react-dom/client";
import {renderToStaticMarkup} from "react-dom/server";
import {expect, it, vi} from "vitest";
import {ConfigReload} from "./config-settings-ui";
import {ConfigSettingsStore, type ConfigDocument, type ConfigEdit, type PluginSetting} from "./config-settings";
import {PluginSettingsForm} from "./plugin-settings";
import type {RoomTransport} from "./transport";

const pluginID = "example.service";
const initial: PluginSetting[] = [
  {key: "timeout", title: "Start timeout", description: "Time to start.", kind: "integer", unit: "duration_ms", value: 120000, default: 120000},
  {key: "limit", title: "Item limit", description: "Items to show.", kind: "integer", unit: "count", value: 200, default: 200},
];

it("uses the confirmed header Reload revision for every open plugin draft", async () => {
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  vi.useFakeTimers();
  const host = document.createElement("div");
  document.body.append(host);
  const root = createRoot(host);
  const section = {short: "service", file: "plugin.service.json", entries: initial};
  let config: ConfigDocument = {
    revision: "before", templates: {}, plugins: {}, entries: [], problems: [], files_edited: true,
    plugin_settings: {[pluginID]: section},
  };
  const writes: ConfigEdit[] = [];
  const fetchJSON = async (path: string, init?: RequestInit) => {
    if (path === "/api/v1/config") return config;
    if (path === "/api/v1/config:reload") {
      config = {...config, revision: "reloaded", files_edited: false};
      return {outcome: "applied", revision: config.revision, problems: []};
    }
    expect(path).toBe(`/api/v1/config/plugins/${pluginID}`);
    const body = JSON.parse(String(init?.body)) as ConfigEdit;
    writes.push(body);
    const previous = config.plugin_settings![pluginID];
    const entries = previous.entries.map(entry => Object.hasOwn(body.values, entry.key)
      ? {...entry, value: body.values[entry.key]} : entry);
    config = {...config, revision: `saved-${writes.length}`, plugin_settings: {[pluginID]: {...previous, entries}}};
    return {revision: config.revision};
  };
  const store = new ConfigSettingsStore({fetchJSON} as RoomTransport);
  function Settings() {
    const {document} = useSyncExternalStore(store.subscribe, store.current);
    return <>
      <header><ConfigReload store={store} /></header>
      {document && <PluginSettingsForm id="form" pluginID={pluginID} revision={document.revision}
        section={document.plugin_settings![pluginID]} store={store} />}
    </>;
  }
  const input = (title: string) => Array.from(host.querySelectorAll("label"))
    .find(label => label.textContent === title)!.control as HTMLInputElement;
  const edit = async (field: HTMLInputElement, value: string) => {
    await act(async () => {
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(field, value);
      field.dispatchEvent(new Event("input", {bubbles: true}));
    });
  };
  const save = (field: HTMLInputElement) => act(async () => {
    field.form!.dispatchEvent(new Event("submit", {bubbles: true, cancelable: true}));
  });
  try {
    await act(async () => root.render(<Settings />));
    const timeout = input("Start timeout");
    const limit = input("Item limit");
    await edit(timeout, "3");
    await edit(limit, "150");

    await act(async () => host.querySelector<HTMLButtonElement>("header button")!.click());
    expect(host.querySelector("header [role=status]")?.textContent).toBe("Reloaded.");
    expect([timeout.value, limit.value]).toEqual(["3", "150"]);

    await save(timeout);
    await save(limit);
    expect(writes).toEqual([
      {expected_revision: "reloaded", values: {timeout: 180000}},
      {expected_revision: "saved-1", values: {limit: 150}},
    ]);
    expect(host.textContent).not.toContain("Changed elsewhere");
  } finally {
    await act(async () => root.unmount());
    host.remove();
    vi.useRealTimers();
    vi.unstubAllGlobals();
  }
});


it("shows readable defaults for switches and leaves read-only defaults out", () => {
  const store = new ConfigSettingsStore({} as RoomTransport);
  const entries: PluginSetting[] = [
    {key: "first", title: "First switch", description: "Enabled initially.", kind: "boolean", value: false, default: true},
    {key: "second", title: "Second switch", description: "Disabled initially.", kind: "boolean", value: true, default: false},
    {key: "choice", title: "Startup policy", description: "Choose what starts.", kind: "other", value: {mode: "previous"}, default: {mode: "previous"}},
  ];
  const section = {short: "service", file: "plugin.service.json", entries};
  const document = new DOMParser().parseFromString(
    renderToStaticMarkup(<PluginSettingsForm id="form" pluginID={pluginID} revision="initial" section={section} store={store} />),
    "text/html",
  );
  expect([...document.querySelectorAll(".plugin-field .hint")].map(hint => hint.textContent)).toEqual([
    "Enabled initially. Default: On.",
    "Disabled initially. Default: Off.",
    "Change it with teamup config set.",
    "Choose what starts.",
  ]);
});
