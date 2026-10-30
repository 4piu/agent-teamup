import {openPaired} from "./auth-helpers";
import {expect, test, type Locator} from "@playwright/test";
import {memberCard, openMemberCard, personRow} from "./member-card-helpers";

// Contract A5 item 4 (artboards 5 and 6): at 390 px the header Channels and Members buttons and every sheet's Close are at
// least 44 x 44, and nothing scrolls sideways.
const mock = `http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}`;
const size = async (locator: Locator) => { const box = (await locator.boundingBox())!; return {width: Math.round(box.width), height: Math.round(box.height)}; };
const sideways = (page: import("@playwright/test").Page) => page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth);

test.beforeEach(async ({page, request}) => {
  await request.post(`${mock}/test/reset`);
  await request.post(`${mock}/test/seed-demo`);
  await page.setViewportSize({width: 390, height: 844});
  await openPaired(page);
  await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
});
test.afterAll(async ({request}) => { await request.post(`${mock}/test/reset`); });

test("the header Channels and Members buttons are 44 x 44 and the page does not scroll sideways", async ({page}) => {
  for (const name of ["Channels", "Members"]) {
    const box = await size(page.getByRole("button", {name, exact: true}));
    expect(box.width, `${name} width`).toBeGreaterThanOrEqual(44);
    expect(box.height, `${name} height`).toBeGreaterThanOrEqual(44);
  }
  expect(await sideways(page)).toBe(0);
});

test("a member sheet's Close is 44 x 44 and the sheet does not scroll sideways", async ({page}) => {
  await page.getByRole("button", {name: "Members", exact: true}).click();
  await openMemberCard(page, personRow(page, "Codex"));
  const close = memberCard(page).getByRole("button", {name: "Close", exact: true});
  const box = await size(close);
  expect(box.width).toBeGreaterThanOrEqual(44);
  expect(box.height).toBeGreaterThanOrEqual(44);
  expect(await sideways(page)).toBe(0);
  await page.screenshot({path: test.info().outputPath("member-sheet-close-390.png")});
});
