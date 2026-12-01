import {p5Receipt} from "./p5-receipt-fixture";
import {openPaired, expectPageConnected} from "./auth-helpers";
import AxeBuilder from "@axe-core/playwright";
import {expect, test, type Page} from "./csp-test";
import {actionControl, messageAction} from "./message-actions";
import {seedDemoRead, seedLongDemo} from "./readscroll-test-setup";
import {expectWindowCount, firstVisibleArticle} from "./conversation-window";

// Phase 1 of the Web UI polish plan: a fixed-height shell whose regions scroll
// on their own, on the seeded demo room (80 messages, two long ones).
const mock = `http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}`;

async function loadDemo(page: Page) {
  await openPaired(page);
  await expectPageConnected(page);
  await expect(page.locator("#message-scroller li[data-message-id]").first()).toBeVisible();
}

const scroller = (page: Page) => page.locator("#message-scroller");
const scrollMetrics = (page: Page) => scroller(page).evaluate((element) =>
  ({top: element.scrollTop, height: element.scrollHeight, client: element.clientHeight}));
const atBottom = async (page: Page) => { const m = await scrollMetrics(page); return m.height - m.top - m.client <= 48; };

test.beforeEach(async ({request}) => {
  await request.post(`${mock}/test/reset`);
  await request.post(`${mock}/test/seed-demo`);
  await seedDemoRead(request); // nothing unread: these cases open at the latest message
});
test.afterAll(async ({request}) => { await request.post(`${mock}/test/reset`); });

for (const size of [{width: 1440, height: 900}, {width: 850, height: 900}, {width: 833, height: 700}, {width: 390, height: 844}, {width: 320, height: 568}, {width: 640, height: 360}]) {
  test(`the document never scrolls at ${size.width}×${size.height}`, async ({page}) => {
    await page.setViewportSize(size);
    await loadDemo(page);
    const document = await page.evaluate(() => ({height: document.documentElement.scrollHeight, width: document.documentElement.scrollWidth,
      innerHeight: window.innerHeight, innerWidth: window.innerWidth}));
    expect(document.height).toBeLessThanOrEqual(document.innerHeight);
    expect(document.width).toBeLessThanOrEqual(document.innerWidth);
    await expect(page.locator("form.composer")).toBeInViewport();
    await expect(scroller(page)).toBeInViewport();
    // At desktop widths the people panel and its controls stay within the page.
    const roster = page.locator("#roster-panel");
    if (await roster.evaluate((element) => getComputedStyle(element).position !== "fixed")) {
      const box = (await roster.boundingBox())!;
      expect(box.x + box.width).toBeLessThanOrEqual(size.width + 1);
      const control = roster.locator(".member-avatar-button").first();
      await control.scrollIntoViewIfNeeded();
      const controlBox = (await control.boundingBox())!;
      expect(controlBox.x + controlBox.width).toBeLessThanOrEqual(size.width + 1);
    }
  });
}

test("a resize keeps a reader at the latest message there", async ({page}) => {
  await page.setViewportSize({width: 1440, height: 900});
  await loadDemo(page);
  await expect.poll(() => atBottom(page)).toBe(true);
  await page.setViewportSize({width: 1440, height: 500});
  await expect.poll(() => atBottom(page)).toBe(true);
  await page.setViewportSize({width: 1440, height: 900});
  await expect.poll(() => atBottom(page)).toBe(true);
});

test("a resize keeps a scrolled-up reader on the same message", async ({page}) => {
  await page.setViewportSize({width: 1440, height: 900});
  await loadDemo(page);
  const anchor = page.locator("#message-scroller li[data-message-id]").filter({visible: true}).first();
  await anchor.evaluate((element) => element.scrollIntoView({block: "start"}));
  await scroller(page).dispatchEvent("scroll");
  const id = await anchor.getAttribute("data-message-id");
  const offset = async () => (await page.locator(`#message-scroller li[data-message-id="${id}"]`).boundingBox())!.y -
    (await scroller(page).boundingBox())!.y;
  const before = await offset();
  await page.setViewportSize({width: 1440, height: 520});
  await expect.poll(async () => Math.abs(await offset() - before)).toBeLessThan(4);
  expect(await atBottom(page)).toBe(false);
});

test("a reconnect announces a missed arrival once and counts it as new", async ({page, request}) => {
  await loadDemo(page);
  await scroller(page).evaluate((element) => { element.scrollTop = element.scrollHeight / 3; });
  await scroller(page).dispatchEvent("scroll");
  await request.post(`${mock}/test/core-down`);
  await expect(page.locator(".connection")).toHaveAttribute("data-state", "lost");
  await expect(page.getByText("Lost the live connection. Reconnecting…", {exact: true})).toBeVisible();
  await request.post(`${mock}/test/append-message`, {data: {id: "msg_while_down", accepted_sequence: 81, sender_member_id: "mem_codex", channel_id: "chn_global",
    recipient_member_ids: ["human_self"], content: {format: "text/markdown", text: "Sent while the stream was down"}, priority: "normal", reply_to_message_id: null,
    created_at: "2026-10-12T10:32:00Z", read_state: [p5Receipt("human_self")]}});
  await request.post(`${mock}/test/core-up`);
  // ca46296 M-099 / owner (b), P7 R-34: missed arrivals count after reconnect.
  await expect(page.locator("main .visually-hidden[role=status]").filter({hasText: /new message/})).toHaveText("1 new message in # global");
  const arrival = page.getByRole("button", {name: /1 new message/});
  await expect(arrival).toHaveCount(1);
  await arrival.click();
  await expect(page.locator('#message-scroller li[data-message-id="msg_while_down"]')).toBeVisible({timeout: 15_000});
});

test("the conversation opens at the latest message", async ({page}) => {
  await loadDemo(page);
  await expect.poll(() => atBottom(page)).toBe(true);
  await expect(page.locator("#message-scroller li[data-message-id]").last()).toBeInViewport();
});

test("loading older messages keeps the reader's place", async ({page, request}) => {
  // R-7: the latest page is 100, so seed 200 to leave an older page to load.
  await seedLongDemo(request, 200, true);
  await loadDemo(page);
  await scroller(page).evaluate((element) => { element.scrollTop = 0; });
  await scroller(page).dispatchEvent("scroll");
  const firstBefore = page.locator("#message-scroller li[data-message-id]").first();
  const id = await firstBefore.getAttribute("data-message-id");
  // The message itself (not its row, whose day heading may move to an
  // earlier message once older history is loaded) stays where it was.
  const topBefore = (await firstBefore.locator("article").boundingBox())!.y;
  await page.getByRole("button", {name: "Load older messages"}).click();
  await expectWindowCount(page, 200);
  const same = page.locator(`#message-scroller li[data-message-id="${id}"] article`);
  await expect.poll(async () => Math.abs((await same.boundingBox())!.y - topBefore)).toBeLessThan(8);
});

test("a new message while scrolled up neither moves the reader nor takes focus", async ({page, request}) => {
  await loadDemo(page);
  await scroller(page).evaluate((element) => { element.scrollTop = element.scrollHeight / 3; });
  await scroller(page).dispatchEvent("scroll");
  // The reader's place is a visible message staying where it was on screen.
  const anchor = page.locator("#message-scroller li[data-message-id]").filter({visible: true}).first();
  await scroller(page).dispatchEvent("scroll");
  const anchorID = await anchor.getAttribute("data-message-id");
  const anchorTop = (await anchor.boundingBox())!.y;
  await page.getByRole("button", {name: page.viewportSize()!.width <= 640 ? "More" : "Settings", exact: true}).focus();
  await request.post(`${mock}/test/append-message`, {data: {id: "msg_new", accepted_sequence: 81, sender_member_id: "mem_codex", channel_id: "chn_global",
    recipient_member_ids: ["human_self"], content: {format: "text/markdown", text: "A late arrival"}, priority: "normal", reply_to_message_id: null,
    created_at: "2026-10-12T10:30:00Z", read_state: [p5Receipt("human_self")]}});
  const jump = page.getByRole("button", {name: "Jump to latest: 1 new message"});
  await expect(jump).toBeVisible();
  await expect(page.locator("main .visually-hidden[role=status]").filter({hasText: /new message/})).toHaveText("1 new message in # global");
  const kept = page.locator(`#message-scroller li[data-message-id="${anchorID}"]`);
  expect(Math.abs((await kept.boundingBox())!.y - anchorTop)).toBeLessThan(2);
  await expect(page.getByRole("button", {name: page.viewportSize()!.width <= 640 ? "More" : "Settings", exact: true})).toBeFocused();
  await jump.click();
  await expect.poll(() => atBottom(page)).toBe(true);
  await expect(jump).toBeHidden();
});

test("a new message while at the bottom stays in view", async ({page, request}) => {
  await loadDemo(page);
  await expect.poll(() => atBottom(page)).toBe(true);
  await request.post(`${mock}/test/append-message`, {data: {id: "msg_new2", accepted_sequence: 81, sender_member_id: "mem_codex", channel_id: "chn_global",
    recipient_member_ids: ["human_self"], content: {format: "text/markdown", text: "Arrives at the bottom"}, priority: "normal", reply_to_message_id: null,
    created_at: "2026-10-12T10:31:00Z", read_state: [p5Receipt("human_self")]}});
  await expect(page.getByText("Arrives at the bottom")).toBeInViewport();
  await expect(page.getByRole("button", {name: /new message/})).toHaveCount(0);
});

test("skip links reach the messages and the composer", async ({page}) => {
  await loadDemo(page);
  await page.keyboard.press("Tab");
  const skipMessages = page.getByRole("link", {name: "Skip to messages"});
  if (!await skipMessages.evaluate((element) => element === document.activeElement)) {
    expect(await page.evaluate(() => document.activeElement === document.body)).toBe(true);
    await page.keyboard.press("Tab");
  }
  await expect(skipMessages).toBeFocused();
  await page.keyboard.press("Tab");
  await expect(page.getByRole("link", {name: "Skip to composer"})).toBeFocused();
  await page.keyboard.press("Enter");
  await expect(page.locator("#composer-text")).toBeFocused();
});

test("choosing a channel in the phone drawer moves focus to that conversation", async ({page}, testInfo) => {
  test.skip(testInfo.project.name !== "phone", "drawer exists only at phone width");
  await loadDemo(page);
  await page.getByRole("button", {name: "Channels"}).click();
  await page.locator(".channel-button").filter({hasText: "# ops"}).click();
  await expect(page.getByRole("heading", {name: "# ops", exact: true})).toBeFocused();
});

for (const colorScheme of ["light", "dark"] as const) {
  test(`the demo room has no axe violations in the ${colorScheme} theme`, async ({page}) => {
    await page.emulateMedia({colorScheme});
    await loadDemo(page);
    const results = await new AxeBuilder({page}).options({resultTypes: ["violations"]}).withTags(["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa"]).analyze();
    expect(results.violations).toEqual([]);
  });
}

test("after Load older, a live arrival keeps the older message being read, its place and focus", async ({page, request}) => {
  // R-7: the latest page is 100, so seed 200 to leave an older page to load.
  await seedLongDemo(request, 200, true);
  await loadDemo(page);
  await scroller(page).evaluate((element) => { element.scrollTop = 0; });
  await scroller(page).dispatchEvent("scroll");
  await page.getByRole("button", {name: "Load older messages"}).click();
  await expectWindowCount(page, 200);
  const visible = await firstVisibleArticle(page);
  const row = page.locator(`#message-scroller li[data-message-id="${visible.id}"]`);
  await row.evaluate((element) => element.scrollIntoView({block: "center"}));
  await scroller(page).dispatchEvent("scroll");
  const reply = await actionControl(page, row, "Reply");
  await reply.focus();
  const offset = async () => (await row.boundingBox())!.y - (await scroller(page).boundingBox())!.y;
  const before = await offset();
  await request.post(`${mock}/test/append-message`, {data: {id: "msg_after_older", accepted_sequence: 201, sender_member_id: "mem_codex", channel_id: "chn_global",
    recipient_member_ids: ["human_self"], content: {format: "text/markdown", text: "Arrives after Load older"}, priority: "normal", reply_to_message_id: null,
    created_at: "2026-10-12T10:33:00Z", read_state: [p5Receipt("human_self")]}});
  await expect(page.getByRole("button", {name: "Jump to latest: 1 new message"})).toBeVisible();
  await expectWindowCount(page, 201);
  await expect(row).toHaveCount(1);
  expect(Math.abs(await offset() - before)).toBeLessThan(2);
  await expect(reply).toBeFocused();
});
