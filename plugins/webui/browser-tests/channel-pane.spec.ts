import {setChoiceByHit} from "./choice-hit";
import {openSettings as openRoomSettings} from "./phone-controls";
import {p5Receipt} from "./p5-receipt-fixture";
import {openPaired, expectPageConnected} from "./auth-helpers";
import AxeBuilder from "@axe-core/playwright";
import {expect, test, type Page} from "./csp-test";

const mock = `http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}`;
async function drawer(page: Page) {
  if (page.viewportSize()!.width < 600) {
    await page.getByRole("button", {name: "Channels", exact: true}).click();
    await expect.poll(() => page.locator("#channel-panel").evaluate(element => Math.round(element.getBoundingClientRect().x))).toBe(0);
  }
}
test.beforeEach(async ({page, request}) => {
  await request.post(`${mock}/test/reset`);
  await request.post(`${mock}/test/seed-demo`);
  await openPaired(page);
  await expectPageConnected(page);
});
test.afterAll(async ({request}) => { await request.post(`${mock}/test/reset`); });

// Decision: compact visual rows without removing addressing or details.
// Serves: the owner's channel-pane spacing report. Evidence: descriptions
// formerly took a second line and pencils duplicated row padding. Alternative:
// hiding controls entirely loses keyboard/touch access. Cost: tooltip checks
// and a >=24px target pin in both viewport projects.
test("channel rows are compact with description tooltips and smaller reachable edit controls", async ({page, request}, testInfo) => {
  // b3758db: a genuinely unread message outside the loaded history page.
  // W5-3: seed the unread state directly; loading the latest page no longer clears every loaded item.
  const history = (await (await request.get(`${mock}/test/room/api/v1/messages?channel_id=chn_global&at_or_before_sequence=200&limit=100`)).json()).messages;
  const unread = {...history.find((item: {id: string}) => item.id === "msg_000"), read_state: [{member_id: "human_self", seen_at: null, reply_state: null, replied_at: null}]};
  expect(unread.id).toBe("msg_000");
  expect((await request.post(`${mock}/test/mailbox`, {data: {history: history.map((item: {id: string}) => item.id === unread.id ? unread : item), inbox: {messages: [unread], has_more: false, next_after_sequence: 1, unseen_total: 1, unseen_urgent: 1}}})).ok()).toBe(true);
  expect((await request.post(`${mock}/test/update-read-state`, {data: {id: unread.id, read_state: unread.read_state}})).ok()).toBe(true);
  await drawer(page);
  const channel = page.locator(".channel-button").filter({hasText: "# global"});
  const row = channel.locator("..");
  // A CSS locator: the badge is visibility:hidden (out of the accessibility tree) while the row's ⋯ shows in its place.
  const badge = row.locator('button.channel-unread-action[aria-label^="Jump to first unread in # global: "][aria-label$=" unread messages"]');
  await expect(channel.locator("small")).toHaveCount(0);
  await expect(channel).toHaveAttribute("data-tooltip", "Room-wide coordination");
  await expect(channel).toHaveAccessibleDescription("Room-wide coordination");
  const touchDevice = await page.evaluate(() => matchMedia("(hover: none)").matches);
  // TD-2: the badge never hides, on touch or with a pointer.
  await expect(badge).toBeVisible();
  await expect(row.locator("button button")).toHaveCount(0);
  expect(await badge.evaluate(element => element.parentElement?.closest("button"))).toBeNull();
  const badgeSize = (await badge.boundingBox())!;
  expect(badgeSize.width).toBeGreaterThanOrEqual(24);
  expect(badgeSize.height).toBeGreaterThanOrEqual(24);
  await channel.hover();
  await expect(page.locator(".tooltip-layer")).toHaveText("Room-wide coordination");
  // AT-319: the row's one ⋯ replaces the pencil; the badge stays and the tab order is link, badge, ⋯.
  const edit = row.getByRole("button", {name: "Actions for # global", exact: true});
  await expect(page.getByRole("button", {name: "Edit # global", exact: true})).toHaveCount(0);
  await edit.focus();
  await expect(edit).toBeFocused();
  expect(await edit.evaluate(element => getComputedStyle(element).opacity)).toBe("1");
  await page.keyboard.press("Shift+Tab");
  await expect(badge).toBeFocused();
  await page.keyboard.press("Shift+Tab");
  await expect(channel).toBeFocused();
  await expect(page.locator(".tooltip-layer")).toHaveText("Room-wide coordination");
  await page.keyboard.press("Tab");
  await expect(badge).toBeFocused();
  await page.keyboard.press("Tab");
  await expect(edit).toBeFocused();
  const size = (await edit.boundingBox())!;
  // Pointer: a small ⋯; touch: a real 44 px target (KA-8).
  if (touchDevice) { expect(size.width).toBeGreaterThanOrEqual(44); expect(size.height).toBeGreaterThanOrEqual(44); }
  else { expect(size.width).toBeGreaterThanOrEqual(24); expect(size.width).toBeLessThanOrEqual(28); expect(size.height).toBeGreaterThanOrEqual(24); expect(size.height).toBeLessThanOrEqual(28); }
  const pane = await page.locator("#channel-panel").evaluate(element => ({
    left: parseFloat(getComputedStyle(element).paddingLeft), right: parseFloat(getComputedStyle(element).paddingRight),
  }));
  expect(pane.left).toBeLessThanOrEqual(8);
  expect(pane.right).toBeLessThanOrEqual(8);
  if (page.viewportSize()!.width <= 640) expect((await channel.boundingBox())!.height).toBe(44);
  else expect((await channel.boundingBox())!.height).toBeLessThanOrEqual(36);
  await page.screenshot({path: testInfo.outputPath("compact-channels.png")});
  if (await page.evaluate(() => matchMedia("(hover: none)").matches)) {
    // CH-2 / TD-2: the unread open row on touch shows the one ⋯ (the row's only control besides the channel link).
    await expect(edit).toBeVisible();
  }
  await edit.press("Enter");
  const menu = page.locator("[role=menu][data-open]");
  await expect(menu).toBeVisible();
  await expect(menu.getByRole("menuitem", {name: "Edit channel", exact: true})).toBeVisible();
  await expect(menu.getByRole("menuitem", {name: "Mark all as read", exact: true})).toBeVisible();
  await page.keyboard.press("Escape");
  await expect(menu).toHaveCount(0);
  await expect(channel).toBeFocused();
  await edit.focus();
  await edit.press("Enter");
  await menu.getByRole("menuitem", {name: "Edit channel", exact: true}).click();
  await expect(page.getByRole("dialog", {name: "# global", exact: true})).toBeVisible();
});

test("an empty channel keeps its hint without a surrounding box", async ({page}, testInfo) => {
  await drawer(page);
  await page.locator(".channel-button").filter({hasText: "# webui"}).click();
  const hint = page.getByText("No messages in this channel yet.", {exact: true});
  await expect(hint).toBeVisible();
  const style = await page.locator(".conversation-empty").evaluate(element => ({border: getComputedStyle(element).borderTopStyle, background: getComputedStyle(element).backgroundColor}));
  expect(style.border).toBe("none");
  expect(style.background).toBe("rgba(0, 0, 0, 0)");
  if (page.viewportSize()!.width < 600) await expect.poll(() => page.locator("#channel-panel").evaluate(element => element.getBoundingClientRect().right)).toBeLessThanOrEqual(0);
  await page.screenshot({path: testInfo.outputPath("empty-channel.png")});
});

test("a long channel label ends before the row\'s ⋯ and unread badge (⋯ shown left of the badge)", async ({page, request}, testInfo) => {
  if (testInfo.project.name === "phone") {
    // Keep the unread geometry fixture stable while opening the channel for its touch Actions button.
    await openRoomSettings(page);
    const settings = page.getByRole("dialog", {name: "Settings", exact: true});
    await setChoiceByHit(settings.getByRole("checkbox", {name: "Mark messages as read on scroll", exact: true}), false);
    await settings.getByRole("button", {name: "Close", exact: true}).click();
  }
  const name = "VeryLongChannelName".repeat(8).slice(0, 128);
  const snapshot = await (await request.get(`${mock}/test/snapshot`)).json();
  const message = {id: "msg_long_channel", accepted_sequence: snapshot.through_sequence + 1,
    sender_member_id: "mem_codex", recipient_member_ids: ["human_self"], channel_id: "chn_webui", priority: "normal",
    content: {format: "text/plain", text: "Unread in a channel with a long name"}, created_at: "2026-10-13T12:00:00Z", read_state: [p5Receipt("human_self")]};
  await request.post(`${mock}/test/mailbox`, {data: {history: [message], inbox: {messages: [message], has_more: false,
    next_after_sequence: message.accepted_sequence, unseen_total: 1, unseen_urgent: 0}}});
  await request.post(`${mock}/test/snapshot`, {data: {...snapshot, through_sequence: message.accepted_sequence,
    channels: snapshot.channels.map((channel: {id: string}) => channel.id === "chn_webui" ? {...channel, name} : channel)}});
  await page.reload();
  await expectPageConnected(page);
  await drawer(page);
  const channel = page.locator(".channel-button").filter({hasText: name});
  const row = channel.locator("..");
  const badge = row.locator(`button.channel-unread-action[aria-label="Jump to first unread in # ${name}: 1 unread messages"]`);
  await expect(badge).toHaveText("1");
  await expect(row.locator("button button")).toHaveCount(0);
  expect(await badge.evaluate(element => element.parentElement?.closest("button"))).toBeNull();
  // TD-2: the row's ⋯ takes the badge's place on hover or focus; on touch only the open channel's row shows it, so the long row is opened first.
  const touch = await page.evaluate(() => matchMedia("(hover: none)").matches);
  const edit = row.getByRole("button", {name: `Actions for # ${name}`, exact: true});
  await expect(page.getByRole("button", {name: `Edit # ${name}`, exact: true})).toHaveCount(0);
  if (touch) {
    expect(testInfo.project.name).toBe("phone");
    await channel.click();
    await drawer(page);
    await expect(edit).toBeVisible();
  } else await channel.hover();
  expect(await edit.evaluate(element => getComputedStyle(element).opacity)).toBe("1");
  const label = channel.locator(".channel-label .ui-truncated-head");
  const labelBox = (await label.boundingBox())!, editBox = (await edit.boundingBox())!;
  const style = await channel.evaluate(element => ({paddingRight: getComputedStyle(element).paddingRight}));
  expect(await label.evaluate(element => element.scrollWidth > element.clientWidth)).toBe(true);
  expect(await label.evaluate(element => getComputedStyle(element).textOverflow)).toBe("ellipsis");
  expect(labelBox.x + labelBox.width).toBeLessThan(editBox.x);
  // TD-2: the badge stays at the right padding and the ⋯ sits 4 px left of it; the label ends before both and never pushes past them.
  const badgeBox = (await badge.boundingBox())!;
  expect(labelBox.x + labelBox.width).toBeLessThan(badgeBox.x);
  expect(Math.abs(badgeBox.x - (editBox.x + editBox.width) - 4)).toBeLessThanOrEqual(1);
  await testInfo.attach("pencil-geometry.json", {body: JSON.stringify({labelBox, badgeBox, editBox, ...style}), contentType: "application/json"});
  await page.screenshot({path: testInfo.outputPath("long-channel-badge.png")});
});

for (const colorScheme of ["light", "dark"] as const) {
  test(`the disconnect warning is a warning Alert in the page flow, above the messages, accessible in ${colorScheme}`, async ({page, request}, testInfo) => {
    await page.emulateMedia({colorScheme});
    await request.post(`${mock}/test/core-down`);
    const notice = page.locator(".ui-notice-stack .ui-alert");
    await expect(notice).toContainText("Lost the live connection. Reconnecting…", {timeout: 15000});
    await expect(notice).toHaveAttribute("data-tone", "warning");
    await expect(notice).toHaveAttribute("role", "alert");
    const colors = await notice.evaluate(element => ({background: getComputedStyle(element).backgroundColor, position: getComputedStyle(element).position,
      warning: getComputedStyle(document.documentElement).getPropertyValue("--notice-warning-bg").trim()}));
    expect(["static", "relative"], "in the flow: never absolute, fixed or sticky").toContain(colors.position);
    expect(colors.background).not.toBe("rgba(0, 0, 0, 0)");
    // In the flow: the notice ends above the messages and above the composer, and covers neither.
    const box = (await notice.boundingBox())!;
    expect((await page.locator("#message-scroller").boundingBox())!.y).toBeGreaterThanOrEqual(box.y + box.height - 1);
    expect(box.y + box.height).toBeLessThanOrEqual((await page.locator(".composer").boundingBox())!.y);
    expect(box.x).toBeGreaterThanOrEqual(0);
    expect(box.x + box.width).toBeLessThanOrEqual(page.viewportSize()!.width);
    expect((await new AxeBuilder({page}).options({resultTypes: ["violations"]}).withTags(["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa"]).analyze()).violations).toEqual([]);
    await page.screenshot({path: testInfo.outputPath("disconnect-warning.png")});
  });
}

test("on touch only the current channel shows the ⋯; the other rows reach Edit through the row menu by a long press or right-click (P14)", async ({page, request}, testInfo) => {
  test.skip(testInfo.project.name !== "phone", "touch project only");
  await drawer(page);
  const rows = page.locator(".channels-section .channel-row");
  const count = await rows.count();
  expect(count).toBeGreaterThan(2);
  const current = rows.filter({has: page.locator('[aria-current="page"]')});
  // No pencil on any row (TD-1); the open row shows the one ⋯ (TD-2).
  await expect(rows.getByRole("button", {name: /^Edit # /})).toHaveCount(0);
  await expect(current.getByRole("button", {name: /^Actions for # /})).toBeVisible();
  // While the open channel has unread, its menu offers Mark all as read.
  await current.getByRole("button", {name: /^Actions for # /}).click();
  await expect(page.locator("[role=menu][data-open]").getByRole("menuitem", {name: "Mark all as read", exact: true})).toBeVisible();
  await page.keyboard.press("Escape");
  // With nothing unread in it, the open row keeps its ⋯ and its menu drops Mark all as read.
  const {demoRoom} = await import("./demo-room.mjs");
  const demo = demoRoom();
  const history = demo.history.map((item: {read_state: {seen_at: string | null}[]}) => ({...item, read_state: item.read_state.map(entry => ({...entry, seen_at: "2026-11-01T04:00:00Z"}))}));
  expect((await request.post(`${mock}/test/mailbox`, {data: {history, inbox: {messages: [], has_more: false, next_after_sequence: 200, unseen_total: 0, unseen_urgent: 0}}})).ok()).toBe(true);
  await page.reload(); await expectPageConnected(page); await drawer(page);
  await expect(rows.getByRole("button", {name: /^Edit # /})).toHaveCount(0);
  await current.getByRole("button", {name: /^Actions for # /}).click();
  await expect(page.locator("[role=menu][data-open]").getByRole("menuitem", {name: /^(Edit channel|Channel details)$/})).toBeVisible();
  await expect(page.locator("[role=menu][data-open]").getByRole("menuitem", {name: "Mark all as read", exact: true})).toHaveCount(0);
  await page.keyboard.press("Escape");
  const other = rows.filter({hasNot: page.locator('[aria-current="page"]')}).first();
  await expect(other.getByRole("button", {name: /^Actions for # /})).toBeHidden();
  const box = (await other.boundingBox())!;
  await other.click({button: "right", position: {x: 80, y: box.height / 2}});
  await page.locator("[role=menu][data-open]").getByRole("menuitem", {name: /^(Edit channel|Channel details)$/}).click();
  await expect(page.getByRole("dialog", {name: /^# /})).toBeVisible();
});
