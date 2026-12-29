import {readFileSync} from "node:fs";
import {join} from "node:path";
import {expect, test, type Locator, type Page, type TestInfo} from "./csp-test";
import AxeBuilder from "./axe";
import {boundsFindings} from "./bounds";
import {openPlugins, PluginPageRoom, productRoot} from "./pluginpage-fixture";

const managerID = "teamup.session-manager";
const webID = "teamup.webui";
const saved = "Saved. Applies at next start.";
const publicHTTP = "Other computers can reach this page over plain HTTP. Use HTTPS through a proxy, and set Public address.";
let room: PluginPageRoom;

test.beforeEach(async ({}, info) => {
  room = new PluginPageRoom(`ps-${info.testId.slice(-10)}`, productRoot);
  await room.setup();
  room.teamup("plugin", "enable", managerID, "--json");
  const operator = await room.operator();
  try {
    await expect.poll(async () => {
      const status = await room.coreCall<{plugins: Array<{plugin_id: string; service_availability?: string}>}>(
        "GET", "/v1/plugins", undefined, operator,
      );
      return status.body.plugins?.find(plugin => plugin.plugin_id === managerID)?.service_availability;
    }, {timeout: 30_000, message: "the real Agent manager publishes readiness"}).toBe("ready");
  } finally {
    await room.coreCall("DELETE", "/v1/session", undefined, operator);
  }
});

test.afterEach(async () => {
  await room?.cleanup();
});

function pluginRow(panel: Locator, name: string): Locator {
  return panel.locator(".plugin-row").filter({has: panel.page().getByText(name, {exact: true})});
}

function settings(row: Locator): Locator {
  return row.getByRole("button", {name: "Settings", exact: true});
}

function field(row: Locator, title: string): Locator {
  return row.locator(".plugin-field").filter({has: row.page().getByText(title, {exact: true})});
}

function save(setting: Locator): Locator {
  return setting.getByRole("button", {name: "Save", exact: true});
}

async function saveThroughProxy(page: Page, setting: Locator, pluginID: string, expectedValues: Record<string, unknown>, info: TestInfo) {
  const path = `/v1/config/plugins/${pluginID}`;
  const [response] = await Promise.all([
    page.waitForResponse(response => response.request().method() === "PUT" && new URL(response.url()).pathname.endsWith(path)),
    save(setting).click(),
  ]);
  const request = response.request().postDataJSON();
  await info.attach(`${Object.keys(expectedValues)[0]}-proxy-write`, {
    body: JSON.stringify({path: new URL(response.url()).pathname, status: response.status(), request}, null, 2),
    contentType: "application/json",
  });
  expect(response.ok(), "the browser proxy accepts the configuration write").toBe(true);
  expect(request).toEqual({expected_revision: expect.any(String), values: expectedValues});
  await expect(setting.getByRole("status")).toHaveText(saved);
}

test("plugin state badges follow disable and enable through the browser", async ({page}, info) => {
  test.setTimeout(60_000);
  const panel = await openPlugins(page, room);
  const agent = pluginRow(panel, "Agent manager");
  const web = pluginRow(panel, "Web UI");
  await expect(agent.locator(".plugin-state")).toHaveText("Enabled · Running");
  await expect(web.locator(".plugin-state")).toHaveText("Running");
  await expect(web.getByRole("button", {name: /^(Enable|Disable|Restart)$/})).toHaveCount(0);

  await agent.getByRole("button", {name: "Disable", exact: true}).click();
  const confirmation = page.getByRole("dialog", {name: "Disable Agent manager?", exact: true});
  await confirmation.getByRole("button", {name: "Disable", exact: true}).click();
  await expect(agent.locator(".plugin-state")).toHaveText("Disabled");
  const operator = await room.operator();
  const observations: Array<{source: string; elapsed_ms: number; value: string | undefined}> = [];
  const started = Date.now();
  page.on("response", async response => {
    if (response.request().method() !== "GET" || !new URL(response.url()).pathname.endsWith("/v1/plugins") || !response.ok()) return;
    const body = await response.json();
    observations.push({source: "browser proxy", elapsed_ms: Date.now() - started,
      value: body.plugins.find((plugin: {plugin_id: string}) => plugin.plugin_id === managerID)?.service_availability});
  });
  try {
    await agent.getByRole("button", {name: "Enable", exact: true}).click();
    const badge = agent.locator(".plugin-state");
    await expect(badge).toHaveText("Enabled · Running, starting");
    observations.push({source: "page badge", elapsed_ms: Date.now() - started, value: await badge.textContent() ?? undefined});
    await expect.poll(async () => {
      const result = await room.coreCall<{plugins: Array<{plugin_id: string; service_availability?: string}>}>(
        "GET", "/v1/plugins", undefined, operator,
      );
      const value = result.body.plugins.find(plugin => plugin.plugin_id === managerID)?.service_availability;
      observations.push({source: "room", elapsed_ms: Date.now() - started, value});
      return value;
    }, {timeout: 15_000}).toBe("ready");
    // The Plugins tab's background read runs every 30 seconds.
    await expect(badge).toHaveText("Enabled · Running", {timeout: 40_000});
    observations.push({source: "page badge", elapsed_ms: Date.now() - started, value: await badge.textContent() ?? undefined});
    await expect(web.locator(".plugin-state")).toHaveText("Running");
  } finally {
    await room.coreCall("DELETE", "/v1/session", undefined, operator);
    await info.attach("agent-manager-state-after-enable", {body: JSON.stringify(observations, null, 2), contentType: "application/json"});
  }
});

test("plugin fields show formatted defaults, validate locally and save through the proxy", async ({page}, info) => {
  const panel = await openPlugins(page, room);
  const agent = pluginRow(panel, "Agent manager");
  const web = pluginRow(panel, "Web UI");
  await expect(settings(agent)).toHaveAttribute("aria-expanded", "false");
  await settings(agent).click();
  await expect(settings(agent)).toHaveAttribute("aria-expanded", "true");

  const timeout = field(agent, "Agent start timeout");
  const sessions = field(agent, "Sessions listed");
  await expect(timeout.locator(".hint")).toHaveText(/ Default: 2 minutes\.$/);
  await expect(sessions.locator(".hint")).toHaveText(/ Default: 200\.$/);
  for (const title of ["Agent start timeout", "Session list refresh", "Recovery warning after"]) {
    await expect(field(agent, title).locator(".hint")).not.toContainText("in milliseconds");
  }
  const policy = field(agent, "After the room restarts");
  await expect(policy.getByText("Change it with teamup config set.", {exact: true})).toBeVisible();
  await expect(policy).not.toContainText("Default");
  await expect(policy.getByRole("button", {name: "Save", exact: true})).toHaveCount(0);

  await timeout.getByRole("combobox", {name: "Unit for Agent start timeout"}).selectOption({label: "minutes"});
  await timeout.getByLabel("Agent start timeout", {exact: true}).fill("3");
  await saveThroughProxy(page, timeout, managerID, {worker_start_timeout_ms: 180000}, info);

  const operator = await room.operator();
  try {
    const config = await room.coreCall<{plugin_settings: Record<string, {entries: Array<{key: string; value: unknown}>}>}>(
      "GET", "/v1/config", undefined, operator,
    );
    expect(config.status).toBe(200);
    const timeoutEntry = config.body.plugin_settings[managerID].entries.find(entry => entry.key === "worker_start_timeout_ms");
    expect(timeoutEntry?.value).toBe(180000);
    await info.attach("saved-timeout-room-config", {body: JSON.stringify(timeoutEntry), contentType: "application/json"});
  } finally {
    await room.coreCall("DELETE", "/v1/session", undefined, operator);
  }

  const writes: string[] = [];
  page.on("request", request => {
    if (request.method() === "PUT" && new URL(request.url()).pathname.endsWith(`/v1/config/plugins/${managerID}`)) {
      writes.push(request.postData() ?? "");
    }
  });
  await sessions.getByLabel("Sessions listed", {exact: true}).fill("500");
  await save(sessions).click();
  await expect(sessions.getByRole("alert")).toHaveText("Use 1 to 200.");
  await settings(web).click();
  await expect(settings(agent)).toHaveAttribute("aria-expanded", "false");
  await expect(settings(web)).toHaveAttribute("aria-expanded", "true");
  await expect(timeout).toHaveCount(0);
  await expect(field(web, "Page address").locator(".hint")).toHaveText(/ Default: 127\.0\.0\.1\.$/);
  await expect(field(web, "Public address").locator(".hint")).toHaveText(/ Default: empty\.$/);

  const port = field(web, "Page port");
  await port.getByLabel("Page port", {exact: true}).fill("44590");
  await saveThroughProxy(page, port, webID, {port: 44590}, info);
  const persisted = JSON.parse(readFileSync(join(room.project, ".teamup/config/plugin.webui.json"), "utf8"));
  expect(persisted.port).toBe(44590);
  await info.attach("persisted-web-port", {body: JSON.stringify({port: persisted.port}), contentType: "application/json"});

  await settings(agent).click();
  await expect(settings(web)).toHaveAttribute("aria-expanded", "false");
  await expect(sessions.getByLabel("Sessions listed", {exact: true})).toHaveValue("200");
  expect(writes, "the invalid range never sent a write").toEqual([]);
});

test("the plain HTTP warning follows the address and permits saving", async ({page}, info) => {
  const panel = await openPlugins(page, room);
  const web = pluginRow(panel, "Web UI");
  await expect(settings(web)).toHaveAttribute("aria-expanded", "false");
  await settings(web).click();
  const address = field(web, "Page address");
  const input = address.getByLabel("Page address", {exact: true});
  const warning = address.getByText(publicHTTP, {exact: false});
  await expect(input).toHaveValue("127.0.0.1");
  await expect(warning).toHaveCount(0);
  await input.fill("0.0.0.0");
  await expect(warning).toBeVisible();
  await saveThroughProxy(page, address, webID, {listen_host: "0.0.0.0"}, info);
  await expect(warning).toBeVisible();
  await input.fill("127.0.0.1");
  await expect(warning).toHaveCount(0);
  await saveThroughProxy(page, address, webID, {listen_host: "127.0.0.1"}, info);
  await expect(warning).toHaveCount(0);
});

for (const width of [1440, 900, 390]) {
  for (const theme of ["light", "dark"] as const) {
    test(`plugin forms fit and pass accessibility checks at ${width}px in ${theme}`, async ({page}, info) => {
      await page.setViewportSize({width, height: width === 390 ? 844 : 900});
      await page.emulateMedia({colorScheme: theme});
      const panel = await openPlugins(page, room);
      await expect(page.locator("html")).toHaveCSS("color-scheme", theme);
      const agent = pluginRow(panel, "Agent manager");
      const web = pluginRow(panel, "Web UI");
      const captures = [
        {name: "agent-form", row: agent, title: "Agent start timeout"},
        {name: "agent-form-lower", row: agent, title: "After the room restarts"},
        {name: "web-form", row: web, title: "Page address"},
      ];
      for (const {name, row, title} of captures) {
        const disclosure = settings(row);
        await expect(disclosure).toBeVisible();
        if (await disclosure.getAttribute("aria-expanded") === "false") await disclosure.click();
        await expect(disclosure).toHaveAttribute("aria-expanded", "true");
        await field(row, title).scrollIntoViewIfNeeded();
        const capture = `${width}-${theme}-${name}`;
        const bounds = await boundsFindings(page, capture, ".settings-panel");
        const axe = (await new AxeBuilder({page}).include(".settings-panel").options({resultTypes: ["violations"]}).analyze()).violations;
        await info.attach(`${capture}-bounds`, {body: JSON.stringify(bounds), contentType: "application/json"});
        await info.attach(`${capture}-axe`, {body: JSON.stringify(axe), contentType: "application/json"});
        await page.screenshot({path: info.outputPath(`${capture}.png`), animations: "disabled"});
        expect.soft(bounds, capture).toEqual([]);
        expect.soft(axe, capture).toEqual([]);
      }
    });
  }
}
