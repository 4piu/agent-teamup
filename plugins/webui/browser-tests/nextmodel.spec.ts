import {expect, test} from "./csp-test";
import {mock, workerCommand, workerFixture, fixtureWorker} from "./worker-fixture";
import {openPaired} from "./auth-helpers";
import {cardEdit, openMemberCard, personRow} from "./member-card-helpers";

const member = "mem_worker1", name = "opencode-worker a1b2c3";
test.afterEach(async ({request}) => { await request.post(`${mock}/test/reset`); });

// These cases exercise the page boundary. Separate acceptance covers the room, host and app.
for (const adapter of ["claude-stream-json", "codex-app-server", "opencode-service"]) {
  test(`${adapter} busy change closes on admission`, async ({page}) => {
    const f = await workerFixture(page);
    f.hosts[0].report.adapters[0].adapter = adapter;
    await f.member({control_mode:"managed", worker:{...fixtureWorker("running", "busy"), adapter}});
    await openPaired(page);
    if (page.viewportSize()!.width < 640) await page.getByRole("button", {name:"Members", exact:true}).click();
    await cardEdit(page, name, "Change model"); // the ✎ on the card
    const dialog = page.getByRole("dialog", {name:`Change ${name}'s model`, exact:true});
    await expect(dialog).toContainText("Applies from its next turn.");
    await dialog.getByRole("combobox", {name:"Model", exact:true}).selectOption("model-no-levels");
    const pending = {...workerCommand("change_model", {model:"model-no-levels", effort:null}), member_id:member};
    let admitted = false;
    await page.route(url => url.pathname.endsWith("/workers/open-commands"), route => route.fulfill({json:{items:admitted ? [{command:pending, member_name:name}] : [], has_more:false}}));
    await page.route(url => url.pathname.endsWith(`/workers/${member}/commands`), async route => {
      if (route.request().method() === "POST") {
        expect(route.request().postDataJSON()).toMatchObject({kind:"change_model", args:pending.args});
        admitted = true;
        await route.fulfill({status:201, json:pending});
        const hinted = await page.request.post(`${mock}/test/live-event`, {data:{event_type:"worker.command", resource_type:"member", resource_id:member, correlation_id:pending.command_id}});
        expect(hinted.ok()).toBe(true);
        return;
      }
      return route.fulfill({json:{items:[pending], has_more:false}});
    });
    await dialog.getByRole("button", {name:"Change model", exact:true}).click();
    // No host completion: admission alone must close this dialog.
    await expect(dialog).toHaveCount(0);
    const card = await openMemberCard(page, personRow(page, name));
    await expect(card.getByText("Model changes to model-no-levels after this turn", {exact:true})).toBeVisible();
    await expect(card.locator(".fact").filter({has:page.locator("dt", {hasText:/^Model$/})})).toContainText("model-a · high");
  });
}
for (const effort of [null, "low"]) test(`busy waiting card effort=${effort}`, async ({page}) => {
  const f = await workerFixture(page);
  await f.member({control_mode:"managed", worker:fixtureWorker("running", "busy")});
  const pending = {...workerCommand("change_model", {model:"requested/model", effort}), member_id:member};
  await page.route(url => url.pathname.endsWith("/workers/open-commands"), route => route.fulfill({json:{items:[{command:pending, member_name:name}], has_more:false}}));
  await page.route(url => url.pathname.endsWith(`/workers/${member}/commands`), route => route.fulfill({json:{items:[pending], has_more:false}}));
  await openPaired(page);
  if (page.viewportSize()!.width < 640) await page.getByRole("button", {name:"Members", exact:true}).click();
  const card = await openMemberCard(page, personRow(page, name));
  await expect(card.getByText(`Model changes to requested/model${effort ? ` · ${effort}` : ""} after this turn`, {exact:true})).toBeVisible();
  await expect(card).not.toContainText("Waiting for the agent manager");
  await expect(card).not.toContainText("Changing model…");
  await expect(card.locator(".fact").filter({has:page.locator("dt", {hasText:/^Model$/})})).toContainText("model-a · high");
});
