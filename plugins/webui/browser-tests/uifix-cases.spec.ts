import {expect, test, type Page} from "@playwright/test";
import {openPaired} from "./auth-helpers";
import {settleSeen} from "./seen-helpers";
import {p6Fixture} from "./p6-fixture";
import {personRow} from "./member-card-helpers";

// Spec UIFIX acceptance A-1..A-4 (page.md R-33, R-34, R-40, P-5). Oracles are the
// spec's texts and states; the loss is a real stream cut by the mock room
// (/test/recovery drop ends the open event stream), never page.setOffline alone.
const mock = `http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? "4179"}`;
const lossText = "Lost the live connection. Reconnecting…";
// Texts the live connection must never show again (UIFIX scope).
const removed = ["Disconnected.", "The room stopped.", "Reconnecting…", "Can't reach the room.", "The room returned an error."];

test.beforeEach(async ({request}) => {
  await request.post(`${mock}/test/reset`);
  await request.post(`${mock}/test/seed-demo`);
});
test.afterEach(async ({request}) => {await request.post(`${mock}/test/reset`);});

async function connected(page: Page) {
  await openPaired(page);
  await expect(page.locator(".connection"), "setup: stream opened before the loss").toHaveAttribute("data-state", "connected");
  await settleSeen(page);
}

// Records every text the connection label or any element shows, from now on.
async function watchTexts(page: Page) {
  await page.evaluate(removedTexts => {
    const seen = {label: new Set<string>(), removed: new Set<string>(), retry: 0};
    (window as any).__uifix = seen;
    const scan = () => {
      const label = document.querySelector(".connection");
      if (label) seen.label.add((label.textContent ?? "").trim());
      for (const el of document.querySelectorAll("body *")) {
        if (el.children.length === 0) {
          const text = (el.textContent ?? "").trim();
          if (removedTexts.includes(text)) seen.removed.add(text);
        }
      }
      if ([...document.querySelectorAll("button")].some(b => (b.textContent ?? "").trim() === "Retry")) seen.retry++;
    };
    new MutationObserver(scan).observe(document.documentElement, {subtree: true, childList: true, characterData: true, attributes: true});
    scan();
  }, removed);
}
const watched = (page: Page) => page.evaluate(() => {
  const s = (window as any).__uifix;
  return {label: [...s.label], removed: [...s.removed], retry: s.retry as number};
});

test("A-1 an invalid frame is a loss: one notice, no Retry, automatic recovery", async ({page}) => {
  await connected(page);
  await watchTexts(page);
  const at = Date.now();
  expect((await page.request.post(`${mock}/test/invalid-durable-event`)).ok()).toBe(true);
  await expect(page.getByText(lossText, {exact: true})).toBeVisible({timeout: Math.max(1, at + 1000 - Date.now())});
  await expect(page.getByRole("button", {name: "Retry", exact: true})).toHaveCount(0);
  // within one backoff step (250 ms) plus the request
  await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected", {timeout: 3000});
  await expect(page.getByText(lossText, {exact: true})).toHaveCount(0);
  await expect(page.getByText(/Connected(?: again)?/, {exact: true})).toHaveCount(0);
  const seen = await watched(page);
  expect(seen.retry, "no Retry button at any moment").toBe(0);
  expect(seen.removed, "no removed connection text at any moment").toEqual([]);
});

test("A-2 a failed re-read after reconnect (500 twice) shows only the loss notice until connected", async ({page}) => {
  await connected(page);
  await watchTexts(page);
  // The first reopened stream fails before it opens, so the page makes its
  // guarded re-read (room/instructions) before the next attempt: it answers 500 twice.
  let streamFails = 2, readFails = 2, reads = 0;
  await page.route(url => url.pathname.endsWith("/api/v1/events"), route => {
    if (streamFails-- > 0) return route.abort("failed");
    return route.continue();
  });
  await page.route(url => url.pathname.endsWith("/api/v1/room/instructions"), route => {
    reads++;
    if (readFails-- > 0) return route.fulfill({status: 500, contentType: "application/json", body: JSON.stringify({code: "internal", message: "fixture"})});
    return route.continue();
  });
  expect((await page.request.post(`${mock}/test/recovery`, {data: {drop: true, quiet: true}})).ok()).toBe(true);
  await expect(page.getByText(lossText, {exact: true})).toBeVisible({timeout: 1000});
  // While the re-reads fail, the notice is the only connection text and there is no Retry.
  await expect.poll(() => reads, {timeout: 20_000}).toBeGreaterThanOrEqual(1);
  await expect(page.getByText(lossText, {exact: true})).toBeVisible();
  // every loss is the one `lost` state of the connection state machine (page.md 4.3)
  await expect(page.locator(".connection")).toHaveAttribute("data-state", "lost");
  await expect(page.getByRole("button", {name: "Retry", exact: true})).toHaveCount(0);
  await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected", {timeout: 20_000});
  await expect(page.getByText(lossText, {exact: true})).toHaveCount(0);
  const seen = await watched(page);
  expect(seen.retry, "no Retry button until connected").toBe(0);
  expect(seen.removed, "no removed connection text until connected").toEqual([]);
});

test("A-3 the room stopped for 30 s and started: the hidden label only reads Connecting…", async ({page}) => {
  test.setTimeout(90_000);
  await connected(page);
  await watchTexts(page);
  // The room is stopped: its stream is cut and every request to it is refused.
  const refuse = (route: import("@playwright/test").Route) => route.abort("connectionrefused");
  const roomUrl = (url: URL) => url.pathname.includes("/api/v1/");
  await page.route(roomUrl, refuse);
  expect((await page.request.post(`${mock}/test/recovery`, {data: {drop: true, quiet: true}})).ok()).toBe(true);
  await expect(page.getByText(lossText, {exact: true})).toBeVisible({timeout: 1000});
  await page.waitForTimeout(30_000);
  await expect(page.getByText(lossText, {exact: true})).toBeVisible();
  const during = await watched(page);
  expect(during.label.filter(text => text !== "" && text !== "Connecting…"), "while the room is stopped the label only reads Connecting…").toEqual([]);
  expect(during.removed, "while the room is stopped no Disconnected or room-stopped text appears").toEqual([]);
  await page.unroute(roomUrl, refuse);
  await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected", {timeout: 11_000});
  await expect(page.getByText(lossText, {exact: true})).toHaveCount(0);
  const seen = await watched(page);
  expect(seen.label.filter(text => text !== "" && text !== "Connecting…"), "the label only ever reads Connecting…").toEqual([]);
  expect(seen.removed, "no Disconnected or room-stopped text appears").toEqual([]);
  await expect(page.getByText(/Disconnected/)).toHaveCount(0);
});

test("A-4 an offline agent run by its own app with mail paused shows Mail paused beside the grey dot", async ({page}) => {
  const fixture = await p6Fixture(page);
  await fixture.member({control_mode: "byoc", worker: null, presence: "offline", mail_paused: true, activity: null});
  await openPaired(page);
  await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
  if (page.viewportSize()!.width < 640) await page.getByRole("button", {name: "Members", exact: true}).click();
  const row = personRow(page, "opencode-worker a1b2c3");
  await expect(row.locator(".person-badge")).toHaveText("Mail paused");
  await expect(row.locator('.presence-dot[data-online="false"]')).toBeVisible();
  await expect(row.locator(".person-badge")).not.toContainText(/Online|Offline/);
});
