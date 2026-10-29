// @vitest-environment jsdom
import { describe, expect, it, vi } from "vitest";
import { RuntimeController } from "./runtime";
import type { RoomTransport } from "./transport";
import type { PluginStatus } from "./types";
const plugin = { plugin_id: "teamup.session-manager", enabled: false, component_kind: "service", enablement_revision: 7 } as PluginStatus;
function setup() { const fetchJSON = vi.fn(async () => ({ plugins: [plugin] })); const later = vi.fn(() => 1), cancelLater = vi.fn(); const controller = new RuntimeController({ fetchJSON, later, cancelLater } as unknown as RoomTransport); return { controller, fetchJSON, later, cancelLater }; }
describe("plugin administration remains on plugin routes", () => {
    it("loads only plugins, polls while held and releases the timer", async () => { const { controller, fetchJSON, later, cancelLater } = setup(); const release = controller.retain(); await vi.waitFor(() => expect(controller.current().loaded).toBe(true)); expect(fetchJSON.mock.calls).toEqual([["/api/v1/plugins"]]); expect(later).toHaveBeenCalledOnce(); release(); expect(cancelLater).toHaveBeenCalledWith(1); expect(controller.current().open).toBe(false); controller.stop(); });
    it("uses revisioned enablement and existing lifecycle routes", async () => { const { controller, fetchJSON } = setup(); await controller.open(); await controller.pluginEnable(plugin); expect(fetchJSON.mock.calls.some(call => (call as unknown[])[0] === `/api/v1/plugins/${plugin.plugin_id}/enablement`)).toBe(true); await controller.pluginAction(plugin.plugin_id, "restart"); expect(fetchJSON.mock.calls.some(call => (call as unknown[])[0] === `/api/v1/plugins/${plugin.plugin_id}:restart`)).toBe(true); controller.stop(); });
    it("refuses actions on client plugins", async () => { const { controller } = setup(); await expect(controller.pluginEnable({ ...plugin, component_kind: "client" })).rejects.toThrow("Client plugins"); controller.stop(); });
    it("drops a plugin response after teardown", async () => { const { controller, fetchJSON } = setup(); let resolve!: (value: unknown) => void; fetchJSON.mockImplementationOnce(() => new Promise(done => { resolve = done as typeof resolve; })); const pending = controller.open(); controller.stop(); resolve({ plugins: [plugin] }); await pending; expect(controller.current().plugins).toEqual([]); });
});
