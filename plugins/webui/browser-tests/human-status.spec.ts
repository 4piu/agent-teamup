import {openPaired, expectPageConnected} from "./auth-helpers";
import {expect, test, type Page} from "./csp-test";
import AxeBuilder from "./axe";
import {chooseStatus} from "./preference-controls";
import {expectLayoutBounds} from "./bounds";
const mock = `http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}`;
async function settings(page: Page) {
  const picker = await profile(page); await picker.click();
  const panel = page.getByRole("dialog", {name: "Choose your status", exact: true});
  return panel;
}
async function profile(page: Page) {
  if (test.info().project.name === "phone" && await page.getByRole("button", {name: "Channels", exact: true}).getAttribute("aria-expanded") !== "true") {
    await page.getByRole("button", {name: "Channels", exact: true}).click();
    const drawer = page.locator("#channel-panel");
    await expect(drawer).toBeVisible();
    await drawer.evaluate(async element => { await Promise.all(element.getAnimations().map(animation => animation.finished.catch(() => undefined))); });
  }
  return page.getByRole("button", {name: "Your status", exact: true});
}
test.beforeEach(async ({page, request}) => {
  await request.post(`${mock}/test/reset`); await request.post(`${mock}/test/seed-demo`);
  await page.clock.install(); await openPaired(page);
  await expectPageConnected(page);
});
test("manual status records one use, persists, and is separate from presence", async ({page, request}, info) => {
  let picker = await profile(page); await chooseStatus(page, picker, "busy");
  await expect(picker).toHaveAttribute("title", /Online/);
  const calls = await (await request.get(`${mock}/test/mailbox-calls`)).json();
  const statusIndex = calls.findIndex((call: {path: string}) => call.path.endsWith("human-status"));
  expect(calls[statusIndex]).toMatchObject({state: "busy", automatic: false});
  expect(calls[statusIndex - 1].path).toBe("/api/v1/session:use");
  expect(calls.filter((call: {path: string}) => call.path === "/api/v1/session:use")).toHaveLength(1);
  await page.clock.fastForward(15 * 60000); await expect(picker).toHaveAttribute("data-status", "busy");
  await page.reload(); picker = await profile(page); await expect(picker).toHaveAttribute("data-status", "busy");
  expect((await new AxeBuilder({page}).options({resultTypes: ["violations"]}).withTags(["wcag2a", "wcag2aa", "wcag21aa", "wcag22aa"]).analyze()).violations).toEqual([]);

});
test("manual status works when a browser filter blocks the activity URL", async ({page, request}) => {
  const blocked: string[] = [];
  await page.route(url => url.pathname.endsWith("/api/v1/activity"), (route) => {
    blocked.push(route.request().url());
    return route.abort("blockedbyclient");
  });
  const picker = await profile(page);
  await chooseStatus(page, picker, "busy");
  await expect(picker).toHaveAttribute("data-status", "busy");
  const calls = await (await request.get(`${mock}/test/mailbox-calls`)).json();
  expect(blocked).toEqual([]);
  const index = calls.findIndex((call: {path: string}) => call.path.endsWith("human-status"));
  expect(calls[index - 1]).toEqual({path: "/api/v1/session:use"});
  expect(calls.filter((call: {path: string}) => call.path === "/api/v1/session:use")).toHaveLength(1);
});
test("the away row reads \"Away after idle\" with short options and no trailing text (1440 desktop, 390 phone)", async ({page}, info) => {
  const width = info.project.name === "phone" ? 390 : 1440;
  if (width === 1440) await page.setViewportSize({width, height: 900});
  const panel = await settings(page);
  const select = panel.getByRole("combobox", {name: "Away after idle", exact: true});
  await expect(select).toBeVisible();
  await expect(select.locator("option")).toHaveText(["5 min", "10 min", "15 min", "30 min", "1 hour", "Never"]);
  expect(await select.locator("option").evaluateAll(o => o.map(e => (e as HTMLOptionElement).value))).toEqual(["5", "10", "15", "30", "60", "0"]);
  await expect(select).toHaveValue("10");
  const row = select.locator("xpath=ancestor::label[1]");
  // A native select puts all its option texts into the label's text; the row's own words are what is outside the select.
  expect((await row.evaluate(el => {const copy = el.cloneNode(true) as HTMLElement; copy.querySelectorAll("select").forEach(x => x.remove()); return (copy.textContent ?? "").replace(/\s+/g, " ").trim();}))).toBe("Away after idle");
  await expect(row).not.toContainText("Set me away after");
  expect(await row.evaluate(el => el.lastElementChild?.tagName)).not.toBe("SPAN"); // no trailing text after the control
  await expect(row).toHaveAttribute("title", "Without keyboard, pointer or focus activity");
  await expectLayoutBounds(page, info, `human-status away row ${width}`);
  expect((await new AxeBuilder({page}).options({resultTypes: ["violations"]}).withTags(["wcag2a", "wcag2aa", "wcag21aa", "wcag22aa"]).analyze()).violations).toEqual([]);
});
test("auto-away reports activity passively, restores on input, and honors Off", async ({page, request}) => {
  const panel = await settings(page);
  await panel.getByRole("combobox", {name: "Away after idle", exact: true}).selectOption("5");
  await page.keyboard.press("Escape");
  await page.clock.runFor(5 * 60000);
  await expect.poll(async () => (await (await request.get(`${mock}/test/mailbox-calls`)).json()).filter((call: {path: string; automatic?: boolean}) => call.path.endsWith("human-status") && call.automatic).length).toBe(1);
  let calls = await (await request.get(`${mock}/test/mailbox-calls`)).json();
  expect(calls.some((call: {path: string}) => call.path === "/api/v1/session/human-activity")).toBe(true);
  expect(calls.filter((call: {path: string}) => call.path === "/api/v1/session:use")).toHaveLength(0);
  // Inspect without a pointer/focus event, which itself is real activity.
  await expect(page.getByRole("button", {name: "Your status", includeHidden: true})).toHaveAttribute("data-status", "away");
  await page.getByRole("textbox", {name: "Message", exact: true}).press("a");
  await expect(page.getByRole("button", {name: "Your status", includeHidden: true})).toHaveAttribute("data-status", "available");
  const reopened = await settings(page); await reopened.getByRole("combobox", {name: "Away after idle", exact: true}).selectOption("0");
  await page.keyboard.press("Escape");
  await page.clock.fastForward(60 * 60000);
  calls = await (await request.get(`${mock}/test/mailbox-calls`)).json();
  expect(calls.filter((call: {path: string}) => call.path.endsWith("human-status"))).toEqual([
    {path: "/api/v1/session/human-status", state: "away", automatic: true, idle_minutes: 5},
  ]);
  await page.reload(); const afterReload = await settings(page);
  await expect(afterReload.getByRole("combobox", {name: "Away after idle", exact: true})).toHaveValue("0");
});
test("a failed manual activity request never sends status", async ({page, request}) => {
  let intercepted = 0;
  await page.route(url => url.pathname.endsWith("/api/v1/session:use"), route => {if(route.request().method()!=="POST")return route.continue();intercepted++;return route.fulfill({status:503,body:"{}",contentType:"application/json"});});
  const picker = await profile(page); await picker.click(); await page.getByRole("dialog", {name: "Choose your status", exact: true}).getByRole("button", {name: "Away", exact: true}).click();
  await expect.poll(() => intercepted).toBe(1);
  await expect(page.getByRole("alert").filter({hasText: "Couldn’t update status."})).toBeVisible();
  await expect(picker).toHaveAttribute("data-status", "available");
  expect((await (await request.get(`${mock}/test/mailbox-calls`)).json()).filter((call: {path: string}) => call.path.endsWith("human-status"))).toHaveLength(0);
});

test("another tab's input postpones this tab's idle timer", async ({page, context, request}) => {
  const panel = await settings(page); await panel.getByRole("combobox", {name: "Away after idle", exact: true}).selectOption("5");
  await page.keyboard.press("Escape");
  // Playwright's clock is context-wide, so each advance affects both tabs.
  const other = await context.newPage();
  await openPaired(other); await expect(other.locator(".connection")).toHaveAttribute("data-state", "connected");
  await page.clock.fastForward(4 * 60000);
  await other.getByRole("textbox", {name: "Message", exact: true}).press("a");
  await page.clock.fastForward(1 * 60000);
  let calls = await (await request.get(`${mock}/test/mailbox-calls`)).json();
  expect(calls.filter((call: {path: string}) => call.path.endsWith("human-status"))).toHaveLength(0);
  await page.clock.fastForward(4 * 60000);
  // Both tabs may send; the core serializes the idempotent transition.
  await expect.poll(async () => (await (await request.get(`${mock}/test/mailbox-calls`)).json()).some((call: {path: string; state?: string}) => call.path.endsWith("human-status") && call.state === "away")).toBe(true);
  await other.close();
});

test("an automatic failure is silent and never becomes a retry loop", async ({page}) => {
  const attempts: unknown[] = [];
  await page.route(url => url.pathname.endsWith("/api/v1/session/human-status"), (route) => { if(route.request().method()!=="PUT")return route.continue(); attempts.push(route.request().postDataJSON()); return route.fulfill({status: 503, body: "{}", contentType: "application/json"}); });
  await page.clock.fastForward(10 * 60000); await expect.poll(() => attempts.length).toBe(1);
  await expect(page.getByRole("alert").filter({hasText: "Couldn’t update status."})).toHaveCount(0);
  await page.clock.fastForward(10 * 60000); expect(attempts).toHaveLength(1);
});

for (const colorScheme of ["light", "dark"] as const) {
  test(`automatic and manual Away keep the same profile height in ${colorScheme}`, async ({page}, info) => {
    const width = info.project.name === "phone" ? 390 : 1440;
    if (width === 1440) await page.setViewportSize({width, height: 900});
    await page.emulateMedia({colorScheme});
    const picker = await profile(page);
    const detail = picker.locator(".profile-label small");

    await chooseStatus(page, picker, "away");
    await expect(picker).toHaveAttribute("title", "Away · Online");
    await expect(detail).toHaveText("Online · Away");
    const manual = await picker.boundingBox();
    expect(manual).not.toBeNull();

    await chooseStatus(page, picker, "available");
    const panel = await settings(page);
    await panel.getByRole("combobox", {name: "Away after idle", exact: true}).selectOption("5");
    await page.keyboard.press("Escape");
    await page.clock.fastForward(5 * 60000);
    await expect(picker).toHaveAttribute("data-status", "away");
    await expect(detail).toHaveText("Online · Away");
    await expect(picker).toHaveAttribute("title", "Away (automatic) · Online");
    expect((await picker.boundingBox())?.height).toBe(manual!.height);
    await expectLayoutBounds(page, info, `Away profile ${width} ${colorScheme}`);
    await info.attach("automatic-away-profile", {body: await page.screenshot(), contentType: "image/png"});

    // A pointer or key would restore Available before the choices could be read.
    await picker.evaluate(button => button.click());
    await expect(panel).toBeVisible();
    await expect(picker).toHaveAttribute("data-status", "away");
    await expect(panel.locator(".status-choice[aria-pressed=false]")).toHaveCount(3);
    await expectLayoutBounds(page, info, `Away popover ${width} ${colorScheme}`);
    const results = await new AxeBuilder({page}).options({resultTypes: ["violations"]})
      .withTags(["wcag2a", "wcag2aa", "wcag21aa", "wcag22aa"]).analyze();
    expect(results.violations).toEqual([]);
  });
}
