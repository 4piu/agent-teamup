import AxeBuilder from "@axe-core/playwright";
import {expect, test, type Page} from "@playwright/test";

async function loadRoom(page: Page) {
  await page.goto("./#test-secret");
  await expect(page.getByRole("status").filter({hasText: "Connected"})).toBeVisible();
  await expect.poll(() => page.url()).not.toContain("#test-secret");
}

async function expectAccessible(page: Page) {
  const results = await new AxeBuilder({page}).withTags(["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa"]).analyze();
  expect(results.violations).toEqual([]);
}

test("desktop supports secure bootstrap, keyboard composition, and modal focus", async ({page, request}, testInfo) => {
  test.skip(testInfo.project.name !== "desktop", "desktop-only flow");
  await loadRoom(page);
  expect(new URL(page.url()).pathname).toBe("/test-launch/");
  await expectAccessible(page);

  const recipient = page.getByRole("checkbox", {name: /Remote Boss/});
  await recipient.focus(); await page.keyboard.press("Space");
  const message = page.getByRole("textbox", {name: "Plain-text message"});
  await message.focus(); await page.keyboard.type("Browser keyboard proof");
  const send = page.getByRole("button", {name: "Send message"});
  await send.focus(); await page.keyboard.press("Enter");
	await expect(page.getByRole("article", {name: "Message from Local Boss"}).getByText("Browser keyboard proof")).toBeVisible();
  const recorded = await (await request.get("http://127.0.0.1:4179/test/last-message")).json();
  expect(recorded).toEqual({channel_id: "chn_global", recipient_member_ids: ["human_peer"], importance: "normal", content: {format: "text/plain", text: "Browser keyboard proof"}});

  const admin = page.getByRole("button", {name: "Room admin"});
  await admin.focus(); await page.keyboard.press("Enter");
  const adminDialog = page.getByRole("dialog", {name: "Room administration"});
  await expect(adminDialog).toBeVisible();
  await expect(adminDialog.getByRole("button", {name: "Close"})).toBeFocused();
	expect(await page.locator("main").evaluate((element) => (element as HTMLElement).inert)).toBe(true);
	await send.evaluate((element) => element.focus());
	await expect(adminDialog.locator(":focus")).toHaveCount(1);
  await page.keyboard.press("Shift+Tab");
  await expect(adminDialog.locator(":focus")).toHaveCount(1);
  await page.keyboard.press("Escape"); await expect(admin).toBeFocused();

  const runtime = page.getByRole("button", {name: "Runtime / Workers"});
  await runtime.focus(); await page.keyboard.press("Enter");
  const runtimeDialog = page.getByRole("dialog", {name: "Runtime and workers"});
  await expect(runtimeDialog.getByRole("button", {name: "Close"})).toBeFocused();
  await page.keyboard.press("Escape"); await expect(runtime).toBeFocused();
});

test("phone exposes one keyboard-safe drawer without overflow", async ({page}, testInfo) => {
  test.skip(testInfo.project.name !== "phone", "phone-only flow");
  await page.emulateMedia({reducedMotion: "reduce"});
  await loadRoom(page);
  await expectAccessible(page);
  const channels = page.getByRole("button", {name: "Channels"});
	const people = page.getByRole("button", {name: "People"});
  await channels.focus(); await page.keyboard.press("Enter");
  const channelDialog = page.getByRole("dialog", {name: "Channels"});
  await expect(channelDialog.getByRole("button", {name: "Close"})).toBeFocused();
  expect(await page.locator("main").evaluate((element) => (element as HTMLElement).inert)).toBe(true);
  await people.evaluate((element) => element.focus());
  await expect(channelDialog.locator(":focus")).toHaveCount(1);
  await expect(page.getByRole("dialog")).toHaveCount(1);
  await page.keyboard.press("Escape"); await expect(channels).toBeFocused();

  await people.focus(); await page.keyboard.press("Enter");
  const peopleDialog = page.getByRole("dialog", {name: "People"});
  await expect(peopleDialog.getByRole("button", {name: "Close"})).toBeFocused();
  await page.keyboard.press("Tab");
  await expect(peopleDialog.locator(":focus")).toHaveCount(1);
  await page.keyboard.press("Escape"); await expect(people).toBeFocused();
  expect(await page.evaluate(() => document.documentElement.scrollWidth <= document.documentElement.clientWidth)).toBe(true);
});
