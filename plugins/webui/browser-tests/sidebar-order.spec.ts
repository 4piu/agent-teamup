import {openPaired, expectPageConnected} from "./auth-helpers";
import {expect, test, type APIRequestContext, type Page} from "@playwright/test";

import {openChannelDetails, openRowMenu} from "./message-actions";

// The owner's order for the channel and member lists, saved as one revisioned
// document and shown in every browser. Drag, the row menu on touch, and Alt+↑/↓ moves.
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
/** The channel details panel; it no longer holds the sidebar position (PAGEPOLISH M-3). */
async function channelDetails(page: Page, label: string) {
  await showChannels(page);
  const row = channelRow(page, label);
  if (!phone(page)) await row.hover();
  await openChannelDetails(page, row, label);
  const dialog = page.getByRole("dialog", {name: label, exact: true});
  await expect(dialog).toBeVisible();
  return {dialog, controls: dialog.getByRole("group", {name: "Position in sidebar"})};
}
/**
 * Moves a channel one place through the controls that remain: on a pointer device, dragging its handle onto its neighbour (the
 * upper edge puts it before, the lower edge after); on touch, the row menu's Move up / Move down.
 */
async function moveChannel(page: Page, label: string, move: "Move up" | "Move down", neighbour: string) {
  await showChannels(page);
  if (phone(page)) {
    await (await openRowMenu(page, channelRow(page, label), label)).getByRole("menuitem", {name: move, exact: true}).click({force: true});
    return;
  }
  const row = channelRow(page, label), target = channelRow(page, neighbour);
  await row.hover();
  const height = (await target.boundingBox())!.height;
  await row.getByRole("button", {name: `Drag ${label} to reorder`}).dragTo(target, {targetPosition: {x: 40, y: move === "Move up" ? 2 : height - 2}});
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

test("a channel and member move one place by drag or, on touch, row menus", async ({page, request}) => {
  await load(page);
  await moveChannel(page, "# webui", "Move up", "# reviews");
  await showChannels(page);
  await expect(channelNames(page)).toHaveText(["# global", "# ops", "# p3b-manager", "# webui", "# reviews"]);
  await savedRevision(request, 1, page);
  // On touch the first row cannot move up, and says so (a drag has no such move).
  if (phone(page)) {
    await moveChannel(page, "# global", "Move up", "# ops");
    await expect(page.getByRole("alert").filter({hasText: "It is already first."})).toBeVisible();
  }
  if (phone(page)) await page.keyboard.press("Escape");
  await showMembers(page);
  const before = await memberNames(page).allTextContents();
  const first = memberRow(page, before[0]);
  await first.getByRole("button", {name: `Actions for ${before[0]}`}).click();
  if (phone(page)) {
    await page.getByRole("menuitem", {name: "Move down", exact: true}).click();
  } else {
    // CP-5: member menu moves belong only to touch. Keep the same saved-order
    // oracle through the desktop drag control after checking both are absent.
    for (const name of ["Move up", "Move down"]) await expect(page.getByRole("menuitem", {name, exact:true})).toHaveCount(0);
    await page.keyboard.press("Escape");
    await first.hover();
    const next = memberRow(page, before[1]);
    const height = (await next.boundingBox())!.height;
    await first.getByRole("button", {name:`Drag ${before[0]} to reorder`}).dragTo(next, {targetPosition:{x:60,y:height-2}});
  }
  await expect(memberNames(page)).toHaveText([before[1], before[0], ...before.slice(2)]);
  await savedRevision(request, 2, page);
  expect((await saved(request)).document.members).toHaveLength(before.length);
});

test("on touch every row's menu moves it up or down, and an end row says why it cannot", async ({page, request}) => {
  test.skip(!phone(page), "touch behaviour");
  await load(page);
  await showChannels(page);
  const reorder = async (label: string, move: "Move up" | "Move down") => {
    await (await openRowMenu(page, channelRow(page, label), label)).getByRole("menuitem", {name: move, exact: true}).click({force: true});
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
        // Touch has no drag handle; each row's menu offers Move up and Move down instead (no separate Reorder button).
        await expect(handle).toHaveCount(0);
        await expect(source.getByRole("button", {name: /^Reorder /})).toHaveCount(0);
        const menu = await openRowMenu(page, source, "# webui");
        await expect(menu.getByRole("menuitem", {name: "Move up", exact: true})).toBeVisible();
        await expect(menu.getByRole("menuitem", {name: "Move down", exact: true})).toBeVisible();
        await page.keyboard.press("Escape");
        await expect(menu).toHaveCount(0);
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
  await moveChannel(page, "# webui", "Move up", "# reviews");
  await showChannels(page);
  await expect(channelNames(page)).toHaveText(["# global", "# ops", "# p3b-manager", "# webui", "# reviews"]);
  await savedRevision(request, 1, page);
  // The second still shows the old order until it refreshes; its move is stale.
  await expect(channelNames(other)).toHaveText(demoChannels);
  await moveChannel(other, "# ops", "Move down", "# p3b-manager");
  await showChannels(other);
  await expect(other.getByRole("alert").filter({hasText: "The order was changed elsewhere"})).toBeVisible();
  await expect(channelNames(other)).toHaveText(["# global", "# ops", "# p3b-manager", "# webui", "# reviews"]);
  // Nothing was overwritten, and the repeated move succeeds.
  expect((await saved(request)).document.revision).toBe(1);
  await moveChannel(other, "# ops", "Move down", "# p3b-manager");
  await showChannels(other);
  await expect(channelNames(other)).toHaveText(["# global", "# p3b-manager", "# ops", "# webui", "# reviews"]);
  await savedRevision(request, 2, other);
  await second.close();
});

test("a failed save puts the previous order back with a notice", async ({page, request}) => {
  await load(page);
  await showChannels(page);
  await request.post(`${mock}/test/sidebar-order-fail-next`, {data: {status: 500, body: {error: {code: "sidebar_order_unwritable", message: "cannot save the order"}}}});
  await moveChannel(page, "# ops", "Move down", "# p3b-manager");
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
  test(`the channel boxes, the details panel, member cards and a notice in ${colorScheme}`, async ({page, request}, testInfo) => {
    await page.emulateMedia({colorScheme});
    await load(page);
    await showChannels(page);
    const navigation = page.getByRole(phone(page) ? "dialog" : "navigation", {name: "Room navigation"});
    await expect(navigation.getByRole("button", {name: "For you", exact: true})).toBeVisible();
    const personalBottom = (await navigation.locator(".personal-views").boundingBox())!.y + (await navigation.locator(".personal-views").boundingBox())!.height;
    expect(personalBottom).toBeLessThan((await navigation.getByRole("heading", {name: "Channels", exact: true}).boundingBox())!.y);
    // A pointer device reorders by dragging; touch has the row menu (Move up, Move down) on every row, and no separate Reorder button.
    await expect(navigation.getByRole("button", {name: /^Reorder #/})).toHaveCount(0);
    if (phone(page)) for (const label of demoChannels) {
      const menu = await openRowMenu(page, channelRow(page, label), label);
      await expect(menu.getByRole("menuitem", {name: "Move up", exact: true})).toBeVisible();
      await expect(menu.getByRole("menuitem", {name: "Move down", exact: true})).toBeVisible();
      await page.keyboard.press("Escape");
      await expect(menu).toHaveCount(0);
    }
    const row = channelRow(page, "# ops");
    if (!phone(page)) {
      await row.hover();
      await expect(row.getByRole("button", {name: "Drag # ops to reorder"})).toBeVisible();
    }
    // The row's ⋯ (touch: on the open channel's row only) has no filled background.
    const edit = (phone(page) ? channelRows(page).filter({has: page.locator('[aria-current="page"]')}) : row).getByRole("button", {name: /^Actions for /});
    await edit.focus();
    await expect(edit).toBeVisible();
    expect(await edit.evaluate((element) => getComputedStyle(element).backgroundColor)).toMatch(/^(transparent|rgba\(0, 0, 0, 0\))$/);
    await page.screenshot({path: testInfo.outputPath(`channel-box-${colorScheme}-${testInfo.project.name}.png`)});
    const details = await channelDetails(page, "# ops");
    await expect(details.controls, "M-3: no Position in sidebar").toHaveCount(0);
    await page.screenshot({path: testInfo.outputPath(`channel-position-${colorScheme}-${testInfo.project.name}.png`)});
    await closeChannelDetails(page, details.dialog);
    await showChannels(page);
    await request.post(`${mock}/test/sidebar-order-fail-next`, {data: {status: 500, body: {error: {code: "sidebar_order_unwritable", message: "cannot save the order"}}}});
    await moveChannel(page, "# ops", "Move down", "# p3b-manager");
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
