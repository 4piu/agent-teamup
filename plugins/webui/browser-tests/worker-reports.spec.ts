import {expect, test} from "./csp-test";
import {openPaired} from "./auth-helpers";
import {openMemberCard, personRow} from "./member-card-helpers";
import {mock, workerFixture, fixtureWorker} from "./worker-fixture";

const name = "opencode-worker a1b2c3";
async function openPeople(page: import("@playwright/test").Page) {
  await openPaired(page);
  await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
  if (page.viewportSize()!.width < 640) await page.getByRole("button", {name:"Members", exact:true}).click();
}
test.afterEach(async ({request}) => {await request.post(`${mock}/test/reset`);});

for (const [state, sub, badge] of [
  ["starting", null, "Starting"], ["running", "busy", "Busy"], ["running", "idle", "Idle"],
  ["recovering", null, "Recovering"], ["stopped", null, "Stopped"], ["needs_you", null, "Needs you"]
] as const) test(`reported ${state}/${sub} shows ${badge}`, async ({page}) => {
  const fixture = await workerFixture(page);
  await fixture.member({worker:fixtureWorker(state, sub)});
  await openPeople(page);
  const row = personRow(page, name);
  await expect(row.locator(".person-badge")).toHaveText(badge);
  // Retains the surviving stopped-card assertion from conversation.spec.ts;
  // leftover processes and last-turn surfaces are explicitly deleted.
  await expect(row.locator('[data-kind="leftover"], [data-kind="last-turn"]')).toHaveCount(0);
  const card = await openMemberCard(page, row);
  // every reported state on an online host offers the single
  // Conversation foot button. Opening the card must not open its panel.
  await expect(card.getByRole("button", {name:"Conversation", exact:true})).toBeVisible();
  await expect(page.locator(".conversation-panel")).toHaveCount(0);
});

test("mail pause remains independent as live worker reports change", async ({page}) => {
  const fixture = await workerFixture(page);
  await fixture.member({mail_paused:true, worker:fixtureWorker("running", "busy")});
  await openPeople(page);
  const row = personRow(page, name);
  await expect(row.locator(".person-badge")).toHaveText("Busy · messages paused");
  await fixture.member({worker:fixtureWorker("stopped")});
  await expect(row.locator(".person-badge")).toHaveText("Stopped · messages paused");
  await fixture.member({mail_paused:false});
  await expect(row.locator(".person-badge")).toHaveText("Stopped");
});

test("host.updated makes the last state historical and removes host-only actions", async ({page}) => {
  const fixture = await workerFixture(page);
  await fixture.member({worker:fixtureWorker("running", "busy")});
  await openPeople(page);
  const row = personRow(page, name);
  await expect(row.locator(".person-badge")).toHaveText("Busy");
  await fixture.member({worker:fixtureWorker("stopped")});
  await expect(row.locator(".person-badge")).toHaveText("Stopped");
  fixture.hosts = [];
  expect((await page.request.post(`${mock}/test/live-event`, {data:{event_type:"host.updated", resource_type:"host", resource_id:"svc_00000000000000000000000001"}})).ok()).toBe(true);
  await expect(row.getByText("Agent manager offline", {exact:true})).toBeVisible();
  await expect(row.locator("[data-historical]")).toContainText("Stopped");
  await row.hover();
  await row.getByRole("button", {name:`Actions for ${name}`}).click();
  for (const label of ["Start", "Stop", "Clear", "Compact", "Change model", "Stop current task"])
    await expect(page.getByRole("menuitem", {name:label, exact:true})).toHaveCount(0);
  await expect(page.getByRole("menuitem", {name:"Pause room delivery", exact:true})).toBeVisible();
  await expect(page.getByRole("menuitem", {name:"Remove from room", exact:true})).toBeVisible();
  await page.keyboard.press("Escape");
  // while the host is offline the card offers no ✎ for model or auto-compact limit.
  const offlineCard = await openMemberCard(page, row);
  for (const label of ["Change model", "Change auto-compact limit"]) await expect(offlineCard.getByRole("button", {name:label === "Change model" ? /^Model: / : /^Auto-compact: /})).toHaveCount(0);
});
