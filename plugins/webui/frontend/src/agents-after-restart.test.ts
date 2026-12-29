import {createElement} from "react";
import {renderToStaticMarkup} from "react-dom/server";
import {describe, expect, it, vi} from "vitest";
import {AgentsAfterRestartControl, AgentsAfterRestartStore} from "./agents-after-restart";
import {HTTPError, type RoomTransport} from "./transport";
import {ConfigSettingsStore} from "./config-settings";
import {serverTextFn} from "./failure";
import {words} from "./words";

const document = (plugin: unknown, revision = "r1") => ({revision, entries: [], plugins: {"teamup.session-manager": plugin}});
const policy = (value: unknown, revision?: string) => document({restart_policy: {default: value}}, revision);
const transport = (answers: unknown[]) => ({fetchJSON: vi.fn(async () => {
  const answer = answers.shift(); if (answer instanceof Error) throw answer; return answer;
})}) as unknown as RoomTransport;
// the value is read from the page's one configuration document; Retry is the shared read.
const build = (wire: RoomTransport) => new AgentsAfterRestartStore(wire, new ConfigSettingsStore(wire));
const markup = (store: AgentsAfterRestartStore) => renderToStaticMarkup(createElement(AgentsAfterRestartControl, {store}));
const text = (store: AgentsAfterRestartStore) => markup(store).replace(/<[^>]*>/g, "").replaceAll("&quot;", '"').replaceAll("&#x27;", "'");

describe("the agents-after-restart select", () => {
  it.each([
    ["last_state", "Restart agents that were running"],
    ["on", "Start all agents"],
    ["off", "Leave all agents stopped"]
  ])("shows %s selected among the three choices", async (value, label) => {
    const store = build(transport([policy(value)])); await store.load();
    const html = markup(store);
    expect(html).toMatch(new RegExp(`<option value="${value}" selected="">${label}</option>`));
    expect(text(store)).toContain("Restart agents that were runningStart all agentsLeave all agents stopped");
  });
  it("saves a choice at once with the revision read, then shows the value read back", async () => {
    const wire = transport([policy("last_state", "r1"), {}, policy("off", "r2")]);
    const store = build(wire); await store.load();
    await store.save("off");
    expect(wire.fetchJSON).toHaveBeenNthCalledWith(2, "/api/v1/config/plugins/teamup.session-manager", expect.objectContaining({method: "PUT",
      body: JSON.stringify({expected_revision: "r1", values: {restart_policy: {default: "off"}}})}));
    expect(store.current()).toMatchObject({kind: "value", value: "off", revision: "r2", saving: false});
    expect(markup(store)).toMatch(/<option value="off" selected="">/);
  });
  it("is disabled while saving", async () => {
    let finish!: (value: unknown) => void;
    const answers: unknown[] = [policy("on")];
    const wire = {fetchJSON: vi.fn(async () => answers.length ? answers.shift() : new Promise((resolve) => { finish = resolve; }))} as unknown as RoomTransport;
    const store = build(wire); await store.load();
    const saving = store.save("off");
    expect(markup(store)).toMatch(/<select[^>]*disabled=""/);
    finish({}); answers.push(policy("off", "r2"));
    await saving.catch(() => undefined);
  });
  it.each([{}, {plugins: {}}, {plugins: {"teamup.webui": {}}}])("omits the restart row without the Agent manager section, %j", async (config) => {
    const wire = transport([{revision: "r1", entries: [], ...config}]);
    const store = build(wire); await store.load();
    expect(markup(store)).toBe("");
    await store.save("off");
    expect(wire.fetchJSON).toHaveBeenCalledTimes(1);
  });
  it.each([document({}), document({restart_policy: {}}), document({restart_policy: null})])("shows what the room runs when the setting is absent, %j", async (config) => {
    const store = build(transport([config])); await store.load();
    expect(markup(store)).toMatch(/<option value="last_state" selected="">/);
  });
  it("shows a stored value it does not offer as it is, never a guess", async () => {
    const store = build(transport([policy("fast")])); await store.load();
    expect(markup(store)).toContain('<option value="" disabled="" selected="">&quot;fast&quot;</option>');
  });
});

describe("save failures", () => {
  it.each(["config_edited", "config_stale"])("a 409 %s reloads the configuration and says the setting changed elsewhere", async (code) => {
    const store = build(transport([policy("last_state", "r1"), new HTTPError(409, {error: {code}}), policy("on", "r5")]));
    await store.load(); await store.save("off");
    expect(store.current()).toMatchObject({kind: "value", value: "on", revision: "r5", notice: {text: words("agentsAfterRestart.changedElsewhere")}});
    expect(text(store)).toContain("This setting changed elsewhere. It now shows the current value.");
  });
  it("a 422 keeps the previous value and shows the first problem line", async () => {
    const store = build(transport([policy("on"), new HTTPError(422, {error: {code: "config_invalid"}, problems: ["plugins/teamup.session-manager.json: restart_policy: bad", "second"]})]));
    await store.load(); await store.save("off");
    expect(store.current()).toMatchObject({value: "on", saving: false, notice: {tone: "error", text: words("agentsAfterRestart.saveFailed", {reason: "plugins/teamup.session-manager.json: restart_policy: bad"})}});
    expect(markup(store)).toMatch(/<option value="on" selected="">/);
  });
  it("a save that worked is not reported as failed when the read-back fails: the read error shows with Retry, and Retry shows the saved value", async () => {
    const store = build(transport([policy("on"), {}, new HTTPError(500, {}), policy("off", "r2")]));
    await store.load(); await store.save("off");
    expect(text(store)).toContain("Couldn't load restart behavior");
    expect(text(store)).not.toContain("Couldn't save");
    await store.load();
    expect(store.current()).toMatchObject({kind: "value", value: "off", saving: false, notice: undefined});
  });
  it("any other failure shows the error text", async () => {
    const store = build(transport([policy("on"), new HTTPError(500, {})]));
    await store.load(); await store.save("off");
    expect(text(store)).toContain(`Couldn't save: ${serverTextFn()}`);
  });
  it("keeps the read error and retry, then recovers to the latest value", async () => {
    const store = build(transport([new HTTPError(500, {}), policy("on")])); await store.load();
    expect(text(store)).toContain(`Couldn't load restart behavior${serverTextFn()}Retry`);
    await store.load();
    expect(markup(store)).toMatch(/<option value="on" selected="">/);
  });
});
