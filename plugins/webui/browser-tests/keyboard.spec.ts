import {expect, test, type Page} from "@playwright/test";

// Phase 6 of the Web UI polish plan: a keyboard-only walk of the whole page
// at every viewport. Each Tab stop must be on screen, not hidden under
// another element, and show a focus indicator; the walk must come back
// round (no trap outside a dialog); and the core tasks must be doable
// without a pointer.
const mock = "http://127.0.0.1:4179";
const sizes = [{width: 1440, height: 900}, {width: 850, height: 900}, {width: 833, height: 700}, {width: 390, height: 844}, {width: 320, height: 568}, {width: 640, height: 360}];

async function loadDemo(page: Page) {
  await page.goto("./#test-secret");
  await expect(page.getByRole("status").filter({hasText: "Connected"})).toBeVisible();
  await expect(page.locator("#message-scroller li[data-message-id]").first()).toBeVisible();
}

interface Stop { label: string; visible: boolean; covered: boolean; indicator: boolean }
// Describes the focused element after the browser has scrolled it into view.
async function focusedStop(page: Page): Promise<Stop | null> {
  return page.evaluate(() => {
    const element = document.activeElement as HTMLElement | null;
    if (!element || element === document.body) return null;
    const box = element.getBoundingClientRect();
    const x = Math.min(Math.max(box.left + box.width / 2, 0), innerWidth - 1);
    const y = Math.min(Math.max(box.top + box.height / 2, 0), innerHeight - 1);
    const visible = box.width > 0 && box.height > 0 && box.right > 0 && box.bottom > 0 && box.left < innerWidth && box.top < innerHeight;
    const hit = document.elementFromPoint(x, y);
    const covered = !(hit && (element.contains(hit) || hit.contains(element) || (element instanceof HTMLInputElement && element.labels?.[0]?.contains(hit))));
    const style = getComputedStyle(element);
    const indicator = (style.outlineStyle !== "none" && Number.parseFloat(style.outlineWidth) > 0) || style.boxShadow !== "none";
    const name = element.getAttribute("aria-label") ?? (element instanceof HTMLInputElement ? `${element.type} ${element.labels?.[0]?.textContent?.trim().slice(0, 30) ?? ""} @${Math.round(box.top)}` : element.textContent?.trim().slice(0, 40)) ?? "";
    return {label: `${element.tagName.toLowerCase()}${element.id ? `#${element.id}` : ""} "${name}"`, visible, covered, indicator};
  });
}

test.beforeEach(async ({request}) => {
  await request.post(`${mock}/test/reset`);
  await request.post(`${mock}/test/seed-demo`);
});
test.afterAll(async ({request}) => { await request.post(`${mock}/test/reset`); });

// Presses Tab until the target holds focus, using keys only; fails if it is
// not reached within the bound (an unreachable control, or a lost focus).
async function tabTo(page: Page, target: ReturnType<Page["locator"]>, bound = 200) {
  const element = await target.elementHandle();
  for (let index = 0; index < bound; index++) {
    if (await element!.evaluate((node) => node === document.activeElement)) return;
    await page.keyboard.press("Tab");
  }
  throw new Error(`not reached with ${bound} Tab presses: ${target}`);
}

for (const size of sizes) {
  test(`every Tab stop is visible, unobscured and indicated, and the walk returns to the first at ${size.width}×${size.height}`, async ({page}) => {
    await page.setViewportSize(size);
    await loadDemo(page);
    const problems: string[] = [];
    const seen: string[] = [];
    await page.keyboard.press("Tab");
    // The first stop, kept by identity: the walk must come back to it.
    const first = await page.evaluateHandle(() => document.activeElement!);
    let returnedToFirst = false;
    let bodyStops = 0;
    for (let index = 0; index < 400; index++) {
      if (index > 0) {
        await page.keyboard.press("Tab");
        if (await first.evaluate((node) => node === document.activeElement)) { returnedToFirst = true; break; }
      }
      const stop = await focusedStop(page);
      // Chromium passes focus through the document once per cycle.
      if (!stop) { bodyStops++; continue; }
      seen.push(stop.label);
      if (!stop.visible) problems.push(`off screen: ${stop.label}`);
      else if (stop.covered) problems.push(`covered: ${stop.label}`);
      if (!stop.indicator) problems.push(`no focus indicator: ${stop.label}`);
    }
    expect(returnedToFirst, "the walk comes back to the first stop").toBe(true);
    expect(bodyStops, "focus passes through the document at most once").toBeLessThanOrEqual(1);
    expect(seen.length).toBeGreaterThan(10);
    expect(problems).toEqual([]);
  });

  test(`a message is replied to and sent with Tab and Enter alone at ${size.width}×${size.height}`, async ({page, request}) => {
    await page.setViewportSize(size);
    await loadDemo(page);
    await page.keyboard.press("Tab");
    // The first stop is the skip link to the conversation.
    await expect(page.getByRole("link", {name: /Skip to messages/i})).toBeFocused();
    await page.keyboard.press("Enter");
    const message = page.locator('#message-scroller li[data-message-id="msg_079"]');
    await tabTo(page, message.getByRole("button", {name: "Message actions"}));
    await page.keyboard.press("Enter");
    await page.keyboard.press("Tab");
    await expect(message.getByRole("button", {name: "Reply", exact: true})).toBeFocused();
    await page.keyboard.press("Enter");
    await expect(page.locator("#composer-text")).toBeFocused();
    await page.keyboard.type("Keyboard-only reply");
    await page.keyboard.press("Control+Enter");
    await expect.poll(async () => (await (await request.get(`${mock}/test/last-message`)).json())?.content?.text).toBe("Keyboard-only reply");
  });

  test(`every dialog is reached, held and left with the keyboard at ${size.width}×${size.height}`, async ({page}) => {
    await page.setViewportSize(size);
    await loadDemo(page);
    for (const [opener, dialog] of [["Channel details", /^# /], ["Room admin", "Room administration"], ["Runtime / Workers", "Runtime and workers"]] as const) {
      const button = page.getByRole("button", {name: opener});
      await tabTo(page, button);
      await page.keyboard.press("Enter");
      const panel = page.getByRole("dialog", {name: dialog});
      await expect(panel.getByRole("button", {name: "Close"})).toBeFocused();
      for (let index = 0; index < 60; index++) {
        await page.keyboard.press("Tab");
        const inside = await panel.evaluate((element) => element.contains(document.activeElement) ? "" : `${document.activeElement?.tagName} ${document.activeElement?.textContent?.slice(0, 40)}`);
        expect(inside, `${opener}: Tab ${index + 1} left the dialog`).toBe("");
      }
      await page.keyboard.press("Escape");
      await expect(panel).toHaveCount(0);
      await expect(button).toBeFocused();
    }
  });
}

test("landmarks and headings give screen-reader users a map of the page", async ({page}) => {
  await loadDemo(page);
  await expect(page.getByRole("banner")).toHaveCount(1);
  await expect(page.getByRole("main")).toHaveCount(1);
  await expect(page.getByRole("navigation", {name: "Skip links"})).toHaveCount(1);
  // On a phone the channel and people drawers join the tree when opened.
  const drawers = page.viewportSize()!.width >= 600 ? 1 : 0;
  await expect(page.getByRole("navigation", {name: "Channels"})).toHaveCount(drawers);
  await expect(page.getByRole("complementary", {name: "People"})).toHaveCount(drawers);
  await expect(page.getByRole("region", {name: "Messages in # global"})).toHaveCount(1);
  await expect(page.getByRole("form", {name: "Compose in # global"})).toHaveCount(1);
  const levels = await page.evaluate(() => [...document.querySelectorAll("h1, h2, h3, h4, h5, h6")].map((heading) => Number(heading.tagName[1])));
  expect(levels.filter((level) => level === 1)).toHaveLength(1);
  // No heading skips a level below the one before it.
  levels.forEach((level, index) => { if (index > 0) expect(level, `heading ${index + 1}`).toBeLessThanOrEqual(levels[index - 1] + 1); });
});
