import {channels} from "../frontend/src/color";
import {openPaired} from "./auth-helpers";
import {expect, test, type Page} from "./csp-test";
import {closeMemberCard, memberCard, openMemberCard, personRow} from "./member-card-helpers";

// AT-46: the presence dot, the activity line, the profile card and the limit bars.
const mock = `http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}`;
const claude = "Claude 98d7fe32";

async function load(page: Page) {
  await openPaired(page);
  await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
  if (page.viewportSize()!.width < 600) await page.getByRole("button", {name: "Members", exact: true}).click();
}
const touch = (page: Page) => page.viewportSize()!.width < 600;

test.beforeEach(async ({request}) => {
  await request.post(`${mock}/test/reset`);
  await request.post(`${mock}/test/seed-demo`);
});
test.afterAll(async ({request}) => { await request.post(`${mock}/test/reset`); });

test("hovering opens the card, and a pass-through does not", async ({page}, testInfo) => {
  test.skip(testInfo.project.name !== "desktop", "hover is a pointer behaviour");
  await load(page);
  const trigger = personRow(page, claude).locator(".member-avatar-button");
  await trigger.hover();
  await page.mouse.move(700, 450);
  await page.waitForTimeout(600);
  await expect(memberCard(page)).toHaveCount(0);
  await openMemberCard(page, personRow(page, claude));
  await expect(trigger).toHaveAttribute("aria-expanded", "true");
});

test("the pointer can move onto the card; leaving both closes it", async ({page}, testInfo) => {
  test.skip(testInfo.project.name !== "desktop", "hover is a pointer behaviour");
  await load(page);
  const card = await openMemberCard(page, personRow(page, claude));
  const box = (await card.boundingBox())!;
  await page.mouse.move(box.x + box.width / 2, box.y + box.height / 2, {steps: 8});
  await page.waitForTimeout(500);
  await expect(card).toBeVisible();
  await page.mouse.move(640, 880, {steps: 4});
  await expect(memberCard(page)).toHaveCount(0);
});

test("keyboard focus opens the card, which the avatar's description reads, and Escape closes it", async ({page}, testInfo) => {
  test.skip(touch(page), "keyboard focus flow");
  await load(page);
  const trigger = personRow(page, claude).locator(".member-avatar-button");
  await page.keyboard.press("Tab");
  await trigger.focus();
  await expect(memberCard(page)).toBeVisible();
  const id = (await memberCard(page).locator(".member-card-content").getAttribute("id"))!;
  await expect(trigger).toHaveAttribute("aria-describedby", id);
  await expect(trigger).toHaveAccessibleDescription(/Claude 98d7fe32.*Busy.*Model.*claude-opus-5-5/s);
  await page.keyboard.press("Escape");
  await expect(memberCard(page)).toHaveCount(0);
  await expect(trigger).not.toHaveAttribute("aria-describedby", /.+/);
  await expect(trigger).toBeFocused();
  // Moving focus away closes it too.
  await page.keyboard.press("Shift+Tab");
  await page.keyboard.press("Tab");
  await expect(memberCard(page)).toBeVisible();
  await page.keyboard.press("Tab");
  await expect(memberCard(page)).toHaveCount(0);
  expect(testInfo.project.name).toBe("desktop");
});

test("a tap opens the card as a sheet, and Close, Escape and a tap outside close it", async ({page}) => {
  test.skip(!touch(page), "tap is a touch behaviour");
  await load(page);
  const trigger = personRow(page, claude).locator(".member-avatar-button");
  await trigger.tap();
  const sheet = page.locator(".member-sheet");
  await expect(sheet).toBeVisible();
  await expect(sheet.getByRole("button", {name: "Close", exact: true})).toBeVisible();
  await sheet.getByRole("button", {name: "Close", exact: true}).tap();
  await expect(sheet).toHaveCount(0);
  await trigger.tap();
  await expect(sheet).toBeVisible();
  await page.keyboard.press("Escape");
  await expect(sheet).toHaveCount(0);
  await trigger.tap();
  await expect(sheet).toBeVisible();
  await page.touchscreen.tap(195, 40);
  await expect(sheet).toHaveCount(0);
});

test("Escape closes the card and leaves the open members drawer", async ({page}) => {
  test.skip(!touch(page), "the drawer is the phone layout");
  await load(page);
  await openMemberCard(page, personRow(page, claude));
  await page.keyboard.press("Escape");
  await expect(memberCard(page)).toHaveCount(0);
  await expect(page.locator("#roster-panel")).toBeVisible();
  await expect(page.locator("#roster-panel")).toHaveAttribute("data-open", "true");
});

test("a person's card shows the status and presence, with no agent-only rows", async ({page}) => {
  await load(page);
  const names = await page.locator("#roster-panel .person").evaluateAll((rows) => rows.map((row) => ({name: row.querySelector(".person-name")?.textContent ?? "", dot: Boolean(row.querySelector(".presence-dot")), line: Boolean(row.querySelector(".person-fact"))})));
  expect(names.every((row) => row.dot)).toBe(true);
  const human = personRow(page, "Reviewer");
  await expect(human.locator(".person-fact")).toHaveCount(0);
  const card = await openMemberCard(page, human);
  await expect(card.locator(".member-card-chips")).not.toContainText(/Unmanaged|Managed/);
  for (const label of ["Activity", "Delivery", "Model", "Context"]) await expect(card.locator("dt", {hasText: new RegExp(`^${label}$`)})).toHaveCount(0);
});

async function limitSnapshot(request: import("@playwright/test").APIRequestContext) {
  const snapshot = await (await request.get(`${mock}/test/snapshot`)).json();
  const limit = (slot: string, used: number, bucket: string) => ({bucket_id: bucket, bucket_label: null, slot, kind: "five_hour", window_minutes: 300, used_percent: used,
    resets_at: "2026-10-16T15:00:00Z", observed_at: "2026-10-16T12:00:00Z", source: "test", historical: false});
  for (const member of [...snapshot.members, ...snapshot.live.members]) {
    if (member.display_name === "Claude 98d7fe32") member.runtime.limits = [limit("primary", 8, "low"), limit("primary", 55, "mid"), limit("primary", 96, "high")];
  }
  await request.post(`${mock}/test/snapshot`, {data: snapshot});
}

function contrast(foreground: number[], background: number[]): number {
  const luminance = (rgb: number[]) => { const [r, g, b] = rgb.map((value) => { const channel = value / 255; return channel <= 0.03928 ? channel / 12.92 : ((channel + 0.055) / 1.055) ** 2.4; }); return 0.2126 * r + 0.7152 * g + 0.0722 * b; };
  const [light, dark] = [luminance(foreground), luminance(background)].sort((a, b) => b - a);
  return (light + 0.05) / (dark + 0.05);
}

for (const colorScheme of ["light", "dark"] as const) {
  test(`limit bars run green to red with usage and keep 3:1 contrast in ${colorScheme}`, async ({page, request}, testInfo) => {
    await page.emulateMedia({colorScheme});
    await limitSnapshot(request);
    await load(page);
    const card = await openMemberCard(page, personRow(page, claude));
    const meters = card.locator("[role=meter]:has(.limit-fill[data-gradient])");
    const fills = card.locator(".limit-fill[data-gradient]");
    await expect(fills).toHaveCount(3);
    const samples = await fills.evaluateAll((elements) => elements.map((element) => ({hue: getComputedStyle(element).getPropertyValue("--limit-hue") || element.getAttribute("style"), color: getComputedStyle(element).backgroundColor,
      width: (element as HTMLElement).style.width})));
    // WU-3: the order of windows that share a kind and length is not specified, so read them by their value.
    samples.sort((a, b) => parseFloat(a.width) - parseFloat(b.width));
    expect(samples.map((sample) => sample.width)).toEqual(["8%", "55%", "96%"]);
    const panel = await card.evaluate((element) => getComputedStyle(element).backgroundColor);
    const rgb = (value: string) => channels(value);
    const colors = samples.map((sample) => rgb(sample.color));
    // Green at the low end, red at the high end: the red channel rises and the green falls with usage.
    expect(colors[0][1]).toBeGreaterThan(colors[0][0]);
    expect(colors[2][0]).toBeGreaterThan(colors[2][1]);
    for (const color of colors) expect(contrast(color, rgb(panel))).toBeGreaterThanOrEqual(3);
    await expect(meters.and(card.locator("[aria-valuenow='8']"))).toHaveAttribute("aria-valuetext", /^8% used, resets /);
    await expect(meters.and(card.locator("[aria-valuenow='96']"))).toHaveAttribute("aria-valuetext", /^96% used, resets /);
    await expect(card.locator(".member-usage-block", {hasText: / · 96% · resets /})).toBeVisible();
    await expect(card).not.toContainText(/almost|close to|warning/i);
    await card.screenshot({path: testInfo.outputPath(`limit-bars-${colorScheme}-${testInfo.project.name}.png`)});
  });
}

for (const width of [390, 320]) {
  for (const colorScheme of ["light", "dark"] as const) {
    test(`the list and the card at ${width} px in ${colorScheme}`, async ({page}, testInfo) => {
      await page.setViewportSize({width, height: 700});
      await page.emulateMedia({colorScheme});
      await load(page);
      // The members drawer slides in; the picture is taken once it has settled.
      await expect.poll(() => page.locator("#roster-panel").evaluate((element) => Math.round(element.getBoundingClientRect().right - window.innerWidth))).toBeLessThanOrEqual(0);
      await page.screenshot({path: testInfo.outputPath(`list-${width}-${colorScheme}-${testInfo.project.name}.png`)});
      const names = await page.locator("#roster-panel .person .person-name").allTextContents();
      for (const name of names) {
        const card = await openMemberCard(page, personRow(page, name));
        const box = (await card.boundingBox())!;
        expect(box.x).toBeGreaterThanOrEqual(0);
        expect(box.x + box.width).toBeLessThanOrEqual(width);
        expect(box.y).toBeGreaterThanOrEqual(0);
        expect(box.y + box.height).toBeLessThanOrEqual(700);
        expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth)).toBeLessThanOrEqual(0);
        if (name === claude) await page.screenshot({path: testInfo.outputPath(`card-${width}-${colorScheme}-${testInfo.project.name}.png`)});
        await closeMemberCard(page);
      }
    });
  }
}

for (const colorScheme of ["light", "dark"] as const) {
  test(`the list and the card on the desktop in ${colorScheme}`, async ({page}, testInfo) => {
    test.skip(testInfo.project.name !== "desktop", "desktop viewport");
    await page.emulateMedia({colorScheme});
    await load(page);
    await openMemberCard(page, personRow(page, claude));
    await page.screenshot({path: testInfo.outputPath(`list-and-card-desktop-${colorScheme}.png`)});
  });
}
