import {createElement} from "react";
import {renderToStaticMarkup} from "react-dom/server";
import {describe, expect, it, vi} from "vitest";
import {AgentsAfterRestartControl, AgentsAfterRestartStore} from "./agents-after-restart";
import {HTTPError, type RoomTransport} from "./transport";
import {serverText} from "./failure";

const change = "Change it in plugins/teamup.session-manager.json.";
const document = (plugin: unknown) => ({entries: [], plugins: {"teamup.session-manager": plugin}});
const transport = (answers: unknown[]) => ({fetchJSON: vi.fn(async () => {
  const answer = answers.shift(); if (answer instanceof Error) throw answer; return answer;
})}) as unknown as RoomTransport;
const markup = (store: AgentsAfterRestartStore) => renderToStaticMarkup(createElement(AgentsAfterRestartControl, {store}));
const line = (store: AgentsAfterRestartStore) => markup(store).replace(/<[^>]*>/g, "").replaceAll("&quot;", '"').replaceAll("&#x27;", "'");

describe("read-only host restart policy", () => {
  it.each([
    ["off", "Keep agents stopped"],
    ["last_state", "Restart agents that were running"],
    ["on", "Restart all unpaused agents"]
  ])("shows the current label for %s with no write control", async (value, label) => {
    const wire = transport([document({restart_policy: {default: value}})]);
    const store = new AgentsAfterRestartStore(wire); await store.load();
    expect(line(store)).toBe(`Managed agentsAfter the server restarts${label}. ${change}`);
    expect(markup(store)).not.toMatch(/radiogroup|type="radio"|\(default\)/);
    expect("save" in store).toBe(false);
    expect(wire.fetchJSON).toHaveBeenCalledExactlyOnceWith("/api/v1/config");
  });
  it.each([{}, {plugins: {}}, document({}), document({restart_policy: {}}), document({restart_policy: "fast"}), document({restart_policy: null})])("shows absence without guessing a default for %j", async (config) => {
    const store = new AgentsAfterRestartStore(transport([config])); await store.load();
    expect(line(store)).toBe(`Managed agentsAfter the server restartsNot set. ${change}`);
  });
  it.each([
    ["fast", '"fast"'], [17, "17"], [null, "null"], [false, "false"], [{mode: "fast"}, '{"mode":"fast"}']
  ])("renders literal JSON %j without an edit action", async (value, literal) => {
    const store = new AgentsAfterRestartStore(transport([document({restart_policy: {default: value}})])); await store.load();
    expect(line(store)).toBe(`Managed agentsAfter the server restarts${literal}. ${change}`);
    expect(markup(store)).not.toContain("Choose a value to replace it");
  });
  it("keeps the read error and retry then recovers to the latest line", async () => {
    const wire = transport([new HTTPError(500, {}), document({restart_policy: {default: "on"}})]);
    const store = new AgentsAfterRestartStore(wire); await store.load();
    expect(line(store)).toContain(`Couldn't load restart behavior${serverText}Try again`);
    expect(line(store)).not.toContain("Not set");
    await store.load();
    expect(line(store)).toBe(`Managed agentsAfter the server restartsRestart all unpaused agents. ${change}`);
    expect(wire.fetchJSON).toHaveBeenNthCalledWith(2, "/api/v1/config");
  });
});
