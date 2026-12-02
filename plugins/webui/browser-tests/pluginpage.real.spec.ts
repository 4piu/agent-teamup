import {expect, test} from "./csp-test";
import {cpSync, readFileSync, readlinkSync, renameSync, writeFileSync} from "node:fs";
import {createHash} from "node:crypto";
import {join} from "node:path";
import {PluginPageRoom, openPlugins, productRoot} from "./pluginpage-fixture";
import type {ReleaseMode} from "./pluginpage-release-server";
import {pairFromTerminal} from "./auth-helpers";

let room: PluginPageRoom;
test.beforeEach(async ({}, info) => {
  test.skip(info.project.name === "phone" && /^A-[245]/.test(info.title), "desktop real-server journey");
  room = new PluginPageRoom(`pp-${info.project.name}-${info.testId.replace(/[^\w-]/g, "_")}`, productRoot);
  const sourcePlugins = info.title.startsWith("A-2") ? ["webui", "session-manager"] : info.title.startsWith("A-4") ? ["webui", "session-manager", "discord-bridge"] : [];
  await room.setup(sourcePlugins);
});

test("A-2 update services and terminal-owned Web UI with two tabs", async ({page, context}) => {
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
  const manager = pluginRow(panel, page, "Managed agents");
  await expect(manager.getByRole("button", {name: "Update to 0.2.0", exact: true})).toBeVisible();
  await manager.getByRole("button", {name: "Update to 0.2.0", exact: true}).click();
  const dialog = page.getByRole("dialog", {name: "Update Managed agents to 0.2.0?", exact: true});
  await expect(dialog).toContainText("Restarting stops every managed agent's controller. Work in progress is interrupted and isn't re-run. Agents set to run come back with their conversation; you may need to ask them to continue.");
  await expect(dialog).toContainText(/Idle: 2|Activity unknown: PP Agent/);
  room.release!.holdDownloads();
  try {
    await dialog.getByRole("button", {name: "Update", exact: true}).click();
    await expect(manager.locator(".plugin-state")).toHaveText("Updating…", {timeout: 1000});
    for (const button of await panel.locator(".plugin-row button").all()) await expect(button).toBeDisabled();
  } finally {room.release!.resumeDownloads();}
  await expect(manager.getByText("Version 0.2.0", {exact: true})).toBeVisible();
  await room.expectWorkersRunning(actors.operator, actors.memberIDs);
  const afterManager = room.nativeConversations();
  expect(afterManager).toEqual(before);
  const bridge = pluginRow(panel, page, "Discord bridge");
  const bridgeAnswer = page.waitForResponse(r => r.request().method() === "POST" && new URL(r.url()).pathname.endsWith("/plugin-releases:install"));
  await bridge.getByRole("button", {name: "Install", exact: true}).click();
  const bridgeInstall = await (await bridgeAnswer).json() as {outcome: string; start_failure?: string};
  await expect(bridge.getByText("Version 0.2.0", {exact: true})).toBeVisible();
  const plugins = await room.coreCall<{plugins: PluginWire[]}>("GET", "/v1/plugins", undefined, actors.operator);
  const bridgeResult = plugins.body.plugins.find(p => p.plugin_id === "teamup.discord-bridge")!;
  expect(bridgeResult).toMatchObject({observed_version: "0.2.0", enabled: true});
  const bridgeOutcome = bridgeInstall.outcome;
  expect(["installed_and_started", "start_failed"]).toContain(bridgeOutcome);
  // PL-3 / page.md 18.5: display the bridge's own status, including startup failure.
  const bridgeState = bridgeResult.runtime_state === "running"
    ? bridgeResult.service_availability && bridgeResult.service_availability !== "ready" ? `On, ${bridgeResult.service_availability}` : "On"
    : `On, not running${bridgeResult.last_failure ? ` (${bridgeResult.last_failure})` : ""}${bridgeResult.runtime_reason ? ` — ${bridgeResult.runtime_reason}` : ""}`;
  await expect(bridge.locator(".plugin-state")).toHaveText(bridgeState);
  if (bridgeOutcome === "start_failed") {
    const failure = bridgeInstall.start_failure;
    expect(failure, "bridge's own start failure").toBeTruthy();
    await expect(panel.getByRole("alert")).toContainText(`Installed, but it didn't start: ${failure}`);
  }
  const webui = pluginRow(panel, page, "Web UI");
  await webui.getByRole("button", {name: "Update to 0.2.0", exact: true}).click();
  const clientDialog = page.getByRole("dialog", {name: "Update the Web UI to 0.2.0?", exact: true});
  await expect(clientDialog).toContainText("The update is installed now. This page keeps the current version until you stop teamup open in its terminal, start it again and reload this page.");
  await clientDialog.getByRole("button", {name: "Update", exact: true}).click();
  const terminalNote = "Update installed. Restart the page server, then reload.";
  // AT-426 moved explanatory plugin notes behind the row's info button; keep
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
  for (const id of ["teamup.session-manager", "teamup.discord-bridge"]) {
    expect(afterRestart.body.plugins.find(p => p.plugin_id === id)).toMatchObject({observed_version: "0.2.0", enabled: true});
  }
  for (const tab of [page, other]) await expect(tab.locator(".connection")).toHaveAttribute("data-state", "connected");
  writeFileSync(join(room.evidence, "update-lifecycle.json"), JSON.stringify({before, afterManager, bridgeOutcome, bridgeInstall, bridgeResult, initialClient, newClient, afterRestart: afterRestart.body}, null, 2));
});

test("A-4 source project copy: Remove preserves settings, members and history", async ({page}) => {
  test.skip(test.info().project.name === "phone", "A-4 is the desktop owner-path journey");
  expect(process.env.PLUGINPAGE_SANDBOX, "A-4 must run inside bubblewrap").toBe("bubblewrap-network-isolated");
  const namespaces = {network: readlinkSync("/proc/self/ns/net"), outer_network: readFileSync("/e/container-network-namespace", "utf8").trim(), owner_home_hidden: !requireFileExists("/home/foo/.claude.json")};
  expect(namespaces.owner_home_hidden).toBe(true);
  expect(namespaces.network).not.toBe(namespaces.outer_network);
  const actors = await room.startTwoWorkers();
  const snapshot = await room.coreCall<{channels: Array<{id: string}>; members: Array<{id: string}>}>("GET", "/v1/snapshot", undefined, actors.operator);
  expect(snapshot.status).toBe(200);
  const message = await room.coreCall<{message: {id: string}}>("POST", "/v1/messages", {
    channel_id: snapshot.body.channels[0].id, recipient_member_ids: actors.memberIDs, priority: "normal",
    content: {format: "text/plain", text: "PLUGINPAGE preserved history sentinel"}}, actors.operator, {"Idempotency-Key": "pp-history"});
  expect(message.status, `setup: real durable history exists before copy: ${JSON.stringify(message.body)}`).toBe(201);
  const enabled = await room.coreCall<{plugin: PluginWire}>("PUT", "/v1/plugins/teamup.discord-bridge/enablement", {expected_revision: 0}, actors.operator);
  expect(enabled.status, "setup: bridge is turned on through the real route").toBe(200);
  expect(enabled.body.plugin.enabled).toBe(true);
  const settings = join(room.project, ".teamup/config/plugins/teamup.discord-bridge.json");
  writeFileSync(settings, "{}\n", {mode: 0o600});
  const settingsBefore = readFileSync(settings);
  room.stopRoom();
  const copy = join(room.root, "project-snapshot"); cpSync(room.project, copy, {recursive: true, verbatimSymlinks: true});
  renameSync(room.project, join(room.root, "source-project-stopped"));
  cpSync(copy, room.project, {recursive: true, verbatimSymlinks: true});
  room.startRoom();
  let operator = await room.operator();
  await room.expectWorkersRunning(operator, actors.memberIDs);
  const panel = await openPlugins(page, room);
  await assertShippingAssets(page);
  const manager = pluginRow(panel, page, "Managed agents");
  await manager.getByRole("button", {name: "Remove", exact: true}).click();
  const managerDialog = page.getByRole("dialog", {name: "Remove the session manager?", exact: true});
  await expect(managerDialog.getByText("Managed agents stop. Conversations and settings are kept.", {exact: true})).toBeVisible();
  await managerDialog.getByRole("button", {name: "Cancel", exact: true}).click();
  const bridge = pluginRow(panel, page, "Discord bridge");
  await expect(bridge.getByRole("button", {name: "Remove", exact: true})).toBeEnabled();
  let releaseRemove: (() => void) | undefined;
  const hold = new Promise<void>(done => {releaseRemove = done;});
  await page.route(url => url.pathname.endsWith("/api/v1/plugins/teamup.discord-bridge:remove"), async route => {await hold; await route.continue();});
  const beforeRequests = room.release!.requests.length;
  try {
    await bridge.getByRole("button", {name: "Remove", exact: true}).click();
    const dialog = page.getByRole("dialog", {name: "Remove Discord bridge?", exact: true});
    await expect(dialog.getByText("Its settings are kept.", {exact: true})).toBeVisible();
    await dialog.getByRole("button", {name: "Remove", exact: true}).click();
    await expect(bridge.locator(".plugin-state")).toHaveText("Removing…", {timeout: 1000});
    for (const button of await panel.locator(".plugin-row button").all()) await expect(button).toBeDisabled();
    releaseRemove!();
    await expect(bridge).toHaveCount(0);
    expect(room.release!.requests.length, "Remove never needs a release source").toBe(beforeRequests);
    expect(room.teamup("plugin", "list", "--json")).not.toContain("teamup.discord-bridge");
    expect(readFileSync(settings)).toEqual(settingsBefore);
    room.stopRoom(); room.startRoom(); operator = await room.operator();
    await room.expectWorkersRunning(operator, actors.memberIDs);
    const after = await room.coreCall<{plugins: PluginWire[]}>("GET", "/v1/plugins", undefined, operator);
    expect(after.status).toBe(200);
    expect(after.body.plugins.some(p => p.plugin_id === "teamup.discord-bridge")).toBe(false);
    expect(after.body.plugins.find(p => p.plugin_id === "teamup.session-manager")).toMatchObject({enabled: true, runtime_state: "running"});
    expect(room.browserProcess?.exitCode).toBeNull(); expect(room.browserProcess?.signalCode).toBeNull();
    const kept = await room.coreCall<{members: Array<{id: string}>}>("GET", "/v1/snapshot", undefined, operator);
    expect(kept.body.members.map(m => m.id).sort()).toEqual(snapshot.body.members.map(m => m.id).sort());
    const history = await room.coreCall("GET", `/v1/messages/${message.body.message.id}`, undefined, operator);
    expect(history.status).toBe(200); expect(JSON.stringify(history.body)).toContain("PLUGINPAGE preserved history sentinel");
    expect(readFileSync(settings)).toEqual(settingsBefore);
    writeFileSync(join(room.evidence, "remove-preservation.json"), JSON.stringify({namespaces,
      member_ids: kept.body.members.map(m => m.id), message_id: message.body.message.id,
      settings_sha256: createHash("sha256").update(settingsBefore).digest("hex"), plugins: after.body.plugins,
      client_processes: room.clientExecutables()}, null, 2));
  } finally {releaseRemove?.(); await page.unrouteAll({behavior: "wait"});}
});

type PluginWire = {plugin_id: string; observed_version?: string; enabled: boolean; runtime_state?: string; running_version?: string;
  service_availability?: string; last_failure?: string; runtime_reason?: string; enablement_revision?: number};
function pluginRow(panel: import("@playwright/test").Locator, page: import("@playwright/test").Page, name: string) {
  return panel.locator(".plugin-row").filter({has: page.getByText(name, {exact: true})});
}
function requireFileExists(path: string): boolean {try {readFileSync(path); return true;} catch {return false;}}
async function assertShippingAssets(page: import("@playwright/test").Page): Promise<void> {
  for (const name of ["app.js", "app.css"]) {
    const source = page.locator(name.endsWith("js") ? "script[src]" : 'link[rel="stylesheet"]');
    const path = await source.first().getAttribute(name.endsWith("js") ? "src" : "href");
    expect(path).toBeTruthy();
    const response = await page.request.get(new URL(path!, page.url()).href);
    expect(response.status()).toBe(200);
    expect(createHash("sha256").update(await response.body()).digest("hex"), `source-installed ${name} matches committed shipping asset`).toBe(
      createHash("sha256").update(readFileSync(join(productRoot, "assets", name))).digest("hex"));
  }
}
test.afterEach(async () => {
  if (test.info().status === "skipped" || !room) return;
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
    await expect(confirmation.getByText("Managed agents stop. Conversations and history are kept.", {exact: true})).toBeVisible();
    await confirmation.getByRole("button", {name: "Turn off", exact: true}).click();
    await expect(manager.getByRole("button", {name: "Turn on", exact: true})).toBeEnabled();
    if (test.info().project.name === "phone") {
      for (const button of await panel.locator(".plugin-row button").all()) {const box = await button.boundingBox(); expect(box?.height).toBeGreaterThanOrEqual(44);}
      const bodyWidth = await page.evaluate(() => document.documentElement.scrollWidth);
      expect(bodyWidth).toBeLessThanOrEqual(390);
    }
  });
}
test("A-3 every project offers releases: no protection field, no command-line note, install not refused (NOPROTECT N-4, N-5)", async ({page}) => {
  room.release!.mode = "available";
  const panel = await openPlugins(page, room);
  await expect(panel.getByText("Updates for this project come from the command line.", {exact: true})).toHaveCount(0);
  await expect(panel.getByRole("button", {name: /^Update to /}).first()).toBeVisible();
  await expect(panel.getByRole("heading", {name: "Available", exact: true})).toHaveCount(1);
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

test("A-5 lost install answer: manual Retry reuses the request and selects once", async ({page}) => {
  test.skip(test.info().project.name === "phone", "A-5 is a desktop real-server fault journey");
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
    const manager = panel.locator(".plugin-row").filter({has: page.getByText("Managed agents", {exact: true})});
    const before = JSON.parse(readFileSync(join(room.project, ".teamup/toolchain.json"), "utf8"));
    const readsBefore = pluginReads;
    room.release!.holdDownloads();
    await expect(manager.getByRole("button", {name: "Update to 0.2.0", exact: true})).toBeVisible();
    await manager.getByRole("button", {name: "Update to 0.2.0", exact: true}).click();
    const confirm = page.getByRole("dialog", {name: "Update Managed agents to 0.2.0?", exact: true});
    await confirm.getByRole("button", {name: "Update", exact: true}).click();
    const failure = panel.getByRole("alert").filter({hasText: "This change may have finished. Check the version shown before trying again."});
    await expect(failure).toBeVisible();
    await expect.poll(() => firstResult).toMatchObject({status: 200});
    expect(requests).toHaveLength(1);
    expect(pluginReads, "lost answer rereads installed plugins").toBeGreaterThan(readsBefore);
    const replay = page.waitForResponse(r => r.request().method() === "POST" && new URL(r.url()).pathname.endsWith("/plugin-releases:install"));
    await failure.getByRole("button", {name: "Retry", exact: true}).click();
    await expect.poll(() => requests.length).toBe(2);
    expect(requests[1]).toEqual(requests[0]);
    expect(await (await replay).json()).toEqual((firstResult as {body: unknown}).body);
    await expect(failure).toHaveCount(0);
    const after = JSON.parse(readFileSync(join(room.project, ".teamup/toolchain.json"), "utf8"));
    expect(after.plugins["teamup.session-manager"].version).toBe("0.2.0");
    expect(after.plugin_revisions["teamup.session-manager"]).toBe(before.plugin_revisions["teamup.session-manager"] + 1);
    writeFileSync(join(room.evidence, "lost-answer.json"), JSON.stringify({requests, firstResult,
      before: before.plugin_revisions, after: after.plugin_revisions}, null, 2));
  } finally {await proxy.close();}
});
