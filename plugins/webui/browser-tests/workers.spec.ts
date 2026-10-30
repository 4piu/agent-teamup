import {openPaired} from "./auth-helpers";
import AxeBuilder from "@axe-core/playwright";
import {expect, test, type Page, type Locator} from "@playwright/test";
import {openMemberCard as openWideMemberCard, memberCard, closeMemberCard, personRow} from "./member-card-helpers";
import {openP6Add} from "./p6-fixture";

// P6 R-35 removes Settings' managed-worker section. Surviving profile,
// keyboard, launch, geometry and accessibility properties move to People/Add.
const mock = `http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}`;
const name = "opencode-worker a1b2c3";
async function people(page: Page) {
  await openPaired(page);
  await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
  if (!await personRow(page, name).isVisible()) await page.getByRole("button", {name:"Members", exact:true}).click();
}
async function openProfile(page: Page, row: Locator) {
  // The card uses an inclusive 40rem media query, including exactly 640px.
  if (await row.locator(".member-avatar-button").getAttribute("aria-haspopup") === "dialog") {
    await row.locator(".member-avatar-button").click();
    await expect(memberCard(page)).toBeVisible();
    return memberCard(page);
  }
  return openWideMemberCard(page, row);
}
async function diagnostics(page: Page) {
  // A collapsed People pane is modal; close it before opening Settings.
  if (await page.locator("#roster-panel").getAttribute("aria-modal") === "true") await page.keyboard.press("Escape");
  await page.getByRole("button", {name:"Settings", exact:true}).click();
  const panel = page.getByRole("dialog", {name:"Settings", exact:true});
  await panel.getByRole("tab", {name:"Diagnostics", exact:true}).click();
  await expect(panel.getByRole("heading", {name:"Plugins", exact:true})).toBeVisible();
  return panel;
}
test.beforeEach(async ({request}) => {
  await request.post(`${mock}/test/reset`);
  await request.post(`${mock}/test/seed-demo`);
});
test.afterAll(async ({request}) => {await request.post(`${mock}/test/reset`);});

test("P6 R-35/R-36: each agent card shows report chips without removed binding internals", async ({page}) => {
  await people(page);
  const working = await openProfile(page, personRow(page, name));
  await expect(working.locator(".member-card-chips")).toContainText("Working");
  await expect(working.getByRole("textbox", {name:"Binding ID"})).toHaveCount(0);
  await expect(working.getByText("Controller", {exact:true})).toHaveCount(0);
  await expect(working.getByRole("button", {name:"Inspect binding"})).toHaveCount(0);
  await closeMemberCard(page);
  const byoc = personRow(page, "Claude 98d7fe32");
  await byoc.getByRole("button", {name:"Actions for Claude 98d7fe32"}).click();
  await expect(page.getByRole("menuitem", {name:"Pause room delivery", exact:true})).toBeVisible();
  await expect(page.getByRole("menuitem", {name:"Start", exact:true})).toHaveCount(0);
});

test("P6 R-36: cards keep room presence and historical activity apart from confirmed worker reports", async ({page, request}) => {
  await people(page);
  const offline = await openProfile(page, personRow(page, "claude-live 6b4ffc41"));
  await expect(offline.locator(".member-presence")).toHaveText(/^Offline · last seen /);
  await expect(offline.locator(".member-card-note")).toContainText("values below are from that session");
  await expect(offline.locator(".member-card-chips")).toContainText("Stopped");
  await expect(offline.locator(".fact").filter({has:page.locator("dt", {hasText:"Activity"})})).toHaveAttribute("data-historical", "true");
  await closeMemberCard(page);
  const working = await openProfile(page, personRow(page, name));
  const room = await (await request.get(`${mock}/test/snapshot`)).json();
  const update = (member: {id:string; worker:any}) => member.id === "mem_worker1" ? {...member,
    activity:{status:"waiting", reason:null, observed_at:"2026-10-12T12:05:00Z", historical:false},
    worker:{...member.worker, state:"running", sub_state:"idle"}} : member;
  await request.post(`${mock}/test/snapshot`, {data:{...room, through_sequence:room.through_sequence + 1,
    members:room.members.map(update), live:{...room.live, members:room.live.members.map(update)}}});
  await expect(working.locator(".member-card-chips")).toContainText("Idle");
  await expect(working.locator(".member-card-chips")).not.toContainText("Waiting");
});

test("P6 R-30/R-35: OpenCode offers room delivery pause without binding inspection", async ({page}) => {
  await people(page);
  await personRow(page, name).getByRole("button", {name:`Actions for ${name}`}).click();
  await expect(page.getByRole("menuitem", {name:"Pause room delivery", exact:true})).toBeVisible();
  await expect(page.getByRole("menuitem", {name:/Inspect binding/})).toHaveCount(0);
});

test("P6 R-35: a keyboard user keeps their place when a card action disables its form while busy", async ({page, request}) => {
  await request.post(`${mock}/test/worker-script`, {data:[{kind:"pause", state:"pending"}]});
  await people(page);
  const opener = personRow(page, name).getByRole("button", {name:`Actions for ${name}`});
  await opener.focus(); await page.keyboard.press("Enter");
  await page.getByRole("menuitem", {name:"Pause room delivery", exact:true}).click();
  const dialog = page.getByRole("dialog", {name:`Pause room delivery for ${name}?`, exact:true});
  const submit = dialog.getByRole("button", {name:"Pause room delivery", exact:true});
  await submit.focus(); await page.keyboard.press("Enter");
  await expect(submit).toBeDisabled();
  await page.keyboard.press("Tab");
  expect(await dialog.evaluate(element => element.contains(document.activeElement))).toBe(true);
  const {posts} = await (await request.get(`${mock}/test/worker-posts`)).json();
  expect(posts).toHaveLength(1);
  await request.post(`${mock}/test/finish-command`, {data:{command_id:posts[0].command_id, state:"done"}});
  await expect(dialog).toHaveCount(0);
  await expect(opener).toBeFocused();
});

test("P6 R-35: Settings Diagnostics contains no managed-worker secondary controls", async ({page}) => {
  await people(page);
  const panel = await diagnostics(page);
  await expect(panel.locator(".worker-card")).toHaveCount(0);
  await expect(panel.getByText(/wake-ups are paused/)).toHaveCount(0);
  for (const label of ["Resume worker", "Stop task", "Change model"])
    await expect(panel.getByRole("button", {name:label, exact:true})).toHaveCount(0);
});

test("P6 R-46: launch choices are beside the Create form in Add agent", async ({page}) => {
  const dialog = await openP6Add(page);
  await expect(dialog.getByRole("combobox", {name:"Template", exact:true}).locator("option")).toHaveCount(3);
  await dialog.getByRole("combobox", {name:"Template", exact:true}).selectOption("claude");
  await expect(dialog.getByRole("combobox", {name:"Model", exact:true})).toBeVisible();
  await expect(dialog.getByText("App: Claude Code", {exact:true})).toBeVisible();
  await expect(dialog.getByRole("combobox", {name:"App", exact:true})).toHaveCount(0);
  await dialog.getByRole("textbox", {name:"Name", exact:true}).fill("Launch choices");
  await expect(dialog.getByRole("button", {name:"Create", exact:true})).toBeEnabled();
});

for (const size of [{width:1440,height:900}, {width:850,height:900}, {width:833,height:700}, {width:390,height:844}, {width:320,height:568}, {width:640,height:360}]) {
  test(`P6 R-35: surviving worker surfaces do not overflow at ${size.width}×${size.height} with everything open`, async ({page}) => {
    await page.setViewportSize(size); await people(page);
    const card = await openProfile(page, personRow(page, name));
    expect(await card.evaluate(element => element.scrollWidth - element.clientWidth)).toBeLessThanOrEqual(0);
    await closeMemberCard(page);
    const panel = await diagnostics(page);
    await panel.evaluate(element => element.querySelectorAll("details").forEach(details => {details.open = true;}));
    expect(await panel.evaluate(element => element.scrollWidth - element.clientWidth)).toBeLessThanOrEqual(0);
    expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth)).toBeLessThanOrEqual(0);
    await panel.getByRole("button", {name:"Close", exact:true}).click();
    if (!await personRow(page, name).isVisible()) await page.getByRole("button", {name:"Members", exact:true}).click();
    await page.getByRole("button", {name:"Add agent", exact:true}).click();await page.getByRole("menuitem", {name:"Create agent", exact:true}).click();
    const add = page.getByRole("dialog", {name:"Create agent", exact:true});
    expect(await add.evaluate(element => element.scrollWidth - element.clientWidth)).toBeLessThanOrEqual(0);
    expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth)).toBeLessThanOrEqual(0);
  });
}
for (const colorScheme of ["light", "dark"] as const) {
  test(`P6 R-35: surviving worker surfaces have no axe violations in the ${colorScheme} theme`, async ({page}) => {
    await page.emulateMedia({colorScheme}); await people(page);
    const card = await openProfile(page, personRow(page, name));
    const tags = ["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa"];
    expect((await new AxeBuilder({page}).include(".member-card, .member-sheet").withTags(tags).analyze()).violations).toEqual([]);
    await closeMemberCard(page);
    const panel = await diagnostics(page);
    await panel.evaluate(element => element.querySelectorAll("details").forEach(details => {details.open = true;}));
    expect((await new AxeBuilder({page}).include(".details-panel").withTags(tags).analyze()).violations).toEqual([]);
    await panel.getByRole("button", {name:"Close", exact:true}).click();
    if (!await personRow(page, name).isVisible()) await page.getByRole("button", {name:"Members", exact:true}).click();
    await page.getByRole("button", {name:"Add agent", exact:true}).click();await page.getByRole("menuitem", {name:"Create agent", exact:true}).click();
    await expect(page.getByRole("dialog", {name:"Create agent", exact:true})).toBeVisible();
    expect((await new AxeBuilder({page}).include('[role="dialog"]').withTags(tags).analyze()).violations).toEqual([]);
  });
}
