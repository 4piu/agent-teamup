import {expect, test, type Page} from "./csp-test";
import {openPaired, expectPageConnected} from "./auth-helpers";

// DSYS-1 A-4 (DS-1, ST-2): Tabs follow the WAI-ARIA tabs pattern, and Dialog and Sheet (now Base UI popups) keep page.md's focus rules:
// focus goes into the popup on open, Escape closes it, and focus returns to the control that opened it. At 390 px, by keyboard alone.
// The surfaces: Settings, channel details, Add agent (Create agent) and the member sheet.
const mock = `http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}`;
test.use({viewport: {width: 390, height: 844}, isMobile: true, hasTouch: true});
test.beforeEach(async ({request, page}, info) => {
  test.skip(info.project.name === "desktop", "one run, at phone width");
  await request.post(`${mock}/test/reset`);
  await request.post(`${mock}/test/seed-demo`);
  await openPaired(page);
  await expectPageConnected(page);
  await expect(page.locator("#message-scroller li[data-message-id]").first()).toBeVisible();
});
test.afterAll(async ({request}) => { await request.post(`${mock}/test/reset`); });

const focusInside = (page: Page, popup: ReturnType<Page["locator"]>) => expect.poll(() => popup.evaluate((element) => element.contains(document.activeElement))).toBe(true);
const press = async (page: Page, key: string) => { await page.keyboard.press(key); };
/** Focus an element with the keyboard's own path: Tab from the page start until it is reached. */
async function tabTo(page: Page, target: ReturnType<Page["locator"]>) {
  const element = await target.elementHandle();
  for (let index = 0; index < 120; index++) {
    if (await element!.evaluate((node) => node === document.activeElement)) return;
    await press(page, "Tab");
  }
  throw new Error(`not reached by Tab: ${target}`);
}

test("Settings tabs: arrows move between tabs, Home and End go to the ends, Tab leaves the strip", async ({page}) => {
  const opener = page.getByRole("button", {name: page.viewportSize()!.width <= 640 ? "More" : "Settings", exact: true});
  await tabTo(page, opener);
  await press(page, "Enter");
  if(page.viewportSize()!.width <= 640){await press(page,"End");await press(page,"Enter");}
  const panel = page.getByRole("dialog", {name: "Settings"});
  await expect(panel).toBeVisible();
  const tabs = panel.getByRole("tab");
  const count = await tabs.count();
  expect(count).toBeGreaterThan(2);
  await tabs.first().focus();
  await expect(tabs.first()).toBeFocused();
  await press(page, "ArrowRight");
  await expect(tabs.nth(1)).toBeFocused();
  await press(page, "ArrowLeft");
  await expect(tabs.first()).toBeFocused();
  await press(page, "End");
  await expect(tabs.nth(count - 1)).toBeFocused();
  await press(page, "Home");
  await expect(tabs.first()).toBeFocused();
  // A tab activates on Enter (and Space), as it does on click.
  await press(page, "ArrowRight");
  await expect(tabs.nth(1)).toBeFocused();
  await press(page, "Enter");
  await expect(tabs.nth(1)).toHaveAttribute("aria-selected", "true");
  // Tab leaves the strip: the next stop is no tab of it, and still inside the dialog.
  await press(page, "Tab");
  const state = await panel.evaluate((element) => ({inside: element.contains(document.activeElement), isTab: document.activeElement?.getAttribute("role") === "tab"}));
  expect(state).toEqual({inside: true, isTab: false});
});

async function expectFocusRules(page: Page, opener: ReturnType<Page["locator"]>, popup: ReturnType<Page["locator"]>) {
  await expect(popup).toBeVisible();
  await focusInside(page, popup);
  await press(page, "Escape");
  await expect(popup).toHaveCount(0);
  await expect(opener).toBeFocused();
}

test("Settings: focus goes in on open, Escape closes it, focus returns to Settings", async ({page}) => {
  const opener = page.getByRole("button", {name: page.viewportSize()!.width <= 640 ? "More" : "Settings", exact: true});
  await tabTo(page, opener);
  await press(page, "Enter");
  if(page.viewportSize()!.width <= 640){await press(page,"End");await press(page,"Enter");}
  await expectFocusRules(page, opener, page.getByRole("dialog", {name: "Settings"}));
});

test("Channel details: focus goes in on open, Escape closes it, focus returns to Edit channel", async ({page}) => {
  const opener = page.getByRole("button", {name: "Edit channel"});
  await tabTo(page, opener);
  await press(page, "Enter");
  await expectFocusRules(page, opener, page.getByRole("dialog", {name: /^# /}));
});

test("Add agent: focus goes in on open, Escape closes it, focus returns to Add agent", async ({page}) => {
  await page.getByRole("button", {name: "Members", exact: true}).click();
  await expect(page.locator("#roster-panel")).toBeVisible();
  const opener = page.getByRole("button", {name: "Add agent", exact: true});
  await opener.focus();
  await press(page, "Enter");
  await page.getByRole("menuitem", {name: "Create agent", exact: true}).focus();
  await press(page, "Enter");
  await expectFocusRules(page, opener, page.getByRole("dialog", {name: "Create agent", exact: true}));
});

test("Member sheet: focus goes in on open, Escape closes it, focus returns to the member's avatar", async ({page}) => {
  await page.getByRole("button", {name: "Members", exact: true}).click();
  await expect(page.locator("#roster-panel")).toBeVisible();
  const row = page.locator("#roster-panel .person").first();
  const opener = row.locator(".member-avatar-button");
  const sheet = page.locator('[data-slot="sheet-content"][role="dialog"]');
  await opener.focus();
  await press(page, "Enter");
  await expect(sheet).toHaveCount(1);
  await focusInside(page, sheet);
  await press(page, "Escape");
  await expect(sheet).toHaveCount(0);
  await expect(opener).toBeFocused();
});
