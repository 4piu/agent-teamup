import {openPaired} from "./auth-helpers";
import {expect, test, type Page} from "@playwright/test";

// AT-122: a trusted browser goes straight to the app. The overlay shows only for a failed connection (after one silent retry)
// and for a browser that must pair again, never while an activation is running.
const mock = "http://127.0.0.1:4179";
/** Whether, in any frame since the page began, the overlay was inserted or the app gained inert or aria-hidden (A1: observed, not sampled). */
const flashed = (page: Page) => page.evaluate(() => (window as unknown as {gateFlash: {overlay: boolean; inert: boolean}}).gateFlash);
async function visibility(page: Page, value: "hidden" | "visible") {
  await page.evaluate((state) => {Object.defineProperty(document, "visibilityState", {configurable: true, value: state});document.dispatchEvent(new Event("visibilitychange"));}, value);
}
test.beforeEach(async ({page, request}) => {
  await request.post(`${mock}/test/reset`);
  await request.post(`${mock}/test/seed-demo`);
  // Installed before any page script, so before the delayed activation starts: it sees every frame, not only when a test looks.
  await page.addInitScript(() => {
    const flash = {overlay: false, inert: false};
    (window as unknown as {gateFlash: typeof flash}).gateFlash = flash;
    const check = () => {
      if (document.querySelector(".auth-overlay")) flash.overlay = true;
      const content = document.querySelector(".authenticated-content");
      if (content && (content.hasAttribute("inert") || content.hasAttribute("aria-hidden"))) flash.inert = true;
    };
    new MutationObserver(check).observe(document, {subtree: true, childList: true, attributes: true, attributeFilter: ["inert", "aria-hidden"]});
  });
});
test.afterAll(async ({request}) => { await request.post(`${mock}/test/reset`); });

test("C-1: a slow first activation shows no overlay and leaves the app interactive", async ({page}) => {
  await page.route("**/browser-session:activate", async (route) => { await new Promise((resolve) => setTimeout(resolve, 3000)); await route.continue(); });
  await openPaired(page);
  await expect(page.getByRole("status").filter({hasText: "Connected"})).toBeVisible({timeout: 15_000});
  await expect(page.getByRole("textbox", {name: "Message", exact: true})).toBeVisible();
  expect(await flashed(page)).toEqual({overlay: false, inert: false});
});

test("C-6: returning to a visible tab re-activates without the overlay or an inert app", async ({page}) => {
  await openPaired(page);
  await expect(page.getByRole("status").filter({hasText: "Connected"})).toBeVisible();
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
  await expect(page.getByRole("status").filter({hasText: "Connected"})).toBeVisible({timeout: 15_000});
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
  await expect(page.getByRole("status").filter({hasText: "Connected"})).toBeVisible();
  expect(attempts).toBe(3);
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
