import {describe, expect, it} from "vitest";
import {runningVersionText, runtimeRowText} from "./runtime-ui";
import type {PluginStatus} from "./types";
const plugin = (patch: Partial<PluginStatus>) => ({plugin_id: "teamup.webui", component_kind: "client", enabled: true, ...patch}) as PluginStatus;
describe("Diagnostics card rows of a client plugin (CLIENTCARD B-1)", () => {
  it.each([
    [{runtime_state: "not_started"}],
    [{runtime_state: "running", running_version: "1.2.3"}],
    [{runtime_state: "stopped", pinned_version: "1.0.0", runtime_reason: "stop_unconfirmed"}],
    [{}]
  ] as Array<[Partial<PluginStatus>]>)("reads not applicable and Started from the terminal for %j", patch => {
    const client = plugin(patch);
    expect(runningVersionText(client)).toBe("not applicable");
    expect(runtimeRowText(client)).toBe("Started from the terminal");
  });
});
describe("Diagnostics card rows of a service plugin are unchanged (A-2)", () => {
  const service = (patch: Partial<PluginStatus>) => plugin({plugin_id: "teamup.session-manager", component_kind: "service", ...patch});
  it("follows the running version and reported state while running", () => {
    expect(runningVersionText(service({runtime_state: "running", running_version: "1.2.3"}))).toBe("1.2.3");
    expect(runningVersionText(service({runtime_state: "running"}))).toBe("unknown");
    expect(runtimeRowText(service({runtime_state: "running"}))).toBe("running");
  });
  it("falls back to the pinned version or not running, and to not started, when off", () => {
    expect(runningVersionText(service({runtime_state: "not_started", pinned_version: "1.0.0"}))).toBe("1.0.0");
    expect(runningVersionText(service({runtime_state: "not_started"}))).toBe("not running");
    expect(runtimeRowText(service({runtime_state: undefined}))).toBe("not started");
    expect(runtimeRowText(service({runtime_state: "failed", runtime_reason: "exited"}))).toBe("failed — exited");
    expect(runtimeRowText(service({runtime_reason: "stop_unconfirmed"}))).toBe("Stopping — the old process isn't confirmed gone, so nothing was started");
  });
});
