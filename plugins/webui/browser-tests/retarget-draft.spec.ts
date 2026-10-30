import {openPaired} from "./auth-helpers";
import AxeBuilder from "@axe-core/playwright";
import {expect, test, type Page} from "@playwright/test";
import {actionControl, messageAction} from "./message-actions";

const mock = `http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}`;
const input = (page: Page) => page.getByRole("textbox", {name: "Message", exact: true});
const retarget = (page: Page) => page.locator(".draft-retarget");
async function channel(page: Page, name: string) {
  if (page.viewportSize()!.width < 600) await page.getByRole("button", {name: "Channels", exact: true}).click();
  await page.locator(".channel-button").filter({hasText: `# ${name}`}).click();
  await expect(page.locator("#messages-heading")).toHaveText(`# ${name}`);
  if (page.viewportSize()!.width < 600) {
    await expect.poll(() => page.locator("#channel-panel").evaluate(element => element.getBoundingClientRect().right)).toBeLessThanOrEqual(0);
  }
}
test.beforeEach(async ({page, request}) => {
  await request.post(`${mock}/test/reset`);
  await request.post(`${mock}/test/seed-demo`);
  await openPaired(page);
  await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
});
test.afterAll(async ({request}) => { await request.post(`${mock}/test/reset`); });

test("empty and whitespace-only drafts never show retarget after addressing changes", async ({page}) => {
  for (const text of ["", " \n\t "]) {
    await input(page).fill(text);
    await page.getByRole("combobox", {name: "Priority", exact: true}).selectOption("urgent");
    await channel(page, "webui");
    await expect(retarget(page)).toHaveCount(0);
    await expect(page.getByRole("button", {name: /^Retarget draft/})).toHaveCount(0);
    await input(page).fill("New text belongs to this channel");
    await expect(retarget(page)).toHaveCount(0);
    await expect(page.getByRole("button", {name: "Send message", exact: true})).toBeEnabled();
    await input(page).fill("");
    await channel(page, "global");
  }
});

test("a real draft has a compact warning and still needs explicit retargeting", async ({page, request}, testInfo) => {
  await input(page).fill("Keep this exact draft");
  await channel(page, "webui");
  await expect(retarget(page)).toContainText("This draft was started in # global.");
  await expect(retarget(page).locator("p")).toHaveCount(1);
  await expect(retarget(page)).not.toContainText("Recipients:");
  const spacing = await retarget(page).evaluate((element) => {
    const style = getComputedStyle(element);
    const paragraph = getComputedStyle(element.querySelector("p")!);
    return {paddingTop: parseFloat(style.paddingTop), marginBottom: parseFloat(style.marginBottom), paragraphTop: parseFloat(paragraph.marginTop), paragraphBottom: parseFloat(paragraph.marginBottom)};
  });
  expect(spacing.paddingTop).toBeLessThanOrEqual(5);
  expect(spacing.marginBottom).toBe(0);
  expect(spacing.paragraphTop).toBe(0);
  expect(spacing.paragraphBottom).toBe(0);
  await page.screenshot({path: testInfo.outputPath("retarget-draft.png")});
  await expect(page.getByRole("button", {name: "Send message", exact: true})).toBeDisabled();
  expect(await (await request.get(`${mock}/test/last-message`)).json()).toBeNull();
  await retarget(page).getByRole("button", {name: "Retarget draft to # webui"}).click();
  await expect(retarget(page)).toHaveCount(0);
  await expect(input(page)).toHaveValue("Keep this exact draft");
  await page.getByRole("button", {name: "Send message", exact: true}).click();
  await expect.poll(async () => (await (await request.get(`${mock}/test/last-message`)).json())?.channel_id).toBe("chn_webui");
});

test("clearing a mismatched draft hides the warning and starts a new draft here", async ({page}) => {
  await input(page).fill("Old target");
  await channel(page, "webui");
  await expect(retarget(page)).toBeVisible();
  await input(page).fill(" \n");
  await expect(retarget(page)).toHaveCount(0);
  await input(page).fill("New target");
  await expect(retarget(page)).toHaveCount(0);
  await expect(page.getByRole("button", {name: "Send message", exact: true})).toBeEnabled();
});

test("an empty reply stays quiet but retains its original target when text is added", async ({page}) => {
  const row = page.locator('[data-message-id="msg_077"]');
  await messageAction(page, row, "Reply");
  await expect(input(page)).toHaveValue("");
  await channel(page, "webui");
  await expect(retarget(page)).toHaveCount(0);
  await expect(page.locator(".composer-reply")).toBeVisible();
  await input(page).fill("Keep the reply's original target");
  await expect(retarget(page)).toContainText("This draft was started in # global.");
  await expect(page.getByRole("button", {name: "Send message", exact: true})).toBeDisabled();
  await input(page).fill("");
  await page.getByRole("button", {name: "Cancel reply", exact: true}).click();
  await input(page).fill("Start a new message here");
  await expect(retarget(page)).toHaveCount(0);
  await expect(page.getByRole("button", {name: "Send message", exact: true})).toBeEnabled();
});

for (const colorScheme of ["light", "dark"] as const) {
  test(`retarget warning stays contained and accessible in ${colorScheme}`, async ({page}) => {
    await page.emulateMedia({colorScheme});
    await input(page).fill("An unsent draft");
    await channel(page, "webui");
    await expect(retarget(page)).toBeVisible();
    const box = (await retarget(page).boundingBox())!;
    expect(box.x).toBeGreaterThanOrEqual(0);
    expect(box.x + box.width).toBeLessThanOrEqual(page.viewportSize()!.width);
    expect(await page.locator(".composer").evaluate(element => element.scrollWidth - element.clientWidth)).toBeLessThanOrEqual(1);
    expect((await new AxeBuilder({page}).withTags(["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa"]).analyze()).violations).toEqual([]);
  });
}
