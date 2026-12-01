import {openPaired, expectPageConnected} from "./auth-helpers";
import {expect, test, webkit, type Page} from "./csp-test";
import {openRowMenu} from "./message-actions";

// AT-397 A-2 (tester-owned): focus inside an open portalled menu; the menu
// leaves the page without Escape (its owner closes it): focus is on its
// trigger's place, not on <main>. Runs in Chromium and in WebKit, on the
// channel row's menu, opened by keyboard and by pointer.
const mock = `http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}`;
const row = (page: Page) => page.locator("li").filter({has: page.locator(".channel-button", {hasText: "# ops"})}).first();
const active = (page: Page) => page.evaluate(() => {
  const element = document.activeElement as HTMLElement | null;
  return {tag: element?.tagName ?? "", cls: element?.className?.toString() ?? "", label: element?.getAttribute("aria-label") ?? "", inMain: !!element?.closest("main")};
});

async function openByKeyboard(page: Page, key = "ArrowDown") {
  const trigger = row(page).getByRole("button", {name: "Actions for # ops", exact: true});
  await row(page).hover();
  await trigger.focus();
  await trigger.press(key);
  const menu = page.locator("[role=menu][data-open]");
  await expect(menu).toBeVisible();
  await menu.getByRole("menuitem").first().focus();
  return menu;
}
async function openByPointer(page: Page) {
  const menu = await openRowMenu(page, row(page), "# ops");
  await menu.getByRole("menuitem").first().focus();
  return menu;
}
const removeWithoutEscape = (menu: ReturnType<Page["locator"]>) => menu.evaluate(element => element.remove());

async function run(page: Page, engine: string, key = "ArrowDown") {
  await openPaired(page);
  await expectPageConnected(page);
  await expect(row(page)).toBeVisible();

  // Keyboard open, popup removed under focus: focus is on the trigger.
  let menu = await openByKeyboard(page, key);
  expect((await active(page)).cls, `${engine}: focus starts inside the menu`).not.toContain("channel-actions");
  await removeWithoutEscape(menu);
  await expect.poll(async () => (await active(page)).cls, {message: `${engine}: keyboard (${key}) open, popup removed`}).toContain("channel-actions");
  expect((await active(page)).inMain, `${engine}: never main`).toBe(false);

  // Reset the page state for the pointer arm.
  await page.reload();
  await expectPageConnected(page);
  await expect(row(page)).toBeVisible();

  // Pointer open: Escape (a rule that names its target) and removal under focus land on the same element.
  menu = await openByPointer(page);
  await page.keyboard.press("Escape");
  await expect(page.locator("[role=menu][data-open]")).toHaveCount(0);
  const escaped = await active(page);
  await page.reload();
  await expectPageConnected(page);
  await expect(row(page)).toBeVisible();
  menu = await openByPointer(page);
  await removeWithoutEscape(menu);
  await expect.poll(async () => (await active(page)).cls, {message: `${engine}: pointer open, popup removed`}).toBe(escaped.cls);
  expect(escaped.cls, `${engine}: the pointer arm lands on a control of the row`).toMatch(/channel-(button|actions)/);
  expect((await active(page)).inMain).toBe(false);
}

test.beforeEach(async ({request}) => {
  await request.post(`${mock}/test/reset`);
  await request.post(`${mock}/test/seed-demo`);
});
test.afterAll(async ({request}) => { await request.post(`${mock}/test/reset`); });

for (const key of ["ArrowDown", "Enter", "Space"]) {
  test(`AT397 A-2 the channel menu removed under focus hands focus to its trigger, in Chromium, opened with ${key}`, async ({page}, info) => {
    test.skip(info.project.name !== "desktop", "pointer-hover menu; the phone opens it another way");
    await run(page, "chromium", key);
  });
}

test("AT397 A-2 the channel menu removed under focus hands focus to its trigger, in WebKit", async ({}, info) => {
  test.skip(info.project.name !== "desktop", "one WebKit run is sufficient");
  const browser = await webkit.launch({args: []});
  try {
    const context = await browser.newContext({viewport: {width: 1280, height: 900}});
    const page = await context.newPage();
    await run(page, "webkit");
  } finally { await browser.close(); }
});
