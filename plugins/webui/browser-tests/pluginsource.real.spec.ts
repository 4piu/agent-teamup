import {expect, test, type Locator, type Page} from "./csp-test";
import {execFileSync} from "node:child_process";
import {createHash} from "node:crypto";
import {basename, join} from "node:path";
import {copyFileSync, existsSync, mkdirSync, readFileSync, readdirSync, writeFileSync} from "node:fs";
import {PluginSourceRoom} from "./pluginsource-fixture";
import {openPlugins, productRoot, required} from "./pluginpage-fixture";

let room: PluginSourceRoom;
const serviceName = "Room configuration fixture service";
type Plugin = {plugin_id: string; enabled: boolean; runtime_state: string; observed_version: string; running_version?: string};
const ownerInstallJourneyTitle = "base source install and existing workers survive candidate Managed agents replacement";

test.beforeEach(async ({}, info) => {
  const ownerInstallJourney = info.title === ownerInstallJourneyTitle;
  test.skip(info.project.name === "phone" && ownerInstallJourney, "owner install journey runs once on desktop");
  room = new PluginSourceRoom(`ps-${info.project.name}-${info.testId.replace(/[^\w-]/g, "_")}`, productRoot);
  if (ownerInstallJourney) copyFileSync(required("PLUGINSOURCE_BASE_MANAGER"), room.manager);
  await room.startPackages();
  await room.setup(ownerInstallJourney ? ["webui", "session-manager"] : []);
});
test.afterEach(async ({}, info) => {
  if (info.status === "skipped" || !room) return;
  writeFileSync(join(room.evidence, "package-downloads.json"), JSON.stringify(room.downloads, null, 2));
  await room.cleanup();
});
function row(panel: Locator, page: Page, name: string) {
  return panel.locator(".plugin-row").filter({has: page.getByText(name, {exact: true})});
}
async function choose(page: Page, panel: Locator, file: string) {
  await expect(panel.getByRole("button", {name: "Choose a file…", exact: true})).toBeVisible();
  const picker = page.waitForEvent("filechooser");
  await panel.getByRole("button", {name: "Choose a file…", exact: true}).click();
  await (await picker).setFiles(file);
}
async function description(page: Page, title: string, file: string, reference: string, effect: string) {
  const dialog = page.getByRole("dialog", {name: title, exact: true});
  await expect(dialog).toBeVisible();
  await expect(dialog).toContainText(`From: ${reference}`);
  await expect(dialog).toContainText(`Fingerprint (SHA-256): ${room.fingerprint(file)}`);
  await expect(dialog).toContainText(effect);
  await expect(dialog).toContainText("Plugins run with your permissions. Install only plugins you trust.");
  return dialog;
}
async function installWithPending(page: Page, panel: Locator, dialog: Locator, label: string, pending: Locator, text: string) {
  let release!: () => void;
  const hold = new Promise<void>(done => {release = done;});
  const match = /\/api\/v1\/plugin-packages\/[^/]+:install$/;
  await page.route(match, async route => {await hold; await route.continue();});
  const answer = page.waitForResponse(r => r.request().method() === "POST" && match.test(new URL(r.url()).pathname));
  try {
    await dialog.getByRole("button", {name: label, exact: true}).click();
    await expect(pending).toHaveText(text, {timeout: 1000});
    release();
    expect((await answer).status()).toBe(200);
  } finally {release(); await page.unroute(match);}
  await expect(panel.getByRole("alert")).toHaveCount(0);
}
async function running(version: string) {
  const operator = await room.operator();
  try {
    await expect.poll(async () => {
      const reply = await room.coreCall<{plugins: Plugin[]}>("GET", "/v1/plugins", undefined, operator);
      return reply.body.plugins.find(p => p.plugin_id === "fixture.configuration");
    }).toMatchObject({enabled: true, runtime_state: "running", observed_version: version, running_version: version});
  } finally {await room.coreCall("DELETE", "/v1/session", undefined, operator);}
}
function generations(): string[] {
  const ledger = join(room.root, "service-state/ledger.jsonl");
  if (!existsSync(ledger)) return [];
  // A service keeps its ID across launches; each launch records one context entry, stamped with its own time.
  return readFileSync(ledger, "utf8").trim().split("\n").map(line => JSON.parse(line))
    .filter(entry => entry.kind === "context").map(entry => entry.at as string);
}
function workerLaunchCounts(): Record<string, number> {
  const counts: Record<string, number> = {};
  for (const file of readdirSync(join(room.root, "bin/records")).filter(name => name.startsWith("launch-"))) {
    const record = JSON.parse(readFileSync(join(room.root, "bin/records", file), "utf8"));
    const member = record.env.TEAMUP_MANAGED_MEMBER;
    if (member) counts[member] = (counts[member] ?? 0) + 1;
  }
  return counts;
}
function applyCandidateMigration50() {
  const migrationName = "0050_question_reply_sent.sql";
  const migration = readFileSync(join(productRoot, "../../internal/storage/migrations", migrationName));
  const checksum = createHash("sha256").update(migration).digest("hex");
  const database = join(room.project, ".teamup/data/room.sqlite3");
  execFileSync("sqlite3", ["-batch", "-bail", database], {input: [
    "PRAGMA foreign_keys=OFF;",
    "BEGIN IMMEDIATE;",
    migration.toString("utf8"),
    `INSERT INTO schema_migrations(migration_number, migration_name, checksum_sha256, applied_at_us) VALUES (50, '${migrationName}', X'${checksum}', ${Date.now() * 1000});`,
    "COMMIT;",
    "PRAGMA foreign_keys=ON;",
  ].join("\n")});
}
test("address redirect then uploaded replacement: fingerprint, progress, provenance and restart", async ({page}) => {
  const first = room.servicePackage("1.0.0"), next = room.servicePackage("1.1.0");
  const config = join(room.project, ".teamup/config/plugins"); mkdirSync(config, {recursive: true});
  const state = join(room.root, "service-state"); mkdirSync(state);
  writeFileSync(join(config, "fixture.configuration.json"), JSON.stringify({state_dir: state}), {mode: 0o600});
  room.stopRoom(); room.startRoom(); // the room reads plugin configuration when it starts
  const panel = await openPlugins(page, room);
  await expect(panel.getByRole("heading", {name: "Install a plugin", exact: true})).toBeVisible();
  const field = panel.getByRole("textbox", {name: "Package address", exact: true});
  await field.fill(room.address);
  const staged = page.waitForResponse(r => r.request().method() === "POST" && new URL(r.url()).pathname.endsWith("/api/v1/plugin-packages"));
  await panel.getByRole("button", {name: "Check", exact: true}).click();
  const stageAnswer = await staged;
  expect(stageAnswer.status()).toBe(201);
  expect(await stageAnswer.json()).toMatchObject({plugin_id: "fixture.configuration", plugin_version: "1.0.0", component_kind: "service",
    source: {kind: "url", reference: room.address}, archive_sha256: room.fingerprint(first), served_by: room.servedBy, installed_version: null});
  const dialog = await description(page, `Install ${serviceName} 1.0.0?`, first, room.address, "It is enabled after it installs.");
  await expect(dialog).toContainText("Plugin: fixture.configuration");
  await expect(dialog).toContainText(`Served by: ${room.servedBy}`);
  expect(room.downloads).toEqual([`${new URL(room.address).host}/redirect`, `${room.servedBy}/service.tar.gz`]);
  expect(room.teamup("plugin", "list", "--json"), "staging selects nothing").not.toContain("fixture.configuration");
  await installWithPending(page, panel, dialog, "Install", panel.getByRole("status").filter({hasText: `Installing ${serviceName} 1.0.0…`}), `Installing ${serviceName} 1.0.0…`);
  const plugin = row(panel, page, "fixture.configuration");
  await expect(plugin.getByText("Version 1.0.0", {exact: true})).toBeVisible(); await running("1.0.0");
  await expect.poll(generations).toHaveLength(1); const before = generations();
  expect(room.teamup("version")).toContain(`fixture.configuration from ${room.address} (url, origin unknown)`);
  await expect(field).toHaveValue("");
  await choose(page, panel, next);
  const replacement = await description(page, `Replace ${serviceName} 1.0.0 with 1.1.0?`, next, basename(next), "It restarts to apply the update.");
  await installWithPending(page, panel, replacement, "Replace", plugin.locator(".plugin-state"), "Updating…");
  await expect(plugin.getByText("Version 1.1.0", {exact: true})).toBeVisible(); await running("1.1.0");
  await expect.poll(generations).toHaveLength(2); expect(generations()[1]).not.toBe(before[0]);
  expect(room.teamup("version")).toContain(`fixture.configuration from ${basename(next)} (upload, origin unknown)`);
  const toolchain = JSON.parse(readFileSync(join(room.project, ".teamup/toolchain.json"), "utf8"));
  expect(toolchain.plugins["fixture.configuration"]).toMatchObject({source: {kind: "upload", path: basename(next)}, archive_sha256: room.fingerprint(next)});
  writeFileSync(join(room.evidence, "plugin-upload-digests.json"), JSON.stringify({first_sha256: room.fingerprint(first), upload_sha256: room.fingerprint(next), toolchain, generations: generations()}, null, 2));
  if (test.info().project.name === "phone") {
    for (const label of ["Check", "Choose a file…"]) expect((await panel.getByRole("button", {name: label, exact: true}).boundingBox())?.height).toBeGreaterThanOrEqual(44);
    expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(390);
  }
});
test("an installed plugin's row and Disable dialog use its package's display name", async ({page}) => {
  const file = room.servicePackage("1.0.0");
  const config = join(room.project, ".teamup/config/plugins"); mkdirSync(config, {recursive: true});
  const state = join(room.root, "service-state"); mkdirSync(state);
  writeFileSync(join(config, "fixture.configuration.json"), JSON.stringify({state_dir: state}), {mode: 0o600});
  room.stopRoom(); room.startRoom(); // the room reads plugin configuration when it starts
  const panel = await openPlugins(page, room);
  await choose(page, panel, file);
  const dialog = await description(page, `Install ${serviceName} 1.0.0?`, file, basename(file), "It is enabled after it installs.");
  await dialog.getByRole("button", {name: "Install", exact: true}).click();
  await running("1.0.0");
  // the row reads the manifest's display name (the install dialog's name) with the plugin ID beneath, not the bare ID.
  const plugin = panel.locator(".plugin-row").filter({has: page.getByText("fixture.configuration")});
  await expect(plugin).toHaveCount(1);
  const name = plugin.getByText(serviceName, {exact: true});
  await expect(name).toBeVisible();
  await expect(plugin.locator(".hint").filter({hasText: /^\s*fixture\.configuration\s*$/})).toBeVisible();
  const [nameBox, idBox] = await Promise.all([name.boundingBox(), plugin.getByText("fixture.configuration", {exact: true}).boundingBox()]);
  expect(idBox!.y, "the plugin ID is beneath the name").toBeGreaterThan(nameBox!.y);
  // the Disable dialog names the plugin by the same name.
  await plugin.getByRole("button", {name: "Disable", exact: true}).click();
  const disable = page.getByRole("dialog", {name: `Disable ${serviceName}?`, exact: true});
  await expect(disable).toBeVisible();
  await expect(disable.getByText("It stops until you enable it again. Room history is kept.", {exact: true})).toBeVisible();
  await disable.getByRole("button", {name: "Disable", exact: true}).click();
  await expect(plugin.getByRole("button", {name: "Enable", exact: true})).toBeEnabled();
  await choose(page, panel, file);
  const replacement = await description(page, `Replace ${serviceName} 1.0.0 with 1.0.0?`, file, basename(file), "It stays disabled until you enable it.");
  await replacement.getByRole("button", {name: "Cancel", exact: true}).click();
  if (test.info().project.name === "phone") {
    const row = (await plugin.boundingBox())!;
    expect(row.x + row.width).toBeLessThanOrEqual(390);
    expect(await name.evaluate(el => el.scrollWidth <= el.clientWidth + 1), "the name wraps, it is not cut").toBe(true);
    expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(390);
  }
  writeFileSync(join(room.evidence, "process-notice-plugin.json"), JSON.stringify({name: serviceName, id: "fixture.configuration", project: test.info().project.name}, null, 2));
});
test("an incomplete package is refused at the check", async ({page}) => {
  const panel = await openPlugins(page, room);
  const staging = join(room.project, ".teamup/run/plugin-packages");
  // a package without THIRD_PARTY_NOTICES.txt is refused when chosen: the message, no dialog, nothing staged.
  await choose(page, panel, room.servicePackage("1.0.0", {notices: false, name: "service-no-notices"}));
  await expect(panel.getByRole("alert")).toContainText("This isn't a Teamup plugin package.");
  await expect(page.getByRole("dialog", {name: /^Install /})).toHaveCount(0);
  expect(existsSync(staging) ? readdirSync(staging) : []).toEqual([]);
});
test("a package's defaults apply at once, with no room restart", async ({page}) => {
  const log = join(room.project, ".teamup/logs/server.log");
  const starts = () => (readFileSync(log, "utf8").match(/ starting at /g) ?? []).length;
  const startsBefore = starts();
  const panel = await openPlugins(page, room);
  // a service whose config-defaults set its state_dir installs, then runs with that section, with no restart.
  const state = join(room.root, "service-state"); mkdirSync(state);
  const file = room.servicePackage("1.0.0", {defaults: {state_dir: state}});
  await choose(page, panel, file);
  const dialog = await description(page, `Install ${serviceName} 1.0.0?`, file, basename(file), "It is enabled after it installs.");
  await dialog.getByRole("button", {name: "Install", exact: true}).click();
  await expect(panel.getByRole("alert")).toHaveCount(0);
  await running("1.0.0");
  await expect(row(panel, page, "fixture.configuration").locator(".plugin-state")).toHaveText("On");
  await expect.poll(generations).toHaveLength(1);
  const ledger = readFileSync(join(state, "ledger.jsonl"), "utf8");
  expect(ledger).toContain(state); // the launch context carries the plugin section
  expect(starts(), "the room was not restarted").toBe(startsBefore);
  writeFileSync(join(room.evidence, "plugin-process-restart.json"), JSON.stringify({startsBefore, startsAfter: starts(), ledger: ledger.split("\n").length}, null, 2));
});
test("refuse core and http; Cancel discards; restart forgets staged file", async ({page}) => {
  const file = room.servicePackage("1.0.0");
  const panel = await openPlugins(page, room);
  await choose(page, panel, room.corePackage());
  await expect(panel.getByRole("alert")).toContainText("This isn't a Teamup plugin package.");
  let stagingRequests = 0;
  const count = (request: import("@playwright/test").Request) => {if (new URL(request.url()).pathname.endsWith("/api/v1/plugin-packages")) stagingRequests++;};
  page.on("request", count);
  await panel.getByRole("textbox", {name: "Package address", exact: true}).fill("http://127.0.0.1/package.tar.gz");
  await panel.getByRole("button", {name: "Check", exact: true}).click();
  await expect(panel.getByRole("alert")).toContainText("Use an https:// address with no user name, ? or #.");
  expect(stagingRequests).toBe(0); page.off("request", count);
  await choose(page, panel, file);
  const dialog = await description(page, `Install ${serviceName} 1.0.0?`, file, basename(file), "It is enabled after it installs.");
  const discarded = page.waitForResponse(r => r.request().method() === "DELETE" && new URL(r.url()).pathname.includes("/plugin-packages/"));
  await dialog.getByRole("button", {name: "Cancel", exact: true}).click();
  expect((await discarded).status()).toBe(204);
  expect(readdirSync(join(room.project, ".teamup/run/plugin-packages"))).toEqual([]);
  expect(room.teamup("plugin", "list", "--json")).not.toContain("fixture.configuration");
  await choose(page, panel, file);
  const stale = page.getByRole("dialog", {name: `Install ${serviceName} 1.0.0?`, exact: true}); await expect(stale).toBeVisible();
  room.stopRoom(); room.startRoom();
  const op = await room.operator(); expect((await room.coreCall("GET", "/v1/plugins", undefined, op)).status).toBe(200);
  await room.coreCall("DELETE", "/v1/session", undefined, op);
  expect(readdirSync(join(room.project, ".teamup/run/plugin-packages"))).toEqual([]);
  await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
  await stale.getByRole("button", {name: "Install", exact: true}).click();
  await expect(panel.getByRole("alert")).toContainText("This package is no longer waiting to be installed. Choose it again.");
  expect(room.teamup("plugin", "list", "--json")).not.toContain("fixture.configuration");
});
test(ownerInstallJourneyTitle, async ({page}) => {
  const actors = await room.startTwoWorkers(); const before = room.nativeConversations();
  expect(before).toHaveLength(2);
  const sourceToolchain = JSON.parse(readFileSync(join(room.project, ".teamup/toolchain.json"), "utf8"));
  expect(sourceToolchain.plugins["teamup.session-manager"].source.kind).toBe("dir");
  // Install candidate manager (the harness executable), core, and shipping page,
  // while retaining the base source-installed Managed agents and its workers.
  await room.stopClient(); room.stopRoom();
  applyCandidateMigration50();
  copyFileSync(required("TEAMUP_REAL_BROWSER_MANAGER_BIN"), room.manager);
  room.teamup("install", room.core); room.teamup("install", room.bundle); room.startRoom();
  const op = await room.operator(); await room.expectWorkersRunning(op, actors.memberIDs);
  expect(room.nativeConversations()).toEqual(before);
  const launchesBefore = workerLaunchCounts();
  writeFileSync(join(room.evidence, "worker-source-preconditions.json"), JSON.stringify({sourceToolchain, before, launchesBefore}, null, 2));
  await room.launchClient();
  const panel = await openPlugins(page, room), file = room.managerPackage();
  await choose(page, panel, file);
  const dialog = await description(page, "Replace Agent manager 0.1.0-dev with 0.2.0?", file, basename(file),
    "Restarting stops every managed agent. Work in progress is interrupted and isn't re-run. Agents set to run come back with their conversation; you may need to ask them to continue.");
  await expect(dialog).toContainText(/Idle: 2|Activity unknown: PP Agent/);
  await dialog.getByRole("button", {name: "Replace", exact: true}).click();
  await expect(row(panel, page, "Agent manager").getByText("Version 0.2.0", {exact: true})).toBeVisible();
  for (const member of actors.memberIDs) await expect.poll(() => workerLaunchCounts()[member] ?? 0).toBeGreaterThan(launchesBefore[member]);
  await room.expectWorkersRunning(op, actors.memberIDs);
  const plugins = await room.coreCall<{plugins: Plugin[]}>("GET", "/v1/plugins", undefined, op);
  expect(plugins.body.plugins.find(p => p.plugin_id === "teamup.session-manager")).toMatchObject({enabled: true, runtime_state: "running", observed_version: "0.2.0", running_version: "0.2.0"});
  expect(room.nativeConversations()).toEqual(before);
  writeFileSync(join(room.evidence, "worker-source-results.json"), JSON.stringify({sourceToolchain, before, after: room.nativeConversations(), launchesBefore, launchesAfter: workerLaunchCounts(), plugins: plugins.body}, null, 2));
});
