import AxeBuilder from "@axe-core/playwright";
import {expect, test, type Locator} from "./csp-test";
import {openPaired} from "./auth-helpers";
import {openMemberCard, personRow} from "./member-card-helpers";
import {expectLayoutBounds} from "./bounds";

const mock = `http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}`;
const reason = "OpenCode was updated from opencode v2.4.1 to opencode v2.4.2, and Teamup can't start it since. Update Teamup, or go back to opencode v2.4.1. The details are in the host's log.";
const updateWarning = "OpenCode was updated from opencode v2.4.1 to opencode v2.4.2. Teamup can't start it yet. Still trying.";

async function expectWholeReason(card: Locator, text: string, hasClose: boolean) {
  // Alice: the phone sheet has Close; the desktop hover popover has none.
  await expect(card.getByRole("button", {name:"Close", exact:true})).toHaveCount(hasClose ? 1 : 0);
  await expect(card.locator(".member-card-close")).toHaveCount(hasClose ? 1 : 0);
  // Check separation independently of the existing state label.
  await expect(card.locator(".member-card-chips .ui-badge").filter({hasText:text})).toHaveCount(0);
  const line = card.getByText(text, {exact:true});
  await expect(line).toBeVisible();
  const geometry = await line.evaluate(element => {
    const card = element.closest(".member-card, .member-sheet")!;
    const box = card.getBoundingClientRect();
    const badges = card.querySelector(".member-card-chips")!.getBoundingClientRect();
    const close = card.querySelector(".member-card-close")?.getBoundingClientRect();
    const range = document.createRange(); range.selectNodeContents(element);
    const rects = [...range.getClientRects()];
    return {belowBadges:element.getBoundingClientRect().top >= badges.bottom - 1,
      inside:rects.length > 0 && rects.every(r => r.left >= box.left - 1 && r.right <= box.right + 1 && r.top >= box.top - 1 && r.bottom <= box.bottom + 1),
      clearOfClose:!close || rects.every(r => r.right <= close.left || r.left >= close.right || r.bottom <= close.top || r.top >= close.bottom),
      badgesClearOfClose:!close || badges.right <= close.left || badges.left >= close.right || badges.bottom <= close.top || badges.top >= close.bottom};
  });
  expect(geometry).toEqual({belowBadges:true,inside:true,clearOfClose:true,badgesClearOfClose:true});
}
for (const theme of ["light", "dark"] as const) {
  test(`AT-334 A-3 recovering update warning, ${theme}`, async ({page, request}, info) => {
    await page.setViewportSize({width:info.project.name === "phone" ? 390 : 1440, height:900});
    await request.post(`${mock}/test/reset`);
    await request.post(`${mock}/test/seed-demo`);
    const snapshot = await (await request.get(`${mock}/test/snapshot`)).json();
    const old = snapshot.members.find((m:{id:string}) => m.id === "mem_worker1").worker;
    expect((await request.post(`${mock}/test/worker`, {data:{member_id:"mem_worker1", worker:{...old,
      state:"recovering", sub_state:null, reason:updateWarning}}})).ok()).toBe(true);
    await page.emulateMedia({colorScheme:theme});
    await openPaired(page);
    await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
    if (info.project.name === "phone") await page.getByRole("button", {name:"Members", exact:true}).click();
    const card = await openMemberCard(page, personRow(page, "opencode-worker a1b2c3"));
    await expectWholeReason(card, updateWarning, info.project.name === "phone");
    await card.screenshot({path:info.outputPath(`recovering-${theme}.png`)});
    await expectLayoutBounds(page, info, `${info.title} card`);
    await page.evaluate(() => Promise.all(document.getAnimations().filter(animation => animation.effect?.getTiming().iterations !== Infinity).map(animation => animation.finished.catch(() => undefined))));
    expect((await new AxeBuilder({page}).options({resultTypes:["violations"]}).include(".member-card, .member-sheet").withTags(["wcag2a","wcag2aa","wcag21a","wcag21aa","wcag22aa"]).analyze()).violations).toEqual([]);
    await request.post(`${mock}/test/reset`);
  });
  test(`AT-334 A-3 needs-you model repair, ${theme}`, async ({page, request}, info) => {
    await page.setViewportSize({width:info.project.name === "phone" ? 390 : 1440, height:900});
    await request.post(`${mock}/test/reset`);
    await request.post(`${mock}/test/seed-demo`);
    const snapshot = await (await request.get(`${mock}/test/snapshot`)).json();
    const old = snapshot.members.find((m:{id:string}) => m.id === "mem_worker1").worker;
    expect((await request.post(`${mock}/test/worker`, {data:{member_id:"mem_worker1", worker:{...old,
      state:"needs_you", sub_state:null, reason, model:"opencode-go/glm-5.3", effort:"high"}}})).ok()).toBe(true);
    await page.emulateMedia({colorScheme:theme});
    await openPaired(page);
    await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
    if (info.project.name === "phone") await page.getByRole("button", {name:"Members", exact:true}).click();
    const card = await openMemberCard(page, personRow(page, "opencode-worker a1b2c3"));
    await expectWholeReason(card, reason, info.project.name === "phone");
    await expect(card.getByRole("button", {name:/^Model: /})).toBeVisible();
    await card.screenshot({path:info.outputPath(`needs-you-${theme}.png`)});
    await expectLayoutBounds(page, info, `${info.title} card`);
    await page.evaluate(() => Promise.all(document.getAnimations().filter(animation => animation.effect?.getTiming().iterations !== Infinity).map(animation => animation.finished.catch(() => undefined))));
    expect((await new AxeBuilder({page}).options({resultTypes:["violations"]}).include(".member-card, .member-sheet").withTags(["wcag2a","wcag2aa","wcag21a","wcag21aa","wcag22aa"]).analyze()).violations).toEqual([]);
    await card.getByRole("button", {name:/^Model: /}).click();
    const dialog = page.getByRole("dialog", {name:"Change opencode-worker a1b2c3's model", exact:true});
    await expect(dialog).toContainText("Applies when it next starts.");
    await page.evaluate(() => Promise.all(document.getAnimations().filter(animation => animation.effect?.getTiming().iterations !== Infinity).map(animation => animation.finished.catch(() => undefined))));
    await expect(page.locator(".member-sheet[data-ending-style], .member-sheet[data-closed]")).toHaveCount(0);
    await expectLayoutBounds(page, info, `${info.title} dialog`);
    expect((await new AxeBuilder({page}).options({resultTypes:["violations"]}).include('[role="dialog"]').withTags(["wcag2a","wcag2aa","wcag21a","wcag21aa","wcag22aa"]).analyze()).violations).toEqual([]);
    await dialog.screenshot({path:info.outputPath(`change-model-${theme}.png`)});
    await dialog.getByRole("combobox", {name:"Model", exact:true}).selectOption("opencode/canonical");
    await dialog.getByRole("combobox", {name:"Effort", exact:true}).selectOption("high");
    await dialog.getByRole("button", {name:"Change model", exact:true}).click();
    const {posts} = await (await request.get(`${mock}/test/worker-posts`)).json();
    expect(posts).toHaveLength(1);
    expect(posts[0]).toMatchObject({kind:"change_model", args:{model:"opencode/canonical",effort:"high"}});
    await expect(dialog).toBeVisible(); // admission alone is not completion
    await request.post(`${mock}/test/finish-command`, {data:{command_id:posts[0].command_id,state:"done"}});
    await expect(dialog).toHaveCount(0);
    await request.post(`${mock}/test/reset`);
  });
}
