import {spawn, type ChildProcess} from "node:child_process";
import {once} from "node:events";
import {readFileSync} from "node:fs";
import {fileURLToPath} from "node:url";
import AxeBuilder from "./axe";
import {boundsFindings} from "./bounds";
import {expect, test, type Locator, type Page} from "./csp-test";
import {closeMemberCard} from "./member-card-helpers";
import {openSettings} from "./phone-controls";
import {WorkerBrowserRoom} from "./worker-card-states-real-fixture";

const plugin = fileURLToPath(new URL("../", import.meta.url));
const resourcesURL = (url: URL) => url.pathname.endsWith("/api/v1/diagnostics/resources");
const storageURL = (url: URL) => url.pathname.endsWith("/api/v1/diagnostics/storage");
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

async function openResources(settings: Locator) {
  const resources = settings.locator(".runtime-plugin-list > details:last-child");
  await expect(resources.locator("summary").getByText("Resources", {exact: true})).toBeVisible();
  await expect(resources).toHaveJSProperty("open", false);
  await resources.locator("summary").click();
  await expect(resources).toHaveJSProperty("open", true);
  return resources;
}

for (const width of [1440, 900, 390]) {
  for (const colorScheme of ["light", "dark"] as const) {
    test(`Diagnostics resources at ${width}px in ${colorScheme}`, async ({page}, info) => {
      test.skip((width === 390) !== (info.project.name === "phone"));
      await page.setViewportSize({width, height: width === 390 ? 844 : 900});
      await page.emulateMedia({colorScheme});
      const app = width === 390 ? spawn("sleep", ["120"], {stdio: "ignore"}) : undefined;
      const exited = app && once(app, "exit");
      try {
        const workerName = `${colorScheme}${"WideWorker".repeat(5)}`;
        if (width === 390) {
          await once(app!, "spawn");
          const worker = await room.create(workerName);
          const pid = app!.pid!;
          await room.report(worker.member_id, {app_process: {pid, started: processStart(pid)}});
        }
        await room.load(page);
        if (width === 390) await page.keyboard.press("Escape");
        await openSettings(page);
        const settings = page.getByRole("dialog", {name: "Settings", exact: true});
        await settings.getByRole("tab", {name: "Diagnostics", exact: true}).click();
        const panel = settings.getByRole("tabpanel");
        const resources = await openResources(settings);
        const disk = resources.getByRole("table", {name: "Disk", exact: true});
        await expect(disk.getByRole("rowheader")).toHaveText(["Messages database", "Attachments", "Logs", "Programs", "Other", "Total"]);
        const processes = resources.getByRole("table", {name: "Processes", exact: true});
        await expect(processes.getByRole("columnheader")).toHaveText(["Name", "CPU", "Memory"]);
        const server = processes.getByRole("row").filter({hasText: "Room server"});
        await expect(server.getByRole("cell").first()).toHaveText(/^(?:<0\.1|\d+(?:\.\d+)?)%$/);
        await expect(panel.getByText(/^Measured /)).toBeVisible();
        await expect.poll(() => panel.evaluate(el => el.scrollWidth <= el.clientWidth)).toBe(true);
        const name = server.getByRole("rowheader");
        const figures = server.getByRole("cell");
        await expect(name).toHaveCSS("white-space", "normal");
        await expect(figures.nth(0)).toHaveCSS("white-space", "nowrap");
        await expect(figures.nth(1)).toHaveCSS("white-space", "nowrap");
        if (width === 390) {
          const worker = processes.getByRole("row").filter({hasText: workerName});
          await expect(worker.getByRole("cell").first()).toHaveText(/^(?:<0\.1|\d+(?:\.\d+)?)%$/);
          const geometry = await worker.evaluate(row => {
            const card = row.closest(".diagnostics-resources")!.getBoundingClientRect();
            const rectangles = (cell: Element) => {
              const range = document.createRange();
              range.selectNodeContents(cell);
              return Array.from(range.getClientRects()).filter(rect => rect.width && rect.height);
            };
            const cells = Array.from(row.querySelectorAll("td"), rectangles);
            return {
              nameLines: new Set(rectangles(row.querySelector("th")!).map(rect => rect.top)).size,
              figureLines: cells.map(rects => new Set(rects.map(rect => rect.top)).size),
              figuresInside: cells.flat().every(rect => rect.left >= card.left && rect.right <= card.right),
            };
          });
          expect(geometry.nameLines).toBeGreaterThan(1);
          expect(geometry.figureLines).toEqual([1, 1]);
          expect(geometry.figuresInside).toBe(true);
        }
        expect(await boundsFindings(page, "Diagnostics resources", ".diagnostics-resources")).toEqual([]);
        expect((await new AxeBuilder({page}).withTags(scanTags).analyze()).violations).toEqual([]);
      } finally {
        app?.kill("SIGTERM");
        await exited;
      }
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
  await page.route(resourcesURL, async route => {
    if (++intercepted === 1) await held;
    await route.continue();
  });
  try {
    await settings.getByRole("tab", {name: "Diagnostics", exact: true}).click();
    const resources = await openResources(settings);
    const disk = resources.getByRole("table", {name: "Disk", exact: true});
    const processes = resources.getByRole("table", {name: "Processes", exact: true});
    await expect(disk).toBeVisible();
    await expect.poll(() => intercepted).toBe(1);
    await expect(processes).toHaveCount(0);
    await expect(resources.locator(".resources-summary")).toHaveText("measuring…");
    expect(reads).toHaveLength(1);
    const viewport = page.viewportSize()!;
    await page.setViewportSize({...viewport, height: 440});
    const scroll = settings.locator(".settings-body");
    const savedScroll = await scroll.evaluate(el => {
      el.scrollTop = Math.min(100, el.scrollHeight - el.clientHeight);
      return el.scrollTop;
    });
    expect(savedScroll).toBeGreaterThan(0);
    const nextStorage = page.waitForResponse(response => (
      storageURL(new URL(response.url())) && response.ok()
    ));
    await page.clock.fastForward(30_000);
    await nextStorage;
    await expect(processes).toBeVisible();
    await expect(resources).toHaveJSProperty("open", true);
    await expect(scroll).toHaveJSProperty("scrollTop", savedScroll);
    expect(reads).toHaveLength(2);
    const firstSample = page.waitForResponse(response => resourcesURL(new URL(response.url())));
    releaseFirstSample();
    await firstSample;
    await page.unroute(resourcesURL);
    const serverCPU = processes.getByRole("row").filter({hasText: "Room server"}).getByRole("cell").first();
    await expect(serverCPU).toHaveText(/%$/);
    const refreshedCPU = await serverCPU.textContent() === "4.7%" ? 5.7 : 4.7;
    await page.route(resourcesURL, async route => {
      const response = await route.fetch();
      const sample = await response.json();
      const groups = sample.groups.map((group: {kind: string}) =>
        group.kind === "room" ? {...group, cpu_percent: refreshedCPU} : group);
      await route.fulfill({response, json: {...sample, groups}});
    }, {times: 1});
    await page.clock.fastForward(30_000);
    await expect(serverCPU).toHaveText(`${refreshedCPU}%`);
    await expect(resources).toHaveJSProperty("open", true);
    await expect(scroll).toHaveJSProperty("scrollTop", savedScroll);
    expect(reads).toHaveLength(3);
    await page.route(resourcesURL, route => route.fulfill({
      status: 500,
      json: {error: {code: "resources_unavailable", message: "Couldn't measure processes: fixture failure.", details: {}}},
    }));
    await settings.getByRole("button", {name: "Refresh runtime", exact: true}).click();
    await expect(resources.getByRole("alert")).toHaveText("Something went wrong. Try again.");
    await expect(processes).toHaveCount(0);
    await expect(disk).toBeVisible();
    expect(reads).toHaveLength(4);
    await settings.getByRole("tab", {name: "General", exact: true}).click();
    await page.clock.fastForward(60_000);
    expect(reads).toHaveLength(4);
    await settings.getByRole("tab", {name: "Diagnostics", exact: true}).click();
    const reopened = settings.locator(".diagnostics-resources");
    await expect(reopened).toHaveJSProperty("open", false);
    await expect(reopened.getByRole("table", {name: "Disk", exact: true})).toHaveCount(0);
  } finally {
    releaseFirstSample();
  }
});

for (const width of [1440, 900, 390]) {
  for (const colorScheme of ["light", "dark"] as const) {
    test(`managed worker resources stay in place at ${width}px in ${colorScheme}`, async ({page}, info) => {
      test.skip((width === 390) !== (info.project.name === "phone"));
      await page.setViewportSize({width, height: width === 390 ? 844 : 900});
      await page.emulateMedia({colorScheme});
      await checkWorkerResources(page, `${width} ${colorScheme}`);
    });
  }
}

function processStart(pid: number) {
  const stat = readFileSync(`/proc/${pid}/stat`, "utf8");
  return stat.slice(stat.lastIndexOf(")") + 2).split(" ")[19];
}

async function checkWorkerResources(page: Page, label: string) {
  const workerName = `Measured worker ${label}`;
  const stoppedName = `Stopped worker ${label}`;
  const running = await room.create(workerName);
  const stopped = await room.create(stoppedName);
  const app: ChildProcess = spawn("sleep", ["120"], {stdio: "ignore"});
  const exited = once(app, "exit");
  try {
    await once(app, "spawn");
    const pid = app.pid!;
    await room.report(running.member_id, {app_process: {pid, started: processStart(pid)}});
    await room.command(running.member_id, "pause");
    await room.report(stopped.member_id, {state: "stopped", sub_state: null});
    await page.clock.install();
    await room.load(page);
    const reads = observeReads(page);
    let releaseMeasurement!: () => void;
    const held = new Promise<void>(resolve => { releaseMeasurement = resolve; });
    await page.route(resourcesURL, async route => {
      await held;
      await route.continue();
    }, {times: 1});
    const card = await room.card(page, workerName);
    const fact = card.locator(".fact").filter({has: page.getByText("Resources", {exact: true})});
    const delivery = card.locator(".fact").filter({has: page.getByText("Delivery", {exact: true})});
    const geometry = async () => ({
      height: (await card.boundingBox())!.height,
      deliveryTop: (await delivery.locator("dt").boundingBox())!.y,
    });
    let before;
    try {
      await expect(fact.locator("dd")).toHaveText("measuring…");
      await expect(delivery).toContainText("Paused");
      await expect(delivery.locator("dt")).toBeVisible();
      await card.evaluate(async node => {
        for (let el: Element | null = node; el; el = el.parentElement) {
          await Promise.allSettled(el.getAnimations().map(animation => animation.finished));
        }
      });
      before = await geometry();
      await new Promise(resolve => setTimeout(resolve, 1500));
    } finally {
      releaseMeasurement();
    }
    await expect(fact).toContainText(/CPU (?:<0\.1|\d+(?:\.\d+)?)% · /);
    expect(await geometry()).toEqual(before);
    await expect.poll(() => card.evaluate(el => el.scrollWidth <= el.clientWidth)).toBe(true);
    expect(await boundsFindings(page, "Managed worker card", ".member-card, .member-sheet")).toEqual([]);
    expect((await new AxeBuilder({page}).withTags(scanTags).analyze()).violations).toEqual([]);
    await page.clock.fastForward(30_000);
    await expect.poll(() => reads.length).toBe(2);
    await closeMemberCard(page);
    await page.clock.fastForward(60_000);
    expect(reads).toHaveLength(2);
    const stoppedRead = page.waitForResponse(response => resourcesURL(new URL(response.url())));
    const stoppedCard = await room.card(page, stoppedName);
    const diagnostics = await (await stoppedRead).json();
    expect(diagnostics.groups).toContainEqual({kind: "worker", member_id: stopped.member_id, state: "not_running"});
    await expect(stoppedCard.getByText("Resources", {exact: true})).toHaveCount(0);
  } finally {
    app.kill("SIGTERM");
    await exited;
  }
}
