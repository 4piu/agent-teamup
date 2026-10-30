import {openPaired, expectPageConnected} from "./auth-helpers";
import {expect, test, type APIRequestContext, type Page} from "@playwright/test";
import {writeFile} from "node:fs/promises";
import {channelEditControl, openChannelDetails} from "./message-actions";

// The owner's order for the channel and member lists, saved as one revisioned
// document and shown in every browser. Drag, channel-details and Alt+↑/↓ moves.
const mock = `http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}`;
const demoChannels = ["# global", "# ops", "# p3b-manager", "# reviews", "# webui"];

async function load(page: Page) {
  await openPaired(page);
  await expectPageConnected(page);
}
const phone = (page: Page) => page.viewportSize()!.width < 600;
// A phone drawer slides in; a step or picture that follows waits until it has settled in place.
async function showChannels(page: Page) {
  if (!phone(page)) return;
  const toggle = page.getByRole("button", {name: "Channels", exact: true});
  if (await toggle.getAttribute("aria-expanded") !== "true") await toggle.click();
  await expect.poll(() => page.locator("#channel-panel").evaluate((element) => Math.round(element.getBoundingClientRect().left))).toBeGreaterThanOrEqual(0);
}
async function showMembers(page: Page) {
  if (!phone(page)) return;
  const toggle = page.getByRole("button", {name: "Members", exact: true});
  if (await toggle.getAttribute("aria-expanded") !== "true") await toggle.click();
  await expect.poll(() => page.locator("#roster-panel").evaluate((element) => Math.round(element.getBoundingClientRect().right - window.innerWidth))).toBeLessThanOrEqual(0);
}
const channelRows = (page: Page) => page.locator(".channels li[data-order-id]");
const channelNames = (page: Page) => channelRows(page).locator(".channel-label");
const memberRows = (page: Page) => page.locator("#roster-panel .person[data-order-id]");
const memberNames = (page: Page) => memberRows(page).locator(".person-name");
const channelRow = (page: Page, label: string) => channelRows(page).filter({has: page.locator(".channel-label", {hasText: new RegExp(`^${label}$`)})});
const memberRow = (page: Page, name: string) => memberRows(page).filter({has: page.locator(".person-name", {hasText: name})});
const saved = async (request: APIRequestContext) => (await (await request.get(`${mock}/test/sidebar-order`)).json());
async function channelPosition(page: Page, label: string) {
  await showChannels(page);
  const row = channelRow(page, label);
  if (!phone(page)) await row.hover();
  await openChannelDetails(page, row, label);
  const dialog = page.getByRole("dialog", {name: label, exact: true});
  await expect(dialog).toBeVisible();
  return {dialog, controls: dialog.getByRole("group", {name: "Position in sidebar"})};
}
async function closeChannelDetails(page: Page, dialog: ReturnType<Page["getByRole"]>) {
  await dialog.getByRole("button", {name: "Close", exact: true}).click();
  await expect(dialog).toHaveCount(0);
}
async function nativeDrag(page: Page, handle: ReturnType<Page["locator"]>, target: ReturnType<Page["locator"]>, lowerHalf = true) {
  const transfer = await page.evaluateHandle(() => new DataTransfer());
  await handle.dispatchEvent("dragstart", {dataTransfer: transfer});
  const box = (await target.boundingBox())!;
  await target.dispatchEvent("dragover", {dataTransfer: transfer, clientX: box.x + box.width / 2, clientY: box.y + box.height * (lowerHalf ? .75 : .25)});
  return transfer;
}
// One save is in flight at a time and further moves wait for it, so a step that follows a move waits for it to be
// saved on the server and for each page to have processed the response, which re-enables its handles.
const savedRevision = async (request: APIRequestContext, revision: number, ...pages: Page[]) => {
  await expect.poll(async () => (await saved(request)).document.revision).toBe(revision);
  for (const page of pages) await expect(page.locator('.drag-handle[aria-disabled="true"]')).toHaveCount(0);
};

test.beforeEach(async ({request}) => {
  await request.post(`${mock}/test/reset`);
  await request.post(`${mock}/test/seed-demo`);
});
test.afterAll(async ({request}) => { await request.post(`${mock}/test/reset`); });

test("with nothing saved the lists keep today's order", async ({page}) => {
  await load(page);
  await showChannels(page);
  await expect(channelNames(page)).toHaveText(demoChannels);
});

test("Alt+↓ and Alt+↑ move a focused channel row, save at once and announce it", async ({page, request}, testInfo) => {
  test.skip(phone(page), "keyboard shortcut flow");
  await load(page);
  await channelRow(page, "# ops").locator(".channel-button").focus();
  await page.keyboard.press("Alt+ArrowDown");
  await expect(channelNames(page)).toHaveText(["# global", "# p3b-manager", "# ops", "# reviews", "# webui"]);
  await expect(page.getByRole("status").filter({hasText: "Moved # ops above # reviews"})).toBeAttached();
  // The row keeps keyboard focus after it moved.
  await expect(channelRow(page, "# ops").locator(".channel-button")).toBeFocused();
  await savedRevision(request, 1, page);
  await page.keyboard.press("Alt+ArrowUp");
  await savedRevision(request, 2, page);
  await page.keyboard.press("Alt+ArrowUp");
  await expect(channelNames(page)).toHaveText(["# ops", "# global", "# p3b-manager", "# reviews", "# webui"]);
  await savedRevision(request, 3, page);
  const {document, puts} = await saved(request);
  expect(document.revision).toBe(3);
  expect(document.channels).toEqual(expect.arrayContaining(["chn_global"]));
  expect(puts.map((put: {expected_revision: number}) => put.expected_revision)).toEqual([0, 1, 2]);
  expect(testInfo.project.name).toBe("desktop");
});

test("Move up and Move down in channel details and a member's menu", async ({page, request}) => {
  await load(page);
  let position = await channelPosition(page, "# webui");
  await position.controls.getByRole("button", {name: "Move up", exact: true}).click();
  await closeChannelDetails(page, position.dialog);
  await showChannels(page);
  await expect(channelNames(page)).toHaveText(["# global", "# ops", "# p3b-manager", "# webui", "# reviews"]);
  await savedRevision(request, 1, page);
  // The first row cannot move up, and says so.
  position = await channelPosition(page, "# global");
  await position.controls.getByRole("button", {name: "Move up", exact: true}).click({force: true});
  await expect(position.dialog.getByRole("alert").filter({hasText: "It is already first."})).toBeVisible();
  await closeChannelDetails(page, position.dialog);
  await showMembers(page);
  const before = await memberNames(page).allTextContents();
  const first = memberRow(page, before[0]);
  await first.getByRole("button", {name: `Actions for ${before[0]}`}).click();
  await page.getByRole("menuitem", {name: "Move down", exact: true}).click();
  await expect(memberNames(page)).toHaveText([before[1], before[0], ...before.slice(2)]);
  await savedRevision(request, 2, page);
  expect((await saved(request)).document.members).toHaveLength(before.length);
});

test("on touch every row's ⋯ menu moves it up or down, and an end row says why it cannot", async ({page, request}) => {
  test.skip(!phone(page), "touch behaviour");
  await load(page);
  await showChannels(page);
  const reorder = async (label: string, move: "Move up" | "Move down") => {
    await channelRow(page, label).getByRole("button", {name: `Reorder ${label}`}).click();
    const sheet = page.getByRole("dialog", {name: `Reorder ${label}`});
    await sheet.getByRole("button", {name: move, exact: true}).click({force: true});
  };
  await reorder("# webui", "Move up");
  await expect(channelNames(page)).toHaveText(["# global", "# ops", "# p3b-manager", "# webui", "# reviews"]);
  await savedRevision(request, 1, page);
  await reorder("# global", "Move up");
  await expect(page.getByRole("alert").filter({hasText: "It is already first."})).toBeVisible();
  await expect(channelNames(page)).toHaveText(["# global", "# ops", "# p3b-manager", "# webui", "# reviews"]);
  await reorder("# reviews", "Move down");
  await expect(page.getByRole("alert").filter({hasText: "It is already last."})).toBeVisible();
  expect((await saved(request)).document.revision).toBe(1);
});

test("dragging a row by its handle moves it", async ({page, request}) => {
  test.skip(phone(page), "drag is a pointer behaviour");
  await load(page);
  await channelRow(page, "# webui").hover();
  await channelRow(page, "# webui").getByRole("button", {name: "Drag # webui to reorder"}).dragTo(channelRow(page, "# ops"), {targetPosition: {x: 40, y: 2}});
  await expect(channelNames(page)).toHaveText(["# global", "# webui", "# ops", "# p3b-manager", "# reviews"]);
  await savedRevision(request, 1, page);
  const names = await memberNames(page).allTextContents();
  const last = memberRow(page, names.at(-1)!);
  await last.hover();
  await last.getByRole("button", {name: `Drag ${names.at(-1)} to reorder`}).dragTo(memberRow(page, names[0]), {targetPosition: {x: 60, y: 2}});
  await expect(memberNames(page)).toHaveText([names.at(-1)!, ...names.slice(0, -1)]);
  await savedRevision(request, 2, page);
});

for (const colorScheme of ["light", "dark"] as const) {
  test(`live drag swap and member alignment evidence in ${colorScheme}`, async ({page, request}, testInfo) => {
    await page.emulateMedia({colorScheme}); await load(page);
    const widths = phone(page) ? [390, 320] : [1280];
    for (const width of widths) {
      await page.setViewportSize({width, height: width === 1280 ? 900 : 800}); await showChannels(page);
      const source = channelRow(page, "# webui"), target = channelRow(page, "# ops"), handle = source.getByRole("button", {name: "Drag # webui to reorder"});
      if (phone(page)) {
        // Touch has no drag handle; each row's ⋯ offers Move up and Move down instead.
        await expect(handle).toHaveCount(0);
        await expect(source.getByRole("button", {name: "Reorder # webui"})).toBeVisible();
      } else {
        await source.hover();
        await expect(handle).toBeVisible();
        expect(await handle.evaluate((element) => getComputedStyle(element).backgroundColor)).toMatch(/^(transparent|rgba\(0, 0, 0, 0\))$/);
        await nativeDrag(page, handle, target, false);
        await expect(channelNames(page)).toHaveText(["# global", "# webui", "# ops", "# p3b-manager", "# reviews"]);
        expect((await saved(request)).puts).toHaveLength(0);
        await page.screenshot({path: testInfo.outputPath(`drag-mid-swap-${colorScheme}-${width}.png`)});
        await handle.dispatchEvent("dragend");
        await expect(channelNames(page)).toHaveText(demoChannels);
        expect((await saved(request)).puts).toHaveLength(0);
      }
      if (phone(page)) await page.keyboard.press("Escape"); await showMembers(page);
      const member = memberRows(page).first(), avatar = member.locator(".member-avatar-button"), body = member.locator(".person-body"), dot = avatar.locator(".presence-dot");
      const [avatarBox, bodyBox, dotBox] = await Promise.all([avatar.boundingBox(), body.boundingBox(), dot.boundingBox()]);
      expect(Math.abs((avatarBox!.y + avatarBox!.height / 2) - (bodyBox!.y + bodyBox!.height / 2))).toBeLessThanOrEqual(1);
      expect(dotBox!.x + dotBox!.width / 2).toBeGreaterThan(avatarBox!.x + avatarBox!.width * .75);
      expect(dotBox!.y + dotBox!.height / 2).toBeGreaterThan(avatarBox!.y + avatarBox!.height * .75);
      await page.screenshot({path: testInfo.outputPath(`member-alignment-${colorScheme}-${width}.png`)});
      if (phone(page)) await page.keyboard.press("Escape");
    }
  });
}

test("FLIP animation stays inside the active list when another surface has duplicate row ids", async ({page}, testInfo) => {
  test.skip(phone(page), "duplicate desktop surfaces"); await load(page);
  await page.locator(".channels-section > ul").evaluate((list) => list.setAttribute("data-animation-surface", "active"));
  await page.evaluate(() => {
    const duplicate = document.createElement("ul"); duplicate.dataset.animationSurface = "duplicate";
    duplicate.innerHTML = '<li data-order-id="chn_ops" style="position:fixed;top:0">duplicate</li>'; document.body.prepend(duplicate);
    const original = Element.prototype.animate; (window as unknown as {at53Animations: Array<{id?: string; surface?: string}>}).at53Animations = [];
    Element.prototype.animate = function(...args) {
      (window as unknown as {at53Animations: Array<{id?: string; surface?: string}>}).at53Animations.push({id: (this as HTMLElement).dataset.orderId, surface: (this as HTMLElement).closest<HTMLElement>("[data-animation-surface]")?.dataset.animationSurface});
      return original.apply(this, args);
    };
  });
  const source = channelRow(page, "# webui"), target = channelRow(page, "# ops"), handle = source.getByRole("button", {name: "Drag # webui to reorder"});
  await nativeDrag(page, handle, target, false); await page.waitForTimeout(150);
  const animations = await page.evaluate(() => (window as unknown as {at53Animations: Array<{id?: string; surface?: string}>}).at53Animations);
  expect(animations.some((entry) => entry.surface === "duplicate")).toBe(false); expect(animations.some((entry) => entry.surface === "active")).toBe(true);
  const evidence = testInfo.outputPath("animation-scope.json"); await writeFile(evidence, JSON.stringify(animations, null, 2));
  await testInfo.attach("animation-scope.json", {path: evidence, contentType: "application/json"}); await handle.dispatchEvent("dragend");
});

test("a saved order is shown after a reload, with new channels last and deleted ones skipped", async ({page, request}) => {
  await request.post(`${mock}/test/sidebar-order`, {data: {revision: 5, channels: ["chn_deleted", "chn_webui", "chn_global"], members: []}});
  await load(page);
  await showChannels(page);
  const names = await channelNames(page).allTextContents();
  expect(names.slice(0, 2)).toEqual(["# webui", "# global"]);
  expect(names).toHaveLength(demoChannels.length);
  await page.reload();
  await expectPageConnected(page);
  await showChannels(page);
  await expect(channelNames(page)).toHaveText(names);
});

test("two browsers see the same order, and a stale move gets the current order and a notice", async ({browser, page, request}) => {
  await load(page);
  await showChannels(page);
  const second = await browser.newContext({viewport: page.viewportSize()!});
  const other = await second.newPage();
  await load(other);
  await showChannels(other);
  await expect(channelNames(other)).toHaveText(demoChannels);
  // The first browser moves a channel.
  let position = await channelPosition(page, "# webui");
  await position.controls.getByRole("button", {name: "Move up", exact: true}).click();
  await closeChannelDetails(page, position.dialog);
  await showChannels(page);
  await expect(channelNames(page)).toHaveText(["# global", "# ops", "# p3b-manager", "# webui", "# reviews"]);
  await savedRevision(request, 1, page);
  // The second still shows the old order until it refreshes; its move is stale.
  await expect(channelNames(other)).toHaveText(demoChannels);
  position = await channelPosition(other, "# ops");
  await position.controls.getByRole("button", {name: "Move down", exact: true}).click();
  await closeChannelDetails(other, position.dialog);
  await showChannels(other);
  await expect(other.getByRole("alert").filter({hasText: "The order was changed elsewhere"})).toBeVisible();
  await expect(channelNames(other)).toHaveText(["# global", "# ops", "# p3b-manager", "# webui", "# reviews"]);
  // Nothing was overwritten, and the repeated move succeeds.
  expect((await saved(request)).document.revision).toBe(1);
  position = await channelPosition(other, "# ops");
  await position.controls.getByRole("button", {name: "Move down", exact: true}).click();
  await closeChannelDetails(other, position.dialog);
  await showChannels(other);
  await expect(channelNames(other)).toHaveText(["# global", "# p3b-manager", "# ops", "# webui", "# reviews"]);
  await savedRevision(request, 2, other);
  await second.close();
});

test("a failed save puts the previous order back with a notice", async ({page, request}) => {
  await load(page);
  await showChannels(page);
  await request.post(`${mock}/test/sidebar-order-fail-next`, {data: {status: 500, body: {error: {code: "sidebar_order_unwritable", message: "cannot save the order"}}}});
  const position = await channelPosition(page, "# ops");
  await position.controls.getByRole("button", {name: "Move down", exact: true}).click();
  await closeChannelDetails(page, position.dialog);
  await showChannels(page);
  await expect(page.getByRole("alert").filter({hasText: "The room had a problem with this. Try again; if it keeps happening, restart the room."})).toBeVisible();
  await expect(channelNames(page)).toHaveText(demoChannels);
  await page.getByRole("alert").filter({hasText: "The room had a problem with this. Try again; if it keeps happening, restart the room."}).getByRole("button", {name: "Dismiss"}).click();
  await expect(page.getByRole("alert").filter({hasText: "The room had a problem with this. Try again; if it keeps happening, restart the room."})).toHaveCount(0);
});

test("the window gaining focus refreshes the order", async ({browser, page, request}) => {
  await load(page);
  await showChannels(page);
  await request.post(`${mock}/test/sidebar-order`, {data: {revision: 2, channels: ["chn_webui"], members: []}});
  await expect(channelNames(page)).toHaveText(demoChannels);
  await page.evaluate(() => window.dispatchEvent(new Event("focus")));
  await expect(channelNames(page).first()).toHaveText("# webui");
  expect(browser).toBeTruthy();
});

for (const colorScheme of ["light", "dark"] as const) {
  test(`the channel boxes, position controls, member cards and a notice in ${colorScheme}`, async ({page, request}, testInfo) => {
    await page.emulateMedia({colorScheme});
    await load(page);
    await showChannels(page);
    const navigation = page.getByRole(phone(page) ? "dialog" : "navigation", {name: "Room navigation"});
    await expect(navigation.getByRole("button", {name: "For you", exact: true})).toBeVisible();
    const personalBottom = (await navigation.locator(".personal-views").boundingBox())!.y + (await navigation.locator(".personal-views").boundingBox())!.height;
    expect(personalBottom).toBeLessThan((await navigation.getByRole("heading", {name: "Channels", exact: true}).boundingBox())!.y);
    // A pointer device reorders by dragging; touch has the ⋯ menu on every row.
    await expect(navigation.getByRole("button", {name: /^Reorder #/})).toHaveCount(phone(page) ? await channelRows(page).count() : 0);
    const row = channelRow(page, "# ops");
    if (!phone(page)) {
      await row.hover();
      await expect(row.getByRole("button", {name: "Drag # ops to reorder"})).toBeVisible();
    }
    const edit = await channelEditControl(page, row, "# ops");
    await edit.focus();
    await expect(edit).toBeVisible();
    expect(await edit.evaluate((element) => getComputedStyle(element).backgroundColor)).toMatch(/^(transparent|rgba\(0, 0, 0, 0\))$/);
    await page.screenshot({path: testInfo.outputPath(`channel-box-${colorScheme}-${testInfo.project.name}.png`)});
    let position = await channelPosition(page, "# ops");
    await expect(position.controls.getByRole("button", {name: "Move up", exact: true})).toBeVisible();
    await expect(position.controls.getByRole("button", {name: "Move down", exact: true})).toBeVisible();
    await page.screenshot({path: testInfo.outputPath(`channel-position-${colorScheme}-${testInfo.project.name}.png`)});
    await closeChannelDetails(page, position.dialog);
    await showChannels(page);
    await request.post(`${mock}/test/sidebar-order-fail-next`, {data: {status: 500, body: {error: {code: "sidebar_order_unwritable", message: "cannot save the order"}}}});
    position = await channelPosition(page, "# ops");
    await position.controls.getByRole("button", {name: "Move down", exact: true}).click();
    await closeChannelDetails(page, position.dialog);
    await showChannels(page);
    await expect(page.getByRole("alert").filter({hasText: "The room had a problem with this. Try again; if it keeps happening, restart the room."})).toBeVisible();
    await page.screenshot({path: testInfo.outputPath(`order-notice-${colorScheme}-${testInfo.project.name}.png`)});
    if (phone(page)) await page.keyboard.press("Escape");
    await showMembers(page);
    const cards = memberRows(page);
    expect(await cards.first().evaluate((element) => getComputedStyle(element).borderTopStyle)).toBe("solid");
    expect(parseFloat(await cards.first().evaluate((element) => getComputedStyle(element).borderTopLeftRadius))).toBeGreaterThan(0);
    const names = await memberNames(page).allTextContents();
    const source = memberRow(page, names.at(-1)!);
    const target = memberRow(page, names[0]);
    if (phone(page)) {
      await expect(source.getByRole("button", {name: `Drag ${names.at(-1)} to reorder`})).toHaveCount(0);
      await page.screenshot({path: testInfo.outputPath(`member-cards-${colorScheme}-${testInfo.project.name}.png`)});
      return;
    }
    await source.hover();
    const transfer = await nativeDrag(page, source.getByRole("button", {name: `Drag ${names.at(-1)} to reorder`}), target, false);
    await expect(source).toHaveAttribute("data-dragging", "true");
    expect(await source.evaluate((element) => getComputedStyle(element).borderTopStyle)).toBe("solid");
    await page.screenshot({path: testInfo.outputPath(`member-cards-${colorScheme}-${testInfo.project.name}.png`)});
    await source.getByRole("button", {name: `Drag ${names.at(-1)} to reorder`}).dispatchEvent("dragend", {dataTransfer: transfer});
  });
}
