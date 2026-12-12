import {expect, test} from "./csp-test";
import {readFileSync, writeFileSync} from "node:fs";
import {createHash} from "node:crypto";
import {join} from "node:path";
import {PluginPageRoom, openPlugins, productRoot} from "./pluginpage-fixture";
import type {ReleaseMode} from "./pluginpage-release-server";
import {pairFromTerminal} from "./auth-helpers";
import AxeBuilder from "./axe";
import {boundsFindings} from "./bounds";

let room: PluginPageRoom;
const updateTwoTabsTitle = "update services and terminal-owned Web UI with two tabs";
const lostInstallAnswerTitle = "lost install answer: manual Retry reuses the request and selects once";

test.beforeEach(async ({}, info) => {
  const updatesTwoTabs = info.title === updateTwoTabsTitle;
  const retriesLostInstallAnswer = info.title === lostInstallAnswerTitle;
  test.skip(info.project.name === "phone" && (updatesTwoTabs || retriesLostInstallAnswer), "desktop real-server journey");
  room = new PluginPageRoom(`pp-${info.project.name}-${info.testId.replace(/[^\w-]/g, "_")}`, productRoot);
  // Use local bundles so the first-party rows can offer release updates.
  await room.setup();
});

test(updateTwoTabsTitle, async ({page, context}) => {
  const actors = await room.startTwoWorkers();
  const before = room.nativeConversations();
  expect(before.map(row => row.member).sort()).toEqual([...actors.memberIDs].sort());
  room.release!.mode = "available";
  const panel = await openPlugins(page, room);
  await assertShippingAssets(page);
  const other = await context.newPage();
  await other.goto(page.url());
  await expect(other.locator(".connection")).toHaveAttribute("data-state", "connected");
  const initialClient = room.clientExecutables();
  writeFileSync(join(room.evidence, "initial-client.json"), JSON.stringify(initialClient, null, 2));
  expect(initialClient.some(p => p.executable.includes("/0.1.0-dev/") && p.executable.endsWith("teamup-webui"))).toBe(true);
  const manager = pluginRow(panel, page, "Agent manager");
  await expect(manager.getByRole("button", {name: "Update to 0.2.0", exact: true})).toBeVisible();
  await manager.getByRole("button", {name: "Update to 0.2.0", exact: true}).click();
  const dialog = page.getByRole("dialog", {name: "Update Agent manager to 0.2.0?", exact: true});
  await expect(dialog).toContainText("Restarting stops every managed agent. Work in progress is interrupted and isn't re-run. Agents set to run come back with their conversation; you may need to ask them to continue.");
  await expect(dialog).toContainText(/Idle: 2|Activity unknown: PP Agent/);
  room.release!.holdDownloads();
  try {
    await dialog.getByRole("button", {name: "Update", exact: true}).click();
    await expect(manager.locator(".plugin-state")).toHaveText("Updating…", {timeout: 1000});
    const actions = panel.locator(".plugin-row .plugin-actions").getByRole("button", {
      name: /^(Enable|Disable|Restart|Remove|Update to .+)$/,
    });
    await expect(actions.first()).toBeVisible();
    for (const button of await actions.all()) await expect(button).toBeDisabled();
  } finally {room.release!.resumeDownloads();}
  await expect(manager.getByText("Version 0.2.0", {exact: true})).toBeVisible();
  await room.expectWorkersRunning(actors.operator, actors.memberIDs);
  const afterManager = room.nativeConversations();
  expect(afterManager).toEqual(before);
  const webui = pluginRow(panel, page, "Web UI");
  await webui.getByRole("button", {name: "Update to 0.2.0", exact: true}).click();
  const clientDialog = page.getByRole("dialog", {name: "Update the Web UI to 0.2.0?", exact: true});
  await expect(clientDialog).toContainText("The update is installed now. This page keeps the current version until you stop teamup open in its terminal, start it again and reload this page.");
  await clientDialog.getByRole("button", {name: "Update", exact: true}).click();
  const terminalNote = "Update installed. Restart the page server, then reload.";
  // moved explanatory plugin notes behind the row's info button; keep
  // the exact notice oracle and reach it through the shipped interaction.
  await webui.getByRole("button", {name: "About Web UI", exact: true}).click();
  const aboutWebUI = page.getByRole("dialog", {name: "About Web UI", exact: true});
  await expect(aboutWebUI.getByText(terminalNote, {exact: true})).toBeVisible();
  await page.keyboard.press("Escape");
  await expect(aboutWebUI).toBeHidden();
  await expect(webui.getByText("Version 0.2.0", {exact: true})).toBeVisible();
  expect(room.clientExecutables()).toEqual(initialClient);
  for (const tab of [page, other]) await expect(tab.locator(".connection")).toHaveAttribute("data-state", "connected");
  await page.reload();
  await expect(page.getByText(terminalNote, {exact: true})).toHaveCount(0);
  await room.stopClient(); await room.launchClient();
  await pairFromTerminal(page, room.launchURL, () => room.browserOutput);
  const restartedURL = page.url(); await page.reload(); await other.goto(restartedURL); await other.reload();
  for (const tab of [page, other]) await expect(tab.locator(".connection")).toHaveAttribute("data-state", "connected");
  const newClient = room.clientExecutables();
  expect(newClient.some(p => p.executable.includes("/0.2.0/") && p.executable.endsWith("teamup-webui"))).toBe(true);
  room.stopRoom(); room.startRoom();
  const operator = await room.operator(); await room.expectWorkersRunning(operator, actors.memberIDs);
  expect(room.clientExecutables()).toEqual(newClient);
  const afterRestart = await room.coreCall<{plugins: PluginWire[]}>("GET", "/v1/plugins", undefined, operator);
  expect(afterRestart.body.plugins.find(p => p.plugin_id === "teamup.session-manager")).toMatchObject({observed_version: "0.2.0", enabled: true});
  for (const tab of [page, other]) await expect(tab.locator(".connection")).toHaveAttribute("data-state", "connected");
  writeFileSync(join(room.evidence, "update-lifecycle.json"), JSON.stringify({before, afterManager, initialClient, newClient, afterRestart: afterRestart.body}, null, 2));
});

test("update dots clear after install on desktop and phone", async ({page}, info) => {
  room.release!.mode = "available";
  await pairFromTerminal(page, room.launchURL, () => room.browserOutput);
  await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
  const phone = info.project.name === "phone";
  const entry = page.getByRole("button", {name: phone ? "More, update available" : "Settings, update available", exact: true});
  await expect(entry).toBeVisible();
  await expectDotInside(entry, entry.locator(".update-dot-button"));

  if (phone) {
    await entry.click();
    const item = page.getByRole("menuitem", {name: "Settings, update available", exact: true});
    await expect(item).toBeVisible();
    await expectDotAfterLabel(item, item.locator(".update-dot-tab"));
    expect(await boundsFindings(page, "plugin-status phone More update dot", ".topbar, .more-menu")).toEqual([]);
    expect((await new AxeBuilder({page}).options({resultTypes: ["violations"]}).include(".topbar, .more-menu").analyze()).violations).toEqual([]);
    await info.attach("plugin-status-phone-more-with-dot.png", {body: await page.screenshot(), contentType: "image/png"});
    await item.click();
  } else await entry.click();

  const panel = page.getByRole("dialog", {name: "Settings", exact: true});
  const plugins = panel.getByRole("tab", {name: "Plugins, update available", exact: true});
  await expect(plugins).toBeVisible();
  await expectDotAfterLabel(plugins, plugins.locator(".update-dot-tab"));
  await plugins.click();
  expect(await boundsFindings(page, `plugin-status ${info.project.name} Settings update dot`, ".topbar, .settings-panel")).toEqual([]);
  expect((await new AxeBuilder({page}).options({resultTypes: ["violations"]}).include(".topbar, .settings-panel").analyze()).violations).toEqual([]);
  await info.attach(`plugin-status-${info.project.name}-settings-with-dot.png`, {body: await page.screenshot(), contentType: "image/png"});

  const manager = pluginRow(panel, page, "Agent manager");
  await manager.getByRole("button", {name: "Update to 0.2.0", exact: true}).click();
  const confirm = page.getByRole("dialog", {name: "Update Agent manager to 0.2.0?", exact: true});
  await confirm.getByRole("button", {name: "Update", exact: true}).click();
  await expect(manager.getByText("Version 0.2.0", {exact: true})).toBeVisible();

  const webui = pluginRow(panel, page, "Web UI");
  await webui.getByRole("button", {name: "Update to 0.2.0", exact: true}).click();
  const webuiConfirm = page.getByRole("dialog", {name: "Update the Web UI to 0.2.0?", exact: true});
  await webuiConfirm.getByRole("button", {name: "Update", exact: true}).click();
  await expect(webui.getByText("Version 0.2.0", {exact: true})).toBeVisible();
  await expect(panel.getByRole("tab", {name: "Plugins", exact: true})).toBeVisible();
  await expect(panel.locator(".update-dot")).toHaveCount(0);
  await panel.getByRole("button", {name: "Close", exact: true}).click();

  const cleared = page.locator(".topbar").getByRole("button", {name: phone ? "More" : "Settings", exact: true});
  await expect(cleared).toBeVisible();
  await expect(cleared.locator(".update-dot")).toHaveCount(0);
  if (phone) {
    await cleared.click();
    const item = page.getByRole("menuitem", {name: "Settings", exact: true});
    await expect(item).toBeVisible();
    await expect(item.locator(".update-dot")).toHaveCount(0);
  }
  await info.attach(`plugin-status-${info.project.name}-dot-cleared.png`, {body: await page.screenshot(), contentType: "image/png"});
});

type PluginWire = {plugin_id: string; observed_version?: string; enabled: boolean; runtime_state?: string; running_version?: string;
  service_availability?: string; last_failure?: string; runtime_reason?: string; enablement_revision?: number};
function pluginRow(panel: import("@playwright/test").Locator, page: import("@playwright/test").Page, name: string) {
  return panel.locator(".plugin-row").filter({has: page.getByText(name, {exact: true})});
}
async function expectDotInside(owner: import("@playwright/test").Locator, dot: import("@playwright/test").Locator) {
  const [ownerBox, dotBox] = await Promise.all([owner.boundingBox(), dot.boundingBox()]);
  expect(ownerBox).not.toBeNull(); expect(dotBox).not.toBeNull();
  expect(dotBox!.width).toBeCloseTo(8, 0); expect(dotBox!.height).toBeCloseTo(8, 0);
  expect(dotBox!.x).toBeGreaterThanOrEqual(ownerBox!.x); expect(dotBox!.y).toBeGreaterThanOrEqual(ownerBox!.y);
  expect(dotBox!.x + dotBox!.width).toBeLessThanOrEqual(ownerBox!.x + ownerBox!.width);
  expect(dotBox!.y + dotBox!.height).toBeLessThanOrEqual(ownerBox!.y + ownerBox!.height);
}
async function expectDotAfterLabel(owner: import("@playwright/test").Locator, dot: import("@playwright/test").Locator) {
  const [ownerBox, dotBox, labelBox] = await Promise.all([owner.boundingBox(), dot.boundingBox(), dot.evaluate(element => {
    const label = [...element.parentNode!.childNodes].filter(node => node.nodeType === Node.TEXT_NODE && node.textContent?.trim()).at(-1);
    if (!label) return null;
    const range = document.createRange(); range.selectNodeContents(label);
    const box = range.getBoundingClientRect();
    let centerY = box.y + box.height / 2;
    if (element.parentElement!.matches(".ui-menu-label")) {
      // The inline range includes space above and below the painted letters.
      // Measure the text ink relative to the same baseline as the inline dot.
      const baselineMarker = document.createElement("span");
      baselineMarker.style.cssText = "display:inline-block;width:0;height:0;vertical-align:baseline";
      element.before(baselineMarker);
      const baseline = baselineMarker.getBoundingClientRect().y;
      baselineMarker.remove();
      const style = getComputedStyle(element.parentElement!);
      const canvas = document.createElement("canvas").getContext("2d")!;
      canvas.font = `${style.fontStyle} ${style.fontWeight} ${style.fontSize} ${style.fontFamily}`;
      const ink = canvas.measureText(label.textContent!.trim());
      centerY = baseline + (ink.actualBoundingBoxDescent - ink.actualBoundingBoxAscent) / 2;
    }
    return {right: box.right, centerY};
  })]);
  expect(ownerBox).not.toBeNull(); expect(dotBox).not.toBeNull(); expect(labelBox).not.toBeNull();
  expect(await dot.evaluate(node => node.parentNode !== null && [...node.parentNode.childNodes].indexOf(node) > 0), "the dot follows its label in the rendered row").toBe(true);
  expect(dotBox!.width).toBeCloseTo(8, 0); expect(dotBox!.height).toBeCloseTo(8, 0);
  expect(dotBox!.x - labelBox!.right).toBeCloseTo(6, 0);
  expect(Math.abs(dotBox!.y + dotBox!.height / 2 - labelBox!.centerY)).toBeLessThanOrEqual(1);
}
async function assertShippingAssets(page: import("@playwright/test").Page): Promise<void> {
  for (const name of ["app.js", "app.css"]) {
    const source = page.locator(name.endsWith("js") ? "script[src]" : 'link[rel="stylesheet"]');
    const path = await source.first().getAttribute(name.endsWith("js") ? "src" : "href");
    expect(path).toBeTruthy();
    const response = await page.request.get(new URL(path!, page.url()).href);
    expect(response.status()).toBe(200);
    expect(createHash("sha256").update(await response.body()).digest("hex"), `served ${name} matches committed shipping asset`).toBe(
      createHash("sha256").update(readFileSync(join(productRoot, "assets", name))).digest("hex"));
  }
}
test.afterEach(async () => {
  if (test.info().status === "skipped" || !room) return;
  writeFileSync(join(room.evidence, "release-requests.json"), JSON.stringify(room.release?.requests, null, 2));
  await room.cleanup();
});
for (const mode of ["none", "down", "rate-limited", "available"] as ReleaseMode[]) {
  test(`${mode}: release status and usable installed actions`, async ({page}) => {
    room.release!.mode = mode;
    const panel = await openPlugins(page, room);
    const webui = panel.locator(".plugin-row").filter({has: page.getByText("Web UI", {exact: true})});
    const manager = panel.locator(".plugin-row").filter({has: page.getByText("Agent manager", {exact: true})});
    await expect(webui).toBeVisible(); await expect(manager).toBeVisible();
    await expect(webui.getByRole("button", {name: "Disable", exact: true})).toHaveCount(0);
    await expect(webui.getByRole("button", {name: "Remove", exact: true})).toHaveCount(0);
    if (mode === "none") await expect(panel.getByRole("status").filter({hasText: "No Teamup releases are available yet."})).toBeVisible();
    else if (mode === "down" || mode === "rate-limited") {
      const line = panel.getByRole("status").filter({hasText: "Couldn't check for Teamup releases."});
      await expect(line).toBeVisible(); room.release!.mode = "available";
      await line.getByRole("button", {name: "Retry", exact: true}).click();
      await expect(webui.getByRole("button", {name: "Update to 0.2.0", exact: true})).toBeVisible();
    } else await expect(webui.getByRole("button", {name: "Update to 0.2.0", exact: true})).toBeVisible();
    await expect(manager.getByRole("button", {name: "Remove", exact: true})).toBeEnabled();
    await manager.getByRole("button", {name: "Enable", exact: true}).click();
    await expect(manager.getByRole("button", {name: "Disable", exact: true})).toBeEnabled();
    await manager.getByRole("button", {name: "Disable", exact: true}).click();
    const confirmation = page.getByRole("dialog", {name: "Disable Agent manager?", exact: true});
    await expect(confirmation.getByText("Managed agents stop. Conversations and history are kept.", {exact: true})).toBeVisible();
    await confirmation.getByRole("button", {name: "Disable", exact: true}).click();
    await expect(manager.getByRole("button", {name: "Enable", exact: true})).toBeEnabled();
    if (test.info().project.name === "phone") {
      for (const button of await panel.locator(".plugin-row button").all()) {const box = await button.boundingBox(); expect(box?.height).toBeGreaterThanOrEqual(44);}
      const bodyWidth = await page.evaluate(() => document.documentElement.scrollWidth);
      expect(bodyWidth).toBeLessThanOrEqual(390);
    }
  });
}
test("every project offers releases: no protection field, no command-line note, install not refused", async ({page}) => {
  room.release!.mode = "available";
  const panel = await openPlugins(page, room);
  await expect(panel.getByText("Updates for this project come from the command line.", {exact: true})).toHaveCount(0);
  await expect(panel.getByRole("button", {name: /^Update to /}).first()).toBeVisible();
  const op = await room.operator();
  try {
    const read = await room.coreCall<Record<string, unknown>>("GET", "/v1/plugin-releases", undefined, op);
    expect(read.status).toBe(200);
    expect(Object.keys(read.body).sort(), "the answer has exactly releases_state and plugins").toEqual(["plugins", "releases_state"]);
    const before = room.release!.requests.length;
    const install = await room.coreCall<{error?: {code: string}}>("POST", "/v1/plugin-releases:install", {plugin_id: "teamup.session-manager", version: "0.2.0", idempotency_key: "noprotect-test"}, op);
    expect(install.status, "the install is never refused for protection").not.toBe(409);
    expect(install.body.error?.code).not.toBe("project_protected");
    expect(room.release!.requests.length, "the install fetched the release").toBeGreaterThan(before);
  } finally {await room.coreCall("DELETE", "/v1/session", undefined, op);}
});

test(lostInstallAnswerTitle, async ({page}) => {
  test.skip(test.info().project.name === "phone", "exercises the desktop real-server fault journey");
  room.release!.mode = "available";
  const requests: unknown[] = [];
  let lost = false, firstResult: unknown, pluginReads = 0;
  const proxy = await room.protocolMismatchLauncher(false, async (incoming, outgoing, body) => {
    if (incoming.method === "GET" && incoming.url === "/v1/plugins") pluginReads++;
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
    const manager = panel.locator(".plugin-row").filter({has: page.getByText("Agent manager", {exact: true})});
    const before = JSON.parse(readFileSync(join(room.project, ".teamup/toolchain.json"), "utf8"));
    const readsBefore = pluginReads;
    room.release!.holdDownloads();
    await expect(manager.getByRole("button", {name: "Update to 0.2.0", exact: true})).toBeVisible();
    await manager.getByRole("button", {name: "Update to 0.2.0", exact: true}).click();
    const confirm = page.getByRole("dialog", {name: "Update Agent manager to 0.2.0?", exact: true});
    await confirm.getByRole("button", {name: "Update", exact: true}).click();
    const failure = panel.getByRole("alert").filter({hasText: "This change may have finished. Check the version shown before trying again."});
    await expect(failure).toBeVisible();
    await expect.poll(() => firstResult).toMatchObject({status: 200});
    expect(requests).toEqual([expect.objectContaining({
      plugin_id: "teamup.session-manager", version: "0.2.0", idempotency_key: expect.any(String),
    })]);
    expect(pluginReads, "lost answer rereads installed plugins").toBeGreaterThan(readsBefore);
    const replay = page.waitForResponse(r => r.request().method() === "POST" && new URL(r.url()).pathname.endsWith("/plugin-releases:install"));
    await failure.getByRole("button", {name: "Retry", exact: true}).click();
    await expect.poll(() => requests.length).toBe(2);
    expect(requests[1]).toEqual(requests[0]);
    expect(await (await replay).json()).toEqual((firstResult as {body: unknown}).body);
    await expect(failure).toHaveCount(0);
    expect(requests).toHaveLength(2);
    const after = JSON.parse(readFileSync(join(room.project, ".teamup/toolchain.json"), "utf8"));
    expect(after.plugins["teamup.session-manager"].version).toBe("0.2.0");
    expect(after.plugin_revisions["teamup.session-manager"]).toBe(before.plugin_revisions["teamup.session-manager"] + 1);
    writeFileSync(join(room.evidence, "lost-answer.json"), JSON.stringify({requests, firstResult,
      before: before.plugin_revisions, after: after.plugin_revisions}, null, 2));
  } finally {await proxy.close();}
});
