import {openPaired} from "./auth-helpers";
import AxeBuilder from "@axe-core/playwright";
import {expect, test, type Page} from "@playwright/test";

const mock = "http://127.0.0.1:4179";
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
  await expect(page.getByRole("status").filter({hasText: "Connected"})).toBeVisible();
});
test.afterAll(async ({request}) => { await request.post(`${mock}/test/reset`); });

// Decision: compact visual rows without removing addressing or details.
// Serves: the owner's channel-pane spacing report. Evidence: descriptions
// formerly took a second line and pencils duplicated row padding. Alternative:
// hiding controls entirely loses keyboard/touch access. Cost: tooltip checks
// and a >=24px target pin in both viewport projects.
test("channel rows are compact with description tooltips and smaller reachable edit controls", async ({page}, testInfo) => {
  await drawer(page);
  const channel = page.locator(".channel-button").filter({hasText: "# global"});
  const row = channel.locator("..");
  const badge = row.getByRole("button", {name: /^Jump to first unread in # global: \d+ unread messages$/});
  await expect(channel.locator("small")).toHaveCount(0);
  await expect(channel).toHaveAttribute("data-tooltip", "Room-wide coordination");
  await expect(channel).toHaveAccessibleDescription("Room-wide coordination");
  await expect(badge).toBeVisible();
  await expect(row.locator("button button")).toHaveCount(0);
  expect(await badge.evaluate(element => element.parentElement?.closest("button"))).toBeNull();
  const badgeSize = (await badge.boundingBox())!;
  expect(badgeSize.width).toBeGreaterThanOrEqual(24);
  expect(badgeSize.height).toBeGreaterThanOrEqual(24);
  await channel.hover();
  await expect(page.locator(".tooltip-layer")).toHaveText("Room-wide coordination");
  const edit = page.getByRole("button", {name: "Edit # global", exact: true});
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
  expect(size.width).toBeGreaterThanOrEqual(24);
  expect(size.width).toBeLessThanOrEqual(28);
  expect(size.height).toBeGreaterThanOrEqual(24);
  expect(size.height).toBeLessThanOrEqual(28);
  const pane = await page.locator("#channel-panel").evaluate(element => ({
    left: parseFloat(getComputedStyle(element).paddingLeft), right: parseFloat(getComputedStyle(element).paddingRight),
  }));
  expect(pane.left).toBeLessThanOrEqual(8);
  expect(pane.right).toBeLessThanOrEqual(8);
  expect((await channel.boundingBox())!.height).toBeLessThanOrEqual(36);
  await page.screenshot({path: testInfo.outputPath("compact-channels.png")});
  await edit.press("Enter");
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

test("a long channel label and unread badge stay left of the pencil on touch", async ({page, request}, testInfo) => {
  const name = "VeryLongChannelName".repeat(8).slice(0, 128);
  const snapshot = await (await request.get(`${mock}/test/snapshot`)).json();
  const message = {id: "msg_long_channel", accepted_sequence: snapshot.through_sequence + 1,
    sender_member_id: "mem_codex", recipient_member_ids: ["human_self"], channel_id: "chn_webui", priority: "normal",
    content: {format: "text/plain", text: "Unread in a channel with a long name"}, created_at: "2026-10-13T12:00:00Z", read_state: [{member_id: "human_self", state: "unread"}]};
  await request.post(`${mock}/test/mailbox`, {data: {history: [message], inbox: {messages: [message], notices: [], has_more: false,
    next_after_sequence: message.accepted_sequence, unread_total: 1, unread_priority: 0, unread_notices: 0}}});
  await request.post(`${mock}/test/snapshot`, {data: {...snapshot, through_sequence: message.accepted_sequence,
    channels: snapshot.channels.map((channel: {id: string}) => channel.id === "chn_webui" ? {...channel, name} : channel)}});
  await page.reload();
  await expect(page.getByRole("status").filter({hasText: "Connected"})).toBeVisible();
  await drawer(page);
  const channel = page.locator(".channel-button").filter({hasText: name});
  const row = channel.locator("..");
  const badge = row.getByRole("button", {name: `Jump to first unread in # ${name}: 1 unread messages`, exact: true});
  await expect(badge).toHaveText("1");
  await expect(row.locator("button button")).toHaveCount(0);
  expect(await badge.evaluate(element => element.parentElement?.closest("button"))).toBeNull();
  const edit = page.getByRole("button", {name: `Edit # ${name}`, exact: true});
  if (testInfo.project.name === "phone") {
    expect(await page.evaluate(() => matchMedia("(hover: none)").matches)).toBe(true);
    expect(await edit.evaluate(element => getComputedStyle(element).opacity)).toBe("1");
  } else await channel.hover();
  const label = channel.locator(".channel-label");
  const labelBox = (await label.boundingBox())!, badgeBox = (await badge.boundingBox())!, editBox = (await edit.boundingBox())!;
  const style = await channel.evaluate(element => ({paddingRight: getComputedStyle(element).paddingRight}));
  expect(await label.evaluate(element => element.scrollWidth > element.clientWidth)).toBe(true);
  expect(await label.evaluate(element => getComputedStyle(element).textOverflow)).toBe("ellipsis");
  expect(labelBox.x + labelBox.width).toBeLessThan(badgeBox.x);
  expect(badgeBox.x + badgeBox.width).toBeLessThan(editBox.x);
  await testInfo.attach("pencil-geometry.json", {body: JSON.stringify({labelBox, badgeBox, editBox, ...style}), contentType: "application/json"});
  await page.screenshot({path: testInfo.outputPath("long-channel-badge.png")});
});

for (const colorScheme of ["light", "dark"] as const) {
  test(`the disconnect warning is strong, floating and accessible in ${colorScheme}`, async ({page, request}, testInfo) => {
    await page.emulateMedia({colorScheme});
    const before = (await page.locator("#message-scroller").boundingBox())!.y;
    await request.post(`${mock}/test/core-down`);
    const notice = page.locator(".floating-notice");
    await expect(notice).toContainText("Disconnected", {timeout: 15000});
    const colors = await notice.evaluate(element => ({background: getComputedStyle(element).backgroundColor, color: getComputedStyle(element).color, position: getComputedStyle(element).position}));
    expect(colors.background).toBe(colorScheme === "light" ? "rgb(255, 232, 163)" : "rgb(97, 68, 12)");
    expect(colors.position).toBe("absolute");
    expect((await page.locator("#message-scroller").boundingBox())!.y).toBe(before);
    const box = (await notice.boundingBox())!;
    expect(box.x).toBeGreaterThanOrEqual(0);
    expect(box.x + box.width).toBeLessThanOrEqual(page.viewportSize()!.width);
    expect((await new AxeBuilder({page}).withTags(["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa"]).analyze()).violations).toEqual([]);
    await page.screenshot({path: testInfo.outputPath("disconnect-warning.png")});
  });
}
