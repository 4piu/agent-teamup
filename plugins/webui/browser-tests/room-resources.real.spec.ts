import {spawn, type ChildProcess} from "node:child_process";
import {once} from "node:events";
import {readFileSync} from "node:fs";
import {fileURLToPath} from "node:url";
import AxeBuilder from "./axe";
import {boundsFindings} from "./bounds";
import {expect, test, type Page} from "./csp-test";
import {closeMemberCard} from "./member-card-helpers";
import {openSettings} from "./phone-controls";
import {WorkerBrowserRoom} from "./worker-card-states-real-fixture";

const plugin = fileURLToPath(new URL("../", import.meta.url));
const resourcesPath = "**/api/v1/diagnostics/resources";
const resourcesURL = (url: URL) => url.pathname.endsWith("/api/v1/diagnostics/resources");
const scanTags = ["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa"];
let room: WorkerBrowserRoom;

test.beforeAll(async ({}, info) => {
  test.setTimeout(120_000);
  room = new WorkerBrowserRoom(`resources-${info.project.name}-${info.workerIndex}`, plugin);
  await room.setup(plugin);
});
test.afterAll(async () => { await room?.cleanup(); });

function observeReads(page: Page) {
  const reads: string[] = [];
  page.on("request", request => {
    if (resourcesURL(new URL(request.url()))) reads.push(request.url());
  });
  return reads;
}

for (const width of [1440, 900, 390]) {
  for (const colorScheme of ["light", "dark"] as const) {
    test(`Diagnostics resources at ${width}px in ${colorScheme}`, async ({page}) => {
      await page.setViewportSize({width, height: width === 390 ? 844 : 900});
      await page.emulateMedia({colorScheme});
      await room.load(page);
      if (width === 390) await page.keyboard.press("Escape");
      await openSettings(page);
      const settings = page.getByRole("dialog", {name: "Settings", exact: true});
      await settings.getByRole("tab", {name: "Diagnostics", exact: true}).click();
      const panel = settings.getByRole("tabpanel");
      const disk = panel.getByRole("table", {name: "Disk", exact: true});
      await expect(disk.getByRole("rowheader")).toHaveText(["Messages database", "Attachments", "Logs", "Programs", "Other", "Total"]);
      const processes = panel.getByRole("table", {name: "Processes", exact: true});
      await expect(processes.getByRole("columnheader")).toHaveText(["Name", "CPU", "Memory"]);
      const server = processes.getByRole("row").filter({hasText: "Room server"});
      await expect(server.getByRole("cell").first()).toHaveText(/^(?:<0\.1|\d+(?:\.\d+)?)%$/);
      await expect(panel.getByText(/^Measured /)).toBeVisible();
      await expect.poll(() => panel.evaluate(el => el.scrollWidth <= el.clientWidth)).toBe(true);
      expect(await boundsFindings(page, "Diagnostics resources", '[aria-labelledby="resources-heading"]')).toEqual([]);
      expect((await new AxeBuilder({page}).withTags(scanTags).analyze()).violations).toEqual([]);
    });
  }
}

test("Diagnostics keeps its disk reads independent of process sampling", async ({page}) => {
  await page.clock.install();
  await room.load(page);
  if (page.viewportSize()!.width < 640) await page.keyboard.press("Escape");
  await openSettings(page);
  const settings = page.getByRole("dialog", {name: "Settings", exact: true});
  const reads = observeReads(page);
  let releaseFirstSample!: () => void;
  const held = new Promise<void>(resolve => { releaseFirstSample = resolve; });
  let intercepted = 0;
  await page.route(resourcesPath, async route => {
    if (++intercepted === 1) await held;
    await route.continue();
  });
  try {
    await settings.getByRole("tab", {name: "Diagnostics", exact: true}).click();
    const disk = settings.getByRole("table", {name: "Disk", exact: true});
    const processes = settings.getByRole("table", {name: "Processes", exact: true});
    await expect(disk).toBeVisible();
    await expect.poll(() => intercepted).toBe(1);
    await expect(processes).toHaveCount(0);
    const nextStorage = page.waitForResponse(response => (
      new URL(response.url()).pathname.endsWith("/api/v1/diagnostics/storage") && response.ok()
    ));
    await page.clock.fastForward(30_000);
    await nextStorage;
    await expect(processes).toBeVisible();
    expect(reads).toHaveLength(2);
    const firstSample = page.waitForResponse(response => resourcesURL(new URL(response.url())));
    releaseFirstSample();
    await firstSample;
    await page.unroute(resourcesPath);
    await page.route(resourcesPath, route => route.fulfill({
      status: 500,
      json: {error: {code: "resources_unavailable", message: "Couldn't measure processes: fixture failure.", details: {}}},
    }));
    await settings.getByRole("button", {name: "Refresh runtime", exact: true}).click();
    const resources = settings.getByRole("region", {name: "Resources", exact: true});
    await expect(resources.getByRole("alert")).toHaveText("Something went wrong. Try again.");
    await expect(processes).toHaveCount(0);
    await expect(disk).toBeVisible();
    expect(reads).toHaveLength(3);
    await settings.getByRole("tab", {name: "General", exact: true}).click();
    await page.clock.fastForward(60_000);
    expect(reads).toHaveLength(3);
  } finally {
    releaseFirstSample();
  }
});

test("managed worker resources follow measurement and stop refreshing when its card closes", async ({page}) => {
  const running = await room.create("Measured worker");
  const stopped = await room.create("Stopped worker");
  const app: ChildProcess = spawn("sleep", ["120"], {stdio: "ignore"});
  const exited = once(app, "exit");
  try {
    await once(app, "spawn");
    const pid = app.pid!;
    const stat = readFileSync(`/proc/${pid}/stat`, "utf8");
    const started = stat.slice(stat.lastIndexOf(")") + 2).split(" ")[19];
    await room.report(running.member_id, {app_process: {pid, started}});
    await room.report(stopped.member_id, {state: "stopped", sub_state: null});
    await page.clock.install();
    await room.load(page);
    const reads = observeReads(page);
    const card = await room.card(page, "Measured worker");
    const fact = card.locator(".fact").filter({has: page.getByText("Resources", {exact: true})});
    await expect(fact).toContainText(/CPU (?:<0\.1|\d+(?:\.\d+)?)% · /);
    expect(await boundsFindings(page, "Managed worker card", ".member-card, .member-sheet")).toEqual([]);
    expect((await new AxeBuilder({page}).withTags(scanTags).analyze()).violations).toEqual([]);
    await page.clock.fastForward(30_000);
    await expect.poll(() => reads.length).toBe(2);
    await closeMemberCard(page);
    await page.clock.fastForward(60_000);
    expect(reads).toHaveLength(2);
    const stoppedRead = page.waitForResponse(response => resourcesURL(new URL(response.url())));
    const stoppedCard = await room.card(page, "Stopped worker");
    const diagnostics = await (await stoppedRead).json();
    expect(diagnostics.groups).toContainEqual({kind: "worker", member_id: stopped.member_id, state: "not_running"});
    await expect(stoppedCard.getByText("Resources", {exact: true})).toHaveCount(0);
  } finally {
    app.kill("SIGTERM");
    await exited;
  }
});
