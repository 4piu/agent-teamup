import {expect, test} from "./csp-test";
import {openPaired} from "./auth-helpers";

// Amendment A3: the roster's default width is 380 px, capped to 30vw at narrow desktop widths; a stored width is kept, and the conversation keeps its minimum.
const mock = `http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}`;
const scoped = (name: string) => `teamup.webui.v1:${JSON.stringify(["prj_browser_test", "/test-launch/", name])}`;

test.beforeEach(async ({request}, info) => {
  test.skip(info.project.name !== "desktop", "the panels are side by side only on a wide screen");
  await request.post(`${mock}/test/reset`);
});
test.afterAll(async ({request}) => { await request.post(`${mock}/test/reset`); });

test("C-A3.1: at 1440 px every name of 18 characters or fewer shows in full beside its badge", async ({page, request}) => {
  await request.post(`${mock}/test/seed-real`);
  await page.setViewportSize({width: 1440, height: 900});
  await openPaired(page);
  await expect(page.locator("#roster-panel .person").first()).toBeVisible();
  const width = await page.locator("#roster-panel").evaluate((element) => Math.round(element.getBoundingClientRect().width));
  expect(width).toBe(380);
  const rows = await page.locator("#roster-panel .person").evaluateAll((items) => items.map((item) => {
    const name = item.querySelector<HTMLElement>(".person-name")!;
    const badge = item.querySelector<HTMLElement>(".person-badge");
    return {text: name.textContent ?? "", cut: name.scrollWidth > name.clientWidth, badge: badge?.textContent ?? null, badgeWidth: badge?.getBoundingClientRect().width ?? null, shrunk: badge ? badge.scrollWidth > badge.clientWidth : false};
  }));
  expect(rows.length).toBeGreaterThan(8);
  const short = rows.filter((row) => row.text.length <= 18);
  expect(short.length).toBeGreaterThanOrEqual(3);
  for (const row of short) expect(row.cut, `${row.text} is cut`).toBe(false);
  // The widest badge, "Unavailable", is among the rows, and no badge was squeezed.
  expect(rows.some((row) => row.badge === "Unavailable")).toBe(true);
  for (const row of rows.filter((item) => item.badge !== null)) expect(row.shrunk, `${row.badge} is squeezed`).toBe(false);
  // A long name is the one that gives way, and keeps its full text as the tooltip.
  const long = page.locator("#roster-panel .person-name").filter({hasText: "Alexander-Montgomery"});
  await expect(long).toHaveAttribute("title", /Alexander-Montgomery-Featherstonehaugh-Cholmondeley/);
  // The cut name is still whole to assistive technology: its own text, and the names of the row's controls.
  const full = (await long.getAttribute("title"))!;
  expect(await long.locator("bdi").evaluate((element) => element.scrollWidth > element.clientWidth)).toBe(true);
  await expect(long).toHaveText(full);
  const row = page.locator("#roster-panel .person").filter({has: page.locator(".person-name", {hasText: "Alexander-Montgomery"})});
  await expect(row.getByRole("button", {name: new RegExp(`^${full}, (online|offline)$`)})).toHaveCount(1);
  await expect(row.getByRole("button", {name: `Actions for ${full}`})).toHaveCount(1);
});

test("C-A3.2: a stored 304 px width is still applied after reload", async ({page, request}) => {
  await request.post(`${mock}/test/seed-demo`);
  await page.setViewportSize({width: 1440, height: 900});
  await page.addInitScript(([key]) => { if (!localStorage.getItem(key)) localStorage.setItem(key, "304"); }, [scoped("width.roster")]);
  await openPaired(page);
  const measure = () => page.locator("#roster-panel").evaluate((element) => Math.round(element.getBoundingClientRect().width));
  await expect.poll(measure).toBe(304);
  await page.reload();
  await expect(page.locator("#roster-panel .person").first()).toBeVisible();
  await expect.poll(measure).toBe(304);
});

test("C-A3.3: the conversation column keeps its 20 rem minimum at 1024 px with both panels at their defaults", async ({page, request}) => {
  await request.post(`${mock}/test/seed-demo`);
  await page.setViewportSize({width: 1024, height: 800});
  await openPaired(page);
  await expect(page.locator("#roster-panel .person").first()).toBeVisible();
  const widths = await page.evaluate(() => ({
    roster: document.querySelector("#roster-panel")!.getBoundingClientRect().width,
    conversation: document.querySelector("main#main-content")!.getBoundingClientRect().width,
    rem: parseFloat(getComputedStyle(document.documentElement).fontSize),
    overflow: document.documentElement.scrollWidth - document.documentElement.clientWidth}));
  // AT-337 keeps the 380 px default above 75rem and caps it to 30vw below that breakpoint.
  expect(Math.round(widths.roster)).toBe(Math.round(Math.min(380, 1024 * .30)));
  expect(widths.conversation).toBeGreaterThanOrEqual(20 * widths.rem - 1);
  expect(widths.overflow).toBeLessThanOrEqual(0);
});
