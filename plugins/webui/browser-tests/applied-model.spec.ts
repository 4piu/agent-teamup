import {closeMemberCard, openMemberCard} from "./member-card-helpers";
import AxeBuilder from "@axe-core/playwright";
import {expect, test, type Page} from "@playwright/test";
import {openPaired} from "./auth-helpers";

const mock = `http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}`;

async function load(page: Page) {
  await openPaired(page);
  await expect(page.getByRole("status").filter({hasText: "Connected"})).toBeVisible();
  if (page.viewportSize()!.width < 600) await page.getByRole("button", {name: "Members", exact: true}).click();
}

async function changeModel(page: Page) {
  const person = page.locator("#roster-panel .person").filter({hasText: "opencode-worker a1b2c3"});
  await person.getByRole("button", {name: "Actions for opencode-worker a1b2c3"}).click();
  await page.getByRole("menuitem", {name: "Change model"}).click();
  return page.getByRole("dialog", {name: "Change opencode-worker a1b2c3's model"});
}

test.beforeEach(async ({request}) => {
  await request.post(`${mock}/test/reset`);
  await request.post(`${mock}/test/seed-demo`);
});
test.afterAll(async ({request}) => { await request.post(`${mock}/test/reset`); });

test("model-list loading never flashes an editable model control", async ({page, request}) => {
  await request.post(`${mock}/test/manager-script`, {data: [{operation_id: "worker.configure-options", hold: true}]});
  await load(page);
  const dialog = await changeModel(page);
  await expect(dialog.getByRole("status")).toHaveText("Loading the model list…");
  await expect(dialog.getByRole("textbox", {name: "Model"})).toHaveCount(0);
  await expect(dialog.getByRole("combobox", {name: "Model"})).toHaveCount(0);
  await expect(dialog.getByRole("listbox", {name: "Model"})).toHaveCount(0);
  await expect(dialog.getByRole("searchbox", {name: "Search models"})).toHaveCount(0);
  await request.post(`${mock}/test/release-held-command`);
  await expect(dialog.getByRole("listbox", {name: "Model"})).toBeVisible();
});

test("known model choices reopen without a request and survive one failed refresh", async ({page, request}) => {
  await load(page);
  let dialog = await changeModel(page);
  await expect(dialog.getByRole("listbox", {name: "Model"})).toBeVisible();
  await dialog.getByRole("button", {name: "Cancel", exact: true}).click();
  await request.post(`${mock}/test/manager-script`, {data: [{operation_id: "worker.configure-options", state: "failed", terminal_summary: "catalog refresh failed"}]});
  dialog = await changeModel(page);
  await expect(dialog.getByRole("listbox", {name: "Model"})).toBeVisible();
  await expect(dialog.getByText("catalog refresh failed")).toHaveCount(0);
  await dialog.getByRole("button", {name: "Refresh model list", exact: true}).click();
  await expect(dialog.getByRole("alert")).toContainText("catalog refresh failed");
  await expect(dialog.getByRole("listbox", {name: "Model"})).toBeVisible();
});

for (const colorScheme of ["light", "dark"] as const) {
  test(`confirmed next-turn model is honest and visible in ${colorScheme}`, async ({page, request}, testInfo) => {
    await page.emulateMedia({colorScheme});
    await request.post(`${mock}/test/manager-script`, {data: [{operation_id: "worker.configure-options", state: "failed", terminal_summary: "catalog unavailable"}]});
    await load(page);
    const dialog = await changeModel(page);
    const model = dialog.getByRole("textbox", {name: "Model"});
    await expect(model).toHaveAttribute("placeholder", "Model ID");
    await model.fill("opencode/alias");
    await dialog.getByRole("button", {name: "Change model", exact: true}).click();
    await expect(dialog.getByRole("status")).toContainText("Model set to opencode/canonical. It applies from the worker's next turn.");
    await expect(dialog).not.toContainText("Model set to opencode/alias");
    await expect(dialog.getByRole("button", {name: "Close", exact: true})).toBeVisible();
    await dialog.getByRole("button", {name: "Close", exact: true}).click();

    let person = page.locator("#roster-panel .person").filter({hasText: "opencode-worker a1b2c3"});
    // The row no longer carries the model; the profile card does.
    await expect(person).not.toContainText("opencode/big-pickle");
    let card = await openMemberCard(page, person);
    const modelFact = () => card.locator(".fact").filter({has: page.locator("dt", {hasText: /^Model$/})});
    await expect(modelFact()).toContainText("opencode/big-pickle › opencode/canonical");
    await expect(modelFact().locator('[aria-label="next turn"]')).toHaveText("›");
    await expect(modelFact()).not.toContainText("opencode/alias");
    await closeMemberCard(page);
    await page.reload();
    await expect(page.getByRole("status").filter({hasText: "Connected"})).toBeVisible();
    if (page.viewportSize()!.width < 600) await page.getByRole("button", {name: "Members", exact: true}).click();
    person = page.locator("#roster-panel .person").filter({hasText: "opencode-worker a1b2c3"});
    card = await openMemberCard(page, person);
    await expect(modelFact()).toContainText("opencode/big-pickle › opencode/canonical");
    const cardAccessibility = await new AxeBuilder({page}).include(".member-card, .member-sheet").withTags(["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa"]).analyze();
    expect(cardAccessibility.violations).toEqual([]);
    const cardWidth = testInfo.project.name === "phone" ? "390" : "desktop";
    await card.screenshot({path: testInfo.outputPath(`next-turn-card-${colorScheme}-${cardWidth}.png`)});
    await closeMemberCard(page);
    const accessibility = await new AxeBuilder({page}).include("#roster-panel").withTags(["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa"]).analyze();
    expect(accessibility.violations).toEqual([]);
    const width = testInfo.project.name === "phone" ? "390" : "desktop";
    await person.screenshot({path: testInfo.outputPath(`next-turn-${colorScheme}-${width}.png`)});
    await page.screenshot({path: testInfo.outputPath(`next-turn-${colorScheme}-${width}-full.png`), fullPage: true});
  });
}
