import {expect, test} from "@playwright/test";
import {writeFileSync} from "node:fs";
import {join} from "node:path";
import {PluginPageRoom, openPlugins, productRoot} from "./pluginpage-fixture";
import type {ReleaseMode} from "./pluginpage-release-server";

let room: PluginPageRoom;
test.beforeEach(async ({}, info) => {
  room = new PluginPageRoom(`pp-${info.project.name}-${info.testId.replace(/[^\w-]/g, "_")}`, productRoot);
  await room.setup();
});
test.afterEach(async () => {
  if (!room) return;
  writeFileSync(join(room.evidence, "release-requests.json"), JSON.stringify(room.release?.requests, null, 2));
  await room.cleanup();
});
for (const mode of ["none", "down", "rate-limited", "available"] as ReleaseMode[]) {
  test(`A-1 ${mode}: release status and usable installed actions`, async ({page}) => {
    room.release!.mode = mode;
    const panel = await openPlugins(page, room);
    const webui = panel.locator(".plugin-row").filter({has: page.getByText("Web UI", {exact: true})});
    const manager = panel.locator(".plugin-row").filter({has: page.getByText("Managed agents", {exact: true})});
    await expect(webui).toBeVisible(); await expect(manager).toBeVisible();
    await expect(webui.getByRole("button", {name: "Turn off", exact: true})).toHaveCount(0);
    await expect(webui.getByRole("button", {name: "Remove", exact: true})).toHaveCount(0);
    if (mode === "none") await expect(panel.getByRole("status").filter({hasText: "No Teamup releases are available yet."})).toBeVisible();
    else if (mode === "down" || mode === "rate-limited") {
      const line = panel.getByRole("status").filter({hasText: "Couldn't check for Teamup releases."});
      await expect(line).toBeVisible(); room.release!.mode = "available";
      await line.getByRole("button", {name: "Retry", exact: true}).click();
      await expect(webui.getByRole("button", {name: "Update to 0.2.0", exact: true})).toBeVisible();
    } else await expect(webui.getByRole("button", {name: "Update to 0.2.0", exact: true})).toBeVisible();
    await expect(manager.getByRole("button", {name: "Remove", exact: true})).toBeEnabled();
    await manager.getByRole("button", {name: "Turn on", exact: true}).click();
    await expect(manager.getByRole("button", {name: "Turn off", exact: true})).toBeEnabled();
    await manager.getByRole("button", {name: "Turn off", exact: true}).click();
    const confirmation = page.getByRole("dialog", {name: "Turn off Managed agents?", exact: true});
    await confirmation.getByRole("button", {name: "Turn off", exact: true}).click();
    await expect(manager.getByRole("button", {name: "Turn on", exact: true})).toBeEnabled();
    if (test.info().project.name === "phone") {
      for (const button of await manager.getByRole("button").all()) {const box = await button.boundingBox(); expect(box?.height).toBeGreaterThanOrEqual(44);}
      const bodyWidth = await page.evaluate(() => document.documentElement.scrollWidth);
      expect(bodyWidth).toBeLessThanOrEqual(390);
    }
  });
}
test("A-3 protected project displays command-line note and refuses release installation", async ({page}) => {
  room.teamup("protect"); room.release!.mode = "available";
  const panel = await openPlugins(page, room);
  await expect(panel.getByText("Updates for this project come from the command line.", {exact: true})).toHaveCount(2);
  await expect(panel.getByRole("button", {name: /^Update to /})).toHaveCount(0);
  await expect(panel.getByRole("heading", {name: "Available", exact: true})).toHaveCount(0);
  const op = await room.operator();
  try {
    const before = room.release!.requests.length;
    const refused = await room.coreCall<{error: {code: string; message: string}}>("POST", "/v1/plugin-releases:install", {plugin_id: "teamup.session-manager", version: "0.2.0", idempotency_key: "protected-test"}, op);
    expect(refused.status).toBe(409); expect(refused.body.error.code).toBe("project_protected");
    expect(room.release!.requests.length, "protected install downloads nothing").toBe(before);
  } finally {await room.coreCall("DELETE", "/v1/session", undefined, op);}
});
