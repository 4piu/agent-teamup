import {openPaired} from "./auth-helpers";
import {expect, test, type Page} from "@playwright/test";

// AT-122: a trusted browser goes straight to the app. The overlay shows only for a failed connection (after one silent retry)
// and for a browser that must pair again, never while an activation is running.
const mock = `http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}`;
/**
 * The no-flash oracle (A1). It reads every MutationRecord, not the DOM when a callback happens to run: an overlay or an inert
 * attribute that appears and is removed within one task is still recorded. `watchGate` is defined in an init script, before any
 * page script and so before an activation starts, and the page's own watcher (`gateFlash`) is the one the tests read.
 */
type Flash = {overlay: boolean; inert: boolean};
const flashed = (page: Page) => page.evaluate(() => (window as unknown as {gateFlash: Flash}).gateFlash);
function installGateWatcher() {
  const gate = ".authenticated-content";
  const watch = (): Flash => {
    const flash = {overlay: false, inert: false};
    const touched = (node: Node, selector: string) => node instanceof Element && (node.matches(selector) || node.querySelector(selector) !== null);
    new MutationObserver((records) => {
      for (const record of records) {
        if (record.type === "childList") {
          for (const node of record.addedNodes) {
            if (touched(node, ".auth-overlay")) flash.overlay = true;
            if (touched(node, `${gate}[inert], ${gate}[aria-hidden]`)) flash.inert = true;
          }
        } else if (record.type === "attributes" && record.target instanceof Element && record.target.matches(gate) && record.oldValue === null) flash.inert = true;
      }
    }).observe(document, {subtree: true, childList: true, attributes: true, attributeFilter: ["inert", "aria-hidden"], attributeOldValue: true});
    return flash;
  };
  (window as unknown as {watchGate: () => Flash}).watchGate = watch;
  (window as unknown as {gateFlash: Flash}).gateFlash = watch();
}
async function visibility(page: Page, value: "hidden" | "visible") {
  await page.evaluate((state) => {Object.defineProperty(document, "visibilityState", {configurable: true, value: state});document.dispatchEvent(new Event("visibilitychange"));}, value);
}
test.beforeEach(async ({page, request}) => {
  await request.post(`${mock}/test/reset`);
  await request.post(`${mock}/test/seed-demo`);
  // Installed before any page script, so before the delayed activation starts.
  await page.addInitScript(installGateWatcher);
});
test.afterAll(async ({request}) => { await request.post(`${mock}/test/reset`); });

test("self-test: the watcher catches an overlay or an inert attribute that appears and is removed within one task", async ({page}) => {
  await page.goto("about:blank");
  const result = await page.evaluate(async () => {
    const watch = (window as unknown as {watchGate: () => {overlay: boolean; inert: boolean}}).watchGate;
    const quiet = watch(), overlayFlash = watch(), inertFlash = watch(), addedInert = watch();
    // Nothing happens to the first watcher's targets: it must stay false.
    const frame = document.createElement("div");frame.className = "authenticated-content";document.body.append(frame);
    await Promise.resolve();
    const afterQuiet = {...quiet};
    // Within one task, with no await between: an overlay inserted then removed, and inert set then cleared.
    const overlay = document.createElement("div");overlay.className = "auth-overlay";document.body.append(overlay);overlay.remove();
    frame.setAttribute("inert", "");frame.removeAttribute("inert");
    await Promise.resolve();
    const afterBoth = {overlay: overlayFlash.overlay, inert: inertFlash.inert};
    // An element created already inert is caught as an added subtree.
    const born = document.createElement("div");born.className = "authenticated-content";born.setAttribute("aria-hidden", "true");document.body.append(born);born.remove();
    await Promise.resolve();
    return {afterQuiet, afterBoth, added: addedInert.inert};
  });
  expect(result.afterQuiet).toEqual({overlay: false, inert: false});
  expect(result.afterBoth).toEqual({overlay: true, inert: true});
  expect(result.added).toBe(true);
});

test("C-1: a slow first activation shows no overlay and leaves the app interactive", async ({page}) => {
  await page.route("**/browser-session:activate", async (route) => { await new Promise((resolve) => setTimeout(resolve, 3000)); await route.continue(); });
  await openPaired(page);
  await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected", {timeout: 15_000});
  await expect(page.getByRole("textbox", {name: "Message", exact: true})).toBeVisible();
  expect(await flashed(page)).toEqual({overlay: false, inert: false});
});

test("C-6: returning to a visible tab re-activates without the overlay or an inert app", async ({page}) => {
  await openPaired(page);
  await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
  let activations = 0;
  await page.route("**/browser-session:activate", async (route) => { activations++; await new Promise((resolve) => setTimeout(resolve, 2000)); await route.continue(); });
  await visibility(page, "hidden");
  await visibility(page, "visible");
  await expect.poll(() => activations).toBe(1);
  await page.waitForTimeout(2500);
  expect(activations).toBe(1);
  expect(await flashed(page)).toEqual({overlay: false, inert: false});
});

test("C-7: one failed activation followed by a successful retry never shows the overlay", async ({page}) => {
  let attempts = 0;
  await page.route("**/browser-session:activate", async (route) => {
    attempts++;
    if (attempts === 1) return route.fulfill({status: 503, contentType: "application/json", body: JSON.stringify({error: {code: "unavailable"}})});
    return route.continue();
  });
  await openPaired(page);
  await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected", {timeout: 15_000});
  expect(attempts).toBe(2);
  expect(await flashed(page)).toEqual({overlay: false, inert: false});
});

test("a failed retry shows Can't reach the room. with Try again and no project-address link; Try again recovers", async ({page}) => {
  let attempts = 0, failing = true;
  await page.route("**/browser-session:activate", async (route) => {
    attempts++;
    if (failing) return route.fulfill({status: 503, contentType: "application/json", body: JSON.stringify({error: {code: "unavailable"}})});
    return route.continue();
  });
  await openPaired(page);
  const dialog = page.getByRole("dialog", {name: "Browser connection", exact: true});
  await expect(dialog).toBeVisible({timeout: 15_000});
  expect(attempts).toBe(2);
  await expect(dialog.getByRole("alert")).toHaveText("Can't reach the room.");
  await expect(dialog.getByRole("link", {name: "Open project address"})).toHaveCount(0);
  failing = false;
  await dialog.getByRole("button", {name: "Try again", exact: true}).click();
  await expect(dialog).toHaveCount(0);
  await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
  expect(attempts).toBe(3);
});

test("C-13: after the server restarts and forgets the activation, the open tab re-activates silently and keeps working", async ({page, request}) => {
  await openPaired(page);
  await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
  let activations = 0;
  await page.route("**/browser-session:activate", async (route) => { activations++; await route.continue(); });
  // The mock forgets every activation and ends the streams, as a restarted launcher does; the trust cookie stays valid.
  await request.post(`${mock}/test/auth`, {data: {restart: true}});
  await expect.poll(() => activations, {timeout: 20_000}).toBe(1);
  await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected", {timeout: 20_000});
  const composer = page.getByRole("textbox", {name: "Message", exact: true});
  await composer.fill("sent after the restart");
  await page.getByRole("button", {name: "Send message", exact: true}).click();
  await expect(page.locator("[data-message-id]").filter({hasText: "sent after the restart"})).toBeVisible();
  expect(activations).toBe(1);
  expect(await flashed(page)).toEqual({overlay: false, inert: false});
});

test("C-8: a denied browser still shows its message and the project-address link, after one attempt", async ({page}) => {
  let attempts = 0;
  await page.route("**/browser-session:activate", (route) => { attempts++; return route.fulfill({status: 401, contentType: "application/json", body: JSON.stringify({error: {code: "expired", message: "This browser was unused too long and must be paired again."}})}); });
  await openPaired(page);
  const dialog = page.getByRole("dialog", {name: "Browser connection", exact: true});
  await expect(dialog.getByRole("alert")).toHaveText("This browser was unused too long and must be paired again.");
  await expect(dialog.getByRole("link", {name: "Open project address"})).toBeVisible();
  await expect(dialog.getByRole("button", {name: "Try again"})).toHaveCount(0);
  await page.waitForTimeout(2500);
  expect(attempts).toBe(1);
});
