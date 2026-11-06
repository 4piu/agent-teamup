import {seedDemoWorker} from "./worker-preconditions";
import {closeMemberCard, openMemberCard} from "./member-card-helpers";
import AxeBuilder from "@axe-core/playwright";
import {expect, test, type Page} from "@playwright/test";
import {openPaired} from "./auth-helpers";
const mock = `http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}`;
async function load(page: Page) {
  await openPaired(page);
  await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
  if (page.viewportSize()!.width < 640) await page.getByRole("button", {name:"Members", exact:true}).click();
}
async function changeModel(page: Page) {
  await page.locator("#roster-panel .person").filter({hasText:"opencode-worker a1b2c3"}).getByRole("button", {name:"Actions for opencode-worker a1b2c3"}).click();
  await page.getByRole("menuitem", {name:"Change model", exact:true}).click();
  return page.getByRole("dialog", {name:"Change opencode-worker a1b2c3's model", exact:true});
}
test.beforeEach(async ({request}) => {await request.post(`${mock}/test/reset`); await request.post(`${mock}/test/seed-demo`);});
test.afterAll(async ({request}) => {await request.post(`${mock}/test/reset`);});

test("P6 R-46a: capability loading keeps the model control disabled", async ({page}) => {
  let release!:()=>void; const held = new Promise<void>(resolve => {release = resolve;});
  await page.route(url => url.pathname.endsWith("/api/v1/hosts"), async route => {await held; await route.continue();});
  await load(page);
  await page.getByRole("button", {name:"Add agent", exact:true}).click();await page.getByRole("menuitem", {name:"Create agent", exact:true}).click();
  const dialog = page.getByRole("dialog", {name:"Create agent", exact:true});
  await expect(dialog.getByRole("combobox", {name:"Template", exact:true}).locator("option")).toHaveText(["Loading…"]);
  await expect(dialog.getByRole("textbox", {name:"Model", exact:true})).toHaveCount(0);
  await expect(dialog.getByRole("combobox", {name:"Model", exact:true})).toBeVisible();
  await expect(dialog.getByRole("combobox", {name:"Model", exact:true})).toBeDisabled();
  await expect(dialog.getByRole("combobox", {name:"Model", exact:true}).locator("option")).toHaveText(["Loading…"]);
  await expect(dialog.getByRole("listbox", {name:"Model", exact:true})).toHaveCount(0);
  await expect(dialog.getByRole("searchbox", {name:"Search models", exact:true})).toHaveCount(0);
  release();
  await expect(dialog.getByRole("combobox", {name:"Model", exact:true})).toBeVisible();
});

test("P6 R-34/R-46: known model choices reopen without a model-list command and survive a failed host refresh", async ({page, request}) => {
  await seedDemoWorker(page, "mem_worker1", "idle");
  let reads = 0, fail = false;
  await page.route(url => url.pathname.endsWith("/api/v1/hosts"), async route => {reads++; if (fail) await route.fulfill({status:500,json:{error:{code:"internal",message:"catalog refresh failed"}}}); else await route.continue();});
  await load(page);
  let dialog = await changeModel(page);
  await expect(dialog.getByRole("combobox", {name:"Model", exact:true})).toBeVisible();
  const choices = await dialog.getByRole("combobox", {name:"Model", exact:true}).locator("option").allTextContents();
  await dialog.getByRole("button", {name:"Cancel", exact:true}).click();
  fail = true;
  dialog = await changeModel(page);
  await expect(dialog.getByRole("combobox", {name:"Model", exact:true})).toBeVisible();
  // R-35 removes model-list commands. R-34 permits the menu/dialog host read.
  expect((await (await request.get(`${mock}/test/worker-posts`)).json()).posts).toEqual([]);
  await expect(dialog.getByText("catalog refresh failed", {exact:true})).toHaveCount(0);
  const beforeHint = reads;
  await request.post(`${mock}/test/p6-event`, {data:{event_type:"host.updated", resource_type:"host", resource_id:"svc_00000000000000000000000001"}});
  await expect.poll(() => reads).toBeGreaterThan(beforeHint);
  await expect(dialog.getByRole("combobox", {name:"Model", exact:true})).toBeVisible();
  expect(await dialog.getByRole("combobox", {name:"Model", exact:true}).locator("option").allTextContents()).toEqual(choices);
});

for (const colorScheme of ["light", "dark"] as const) {
  test(`P6 R-27/R-46: confirmed model is honest and visible in ${colorScheme}`, async ({page, request}, testInfo) => {
  await seedDemoWorker(page, "mem_worker1", "idle");
    await page.emulateMedia({colorScheme});
    await load(page);
    const dialog = await changeModel(page);
    await dialog.getByRole("combobox", {name:"Model", exact:true}).selectOption("opencode/canonical");
    await dialog.getByRole("combobox", {name:"Effort", exact:true}).selectOption("high");
    await dialog.getByRole("button", {name:"Change model", exact:true}).click();
    await expect(dialog).toContainText("Changing model…");
    const {posts} = await (await request.get(`${mock}/test/worker-posts`)).json();
    expect(posts).toHaveLength(1); expect(posts[0]).toMatchObject({kind:"change_model",args:{model:"opencode/canonical", effort:"high"}});
    // Admission alone cannot manufacture a confirmed pair.
    const snapshot = await (await request.get(`${mock}/test/snapshot`)).json();
    const old = snapshot.members.find((m:{id:string}) => m.id === "mem_worker1").worker;
    expect(old.model).toBe("opencode/big-pickle");
    await request.post(`${mock}/test/worker`, {data:{member_id:"mem_worker1", worker:{...old, model:"opencode/canonical", effort:"high"}}});
    await request.post(`${mock}/test/finish-command`, {data:{command_id:posts[0].command_id, state:"done"}});
    await expect(dialog).toHaveCount(0);
    let person = page.locator("#roster-panel .person").filter({hasText:"opencode-worker a1b2c3"});
    await expect(person).not.toContainText("opencode/big-pickle");
    let card = await openMemberCard(page, person);
    const modelFact = () => card.locator(".fact").filter({has:page.locator("dt", {hasText:/^Model$/})});
    await expect(modelFact()).toContainText("opencode/canonical · high");
    await expect(modelFact()).not.toContainText("opencode/alias");
    await expect(modelFact().locator('[aria-label="next turn"]')).toHaveCount(0);
    await closeMemberCard(page); await page.reload();
    await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
    if (page.viewportSize()!.width < 640) await page.getByRole("button", {name:"Members", exact:true}).click();
    person = page.locator("#roster-panel .person").filter({hasText:"opencode-worker a1b2c3"});
    card = await openMemberCard(page, person);
    await expect(modelFact()).toContainText("opencode/canonical · high");
    const tags = ["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa"];
    expect((await new AxeBuilder({page}).include(".member-card, .member-sheet").withTags(tags).options({resultTypes: ["violations"]}).analyze()).violations).toEqual([]);
    const width = testInfo.project.name === "phone" ? "390" : "desktop";
    await card.screenshot({path:testInfo.outputPath(`confirmed-card-${colorScheme}-${width}.png`)});
    await closeMemberCard(page);
    expect((await new AxeBuilder({page}).include("#roster-panel").withTags(tags).options({resultTypes: ["violations"]}).analyze()).violations).toEqual([]);
    await person.screenshot({path:testInfo.outputPath(`confirmed-model-${colorScheme}-${width}.png`)});
    await page.screenshot({path:testInfo.outputPath(`confirmed-model-${colorScheme}-${width}-full.png`),fullPage:true});
  });
}
