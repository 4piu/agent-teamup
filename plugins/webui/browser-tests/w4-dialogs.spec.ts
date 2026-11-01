import {expect, test, type Locator, type Page} from "@playwright/test";
import {mock, openP6Add, p6Command, p6Fixture} from "./p6-fixture";
import {openPaired} from "./auth-helpers";
import {personRow} from "./member-card-helpers";

// W-4, dev-notes 3c099b1, frozen product base 7afa925b. Browser caller
// evidence only; acceptance on a reviewed composed head is a later stage.
const workerID = "mem_worker1", workerName = "opencode-worker a1b2c3";
test.afterEach(async ({request}) => {expect((await request.post(`${mock}/test/reset`)).ok()).toBe(true);});

async function viewport(page: Page) {
  await page.setViewportSize(page.viewportSize()!.width < 640 ? {width:390, height:844} : {width:1280, height:800});
}
async function inViewport(element: Locator, page: Page) {
  const box = (await element.boundingBox())!;
  expect(box).not.toBeNull();
  expect(box.x).toBeGreaterThanOrEqual(0);
  expect(box.y).toBeGreaterThanOrEqual(0);
  expect(box.x + box.width).toBeLessThanOrEqual(page.viewportSize()!.width);
  expect(box.y + box.height).toBeLessThanOrEqual(page.viewportSize()!.height);
}

for (const mode of ["create", "add_existing"] as const) {
  for (const exit of ["Escape", "Close"] as const) {
    test(`W4-T1 / W4-1: ${mode} starts on header Close and returns focus after ${exit}`, async ({page}) => {
      await viewport(page);
      const fixture = await p6Fixture(page);
      const dialog = await openP6Add(page, mode);
      const close = dialog.locator("header").getByRole("button", {name:"Close", exact:true});
      await expect(close).toBeVisible();
      await expect(close).toBeFocused();
      await expect(close).toHaveAttribute("data-variant", "ghost");
      await expect(dialog.locator(".dialog-actions").getByRole("button")).toHaveText(["Cancel", mode === "create" ? "Create" : "Add"]);
      if (exit === "Escape") await page.keyboard.press("Escape"); else await close.click();
      await expect(dialog).toHaveCount(0);
      await expect(page.getByRole("button", {name:"Add agent", exact:true})).toBeFocused();
      expect(fixture.posts).toHaveLength(0);
    });
  }

  test(`W4-T1 / layout / P-10: ${mode} pins header, result and actions around Agent choices`, async ({page}) => {
    await viewport(page);
    const fixture = await p6Fixture(page);
    fixture.readState = "failed";
    fixture.readText = "The configured app is temporarily unavailable; try the existing action again.";
    const dialog = await openP6Add(page, mode);
    await expect(dialog.getByRole("combobox", {name:"Template", exact:true})).toHaveValue("first");
    if (mode === "add_existing") await dialog.getByRole("combobox", {name:"Conversation", exact:true}).selectOption("existing-1");
    await dialog.getByRole("textbox", {name:"Name", exact:true}).fill("Layout worker");
    const choices = dialog.getByRole("region", {name:"Agent choices", exact:true});
    const header = dialog.locator("header"), actions = dialog.locator(".dialog-actions");
    const dimensions = await dialog.evaluate(element => ({
      width:element.getBoundingClientRect().width, height:element.getBoundingClientRect().height,
      rem:parseFloat(getComputedStyle(document.documentElement).fontSize),
      space8:parseFloat(getComputedStyle(element).getPropertyValue("--space-8"))
    }));
    // Layout-sheet width is exact; a CSS pixel rounding tolerance is not a new product bound.
    expect(Math.abs(dimensions.width - Math.min(28 * dimensions.rem, page.viewportSize()!.width - 2 * dimensions.rem))).toBeLessThanOrEqual(1);
    // Read the resolved max-height, because --space-8 may itself be a rem expression.
    expect(dimensions.height).toBeLessThanOrEqual(await dialog.evaluate(element => parseFloat(getComputedStyle(element).maxHeight)));
    await inViewport(header, page); await inViewport(actions, page);
    expect(await dialog.evaluate(element => element.scrollHeight - element.clientHeight)).toBeLessThanOrEqual(1);
    await choices.evaluate(element => {element.scrollTop = 0;});
    const before = await choices.evaluate(element => element.scrollTop);
    await dialog.getByRole("button", {name:mode === "create" ? "Create" : "Add", exact:true}).click();
    await expect.poll(() => fixture.posts.length).toBe(1);
    await expect.poll(() => fixture.reads.length).toBeGreaterThan(0);
    const alert = dialog.getByRole("alert").filter({hasText:fixture.readText});
    await expect(alert).toBeVisible();
    // M-008's three retained P-10 assertions: result outside choices, above
    // actions, with the choices' scroll position unchanged after failure.
    expect(await alert.evaluate(element => element.closest(".add-agent-content") === null)).toBe(true);
    const result = (await alert.boundingBox())!, footer = (await actions.boundingBox())!;
    expect(result.y + result.height).toBeLessThanOrEqual(footer.y);
    expect(await choices.evaluate(element => element.scrollTop)).toBe(before);
    await inViewport(header, page); await inViewport(actions, page); await inViewport(alert, page);
    expect(await dialog.evaluate(element => element.scrollHeight - element.clientHeight)).toBeLessThanOrEqual(1);
    await dialog.getByRole("button", {name:"Cancel", exact:true}).click();
    await expect(dialog).toHaveCount(0);
  });
}

for (const state of ["failed", "refused"] as const) {
  test(`W4-T3 / W4-4: roster retains ${state} removal reason after the member row is gone`, async ({page, request}) => {
    await viewport(page);
    expect((await request.post(`${mock}/test/reset`)).ok()).toBe(true);
    expect((await request.post(`${mock}/test/seed-demo`)).ok()).toBe(true);
    const room = await (await request.get(`${mock}/test/snapshot`)).json();
    for (const list of [room.members, room.live.members]) Object.assign(list.find((member:{id:string}) => member.id === workerID), {membership:"dismissed", dismissed_at:new Date().toISOString(), presence:"offline"});
    room.through_sequence++;
    expect((await request.post(`${mock}/test/snapshot`, {data:room})).ok()).toBe(true);
    const command = {...p6Command("remove", {conversation:"keep"}), member_id:workerID, state,
      result_text:"The worker host refused this.", finished_at:new Date().toISOString()};
    let interceptions = 0;
    await page.route(url => url.pathname.endsWith("/api/v1/workers/open-commands"), async route => {
      expect(route.request().method()).toBe("GET");
      interceptions++;
      await route.fulfill({json:{items:[{command, member_name:workerName}], has_more:false}});
    });
    await openPaired(page);
    await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
    if (page.viewportSize()!.width < 640) await page.getByRole("button", {name:"Members", exact:true}).click();
    // Populated roster and route-hit proof prevent an unopened/empty pane
    // or an unmatched query-string route from masquerading as the oracle.
    await expect.poll(() => page.locator("#roster-panel .person").count()).toBeGreaterThan(0);
    await expect.poll(() => interceptions).toBeGreaterThan(0);
    await expect(personRow(page, workerName)).toHaveCount(0);
    await expect(page.locator("#roster-panel .worker-removals").getByRole("status")).toHaveText(`Removing ${workerName}: The worker host refused this.`);
  });
}
