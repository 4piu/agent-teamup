import {expect, test} from "@playwright/test";
import {readFileSync, writeFileSync} from "node:fs";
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
    if (mode !== "none") {
      await expect(panel.getByRole("heading", {name: "Available", exact: true})).toBeVisible();
      const available = panel.locator(".plugin-row").filter({has: page.getByText("Discord bridge", {exact: true})});
      await expect(available.getByRole("combobox", {name: "Version", exact: true})).toHaveValue("0.2.0");
      await expect(available.getByRole("button", {name: "Install", exact: true})).toBeEnabled();
    }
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

test("A-5 lost install answer: manual Retry reuses the request and selects once", async ({page}) => {
  test.skip(test.info().project.name === "phone", "A-5 is a desktop real-server fault journey");
  room.release!.mode = "available";
  const requests: unknown[] = [];
  let lost = false, firstResult: unknown;
  const proxy = await room.protocolMismatchLauncher(false, async (incoming, outgoing, body) => {
    if (incoming.method !== "POST" || incoming.url !== "/v1/plugin-releases:install") return false;
    requests.push(JSON.parse(body));
    if (lost) return false;
    lost = true;
    const actual = room.coreCall("POST", incoming.url, JSON.parse(body), undefined,
      {Authorization: String(incoming.headers.authorization ?? "")});
    let finished = false;
    void actual.then(result => {firstResult = result; finished = true;});
    await expect.poll(() => finished || room.release!.requests.some(r => r.path.endsWith(".tar.gz"))).toBe(true);
    outgoing.destroy();
    room.release!.resumeDownloads();
    await actual; return true;
  });
  try {
    const panel = await openPlugins(page, room, proxy.launchURL, proxy.output);
    const manager = panel.locator(".plugin-row").filter({has: page.getByText("Managed agents", {exact: true})});
    const before = JSON.parse(readFileSync(join(room.project, ".teamup/toolchain.json"), "utf8"));
    room.release!.holdDownloads();
    await manager.getByRole("button", {name: "Update to 0.2.0", exact: true}).click();
    const confirm = page.getByRole("dialog", {name: "Update Managed agents to 0.2.0?", exact: true});
    await confirm.getByRole("button", {name: "Update", exact: true}).click();
    const failure = panel.getByRole("alert").filter({hasText: "This change may have finished. Check the version shown before trying again."});
    await expect(failure).toBeVisible();
    await expect.poll(() => firstResult).toMatchObject({status: 200});
    expect(requests).toHaveLength(1);
    await failure.getByRole("button", {name: "Retry", exact: true}).click();
    await expect.poll(() => requests.length).toBe(2);
    expect(requests[1]).toEqual(requests[0]);
    await expect(failure).toHaveCount(0);
    const after = JSON.parse(readFileSync(join(room.project, ".teamup/toolchain.json"), "utf8"));
    expect(after.plugins["teamup.session-manager"].version).toBe("0.2.0");
    expect(after.plugin_revisions["teamup.session-manager"]).toBe(before.plugin_revisions["teamup.session-manager"] + 1);
    writeFileSync(join(room.evidence, "lost-answer.json"), JSON.stringify({requests, firstResult,
      before: before.plugin_revisions, after: after.plugin_revisions}, null, 2));
  } finally {await proxy.close();}
});
