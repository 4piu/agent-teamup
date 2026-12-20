import {expectComposerText} from "./composer-editor-helpers";
import {readToLatest} from "./readscroll-test-setup";
const messagesURL = (url: URL) => url.pathname.endsWith("/api/v1/messages");
import {openPaired, expectPageConnected} from "./auth-helpers";
import AxeBuilder from "./axe";
import {expect, test, type Page, type APIRequestContext} from "./csp-test";
import {chooseRecipient,clearDefaultRecipients} from "./composer-helpers";
import {expectWindowCount, reachMessage, windowCount} from "./conversation-window";
import {replyReceipt} from "./receipt-fixture";

const mock = `http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}`;
function message(index: number, patch: Record<string, unknown> = {}) {
  const recipients = (patch.recipient_member_ids as string[] | undefined) ?? ["human_self"];
  return {id: `msg_for_${index}`, accepted_sequence: 100 + index, sender_member_id: "mem_codex",
    channel_id: index % 2 ? "chn_ops" : "chn_global", recipient_member_ids: recipients,
    content: {format: "text/plain", text: `For-you item ${index} <script>not markup</script>`}, priority: index % 3 ? "normal" : "urgent",
    reply_to_message_id: null, created_at: "2026-10-13T20:00:00Z", read_state: recipients.map(memberID => replyReceipt(memberID)), ...patch};
}
const history = () => [
  message(0, {sender_member_id: "human_self", recipient_member_ids: ["mem_codex"]}),
  message(1),
  message(2, {recipient_member_ids: ["mem_claude"], reply_to_message_id: "msg_for_0"}),
  message(3, {recipient_member_ids: ["mem_claude"]}),
  message(4, {recipient_member_ids: ["mem_claude"], reply_to_message_id: "msg_for_2"}),
  ...Array.from({length: 55}, (_, i) => message(i + 5))
];
const rows = (page: Page) => page.locator("[data-for-you-id]");
async function load(page: Page) {
  await openPaired(page);
  await expectPageConnected(page);
}
async function forYou(page: Page) {
  if (page.viewportSize()!.width < 600) await page.getByRole("button", {name: "Channels", exact: true}).click();
  await page.getByRole("button", {name: "For you", exact: true}).click();
  await expect(page.locator("#messages-heading")).toHaveText("For you");
  await expect(page.getByRole("region", {name: "Messages for you"})).not.toHaveAttribute("aria-busy", "true");
}
async function seed(request: APIRequestContext) {
  await request.post(`${mock}/test/mailbox`, {data: {history: history(), inbox: {messages: [], has_more: false,
    next_after_sequence: 0, unseen_total: 0, unseen_urgent: 0}}});
  const room = await (await request.get(`${mock}/test/snapshot`)).json();
  room.through_sequence = 200;
  await request.post(`${mock}/test/snapshot`, {data: room});
}
test.beforeEach(async ({request}) => {
  await request.post(`${mock}/test/reset`);
  await request.post(`${mock}/test/seed-demo`);
  await seed(request);
});
test.afterAll(async ({request}) => { await request.post(`${mock}/test/reset`); });

test("For you is a distinct navigation view, globally newest first with complete deduplicated pages", async ({page}) => {
  await load(page);
  await forYou(page);
  await expect(page.getByRole("textbox", {name: "Message", exact: true})).toHaveCount(0);
  await expect(rows(page)).toHaveCount(20);
  await expect(rows(page).first()).toHaveAttribute("data-for-you-id", "msg_for_59");
  await page.getByRole("button", {name: "Load older messages for you", exact: true}).click();
  await expect(rows(page)).toHaveCount(40);
  await page.getByRole("button", {name: "Load older messages for you", exact: true}).click();
  await expect(rows(page)).toHaveCount(58);
  const expected = history().filter((item) => !["msg_for_3", "msg_for_4"].includes(item.id)).reverse().map((item) => item.id);
  expect(await rows(page).evaluateAll((items) => items.map((item) => item.getAttribute("data-for-you-id")))).toEqual(expected);
  await expect(page.getByRole("button", {name: "Load older messages for you", exact: true})).toHaveCount(0);
  await expect(rows(page).locator("script")).toHaveCount(0);
  await expect(rows(page).first()).toContainText("<script>not markup</script>");
});

test("opening an item jumps to its channel and exact message while preserving a separate draft", async ({page}) => {
  await load(page);
  await clearDefaultRecipients(page);
  await chooseRecipient(page, "mem_codex");
  const input = page.getByRole("textbox", {name: "Message", exact: true});
  await input.fill("Keep my global draft");
  const recipients = await page.locator(".recipient-chips").innerText();
  await forYou(page);
  await page.locator('[data-for-you-id="msg_for_59"] button').click();
  await expect(page.locator("#messages-heading")).toHaveText("# ops");
  await expect(page.locator('[data-message-id="msg_for_59"] article')).toBeFocused();
  await expect(page.locator('[data-message-id="msg_for_59"] article')).toHaveAttribute("data-highlight", "true");
  await expectComposerText(input, "");
  await expect(page.getByRole("button", {name: "Send message", exact: true})).toBeDisabled();
  const channels = page.getByRole("button", {name: "Channels", exact: true});
  if (await channels.isVisible() && await channels.getAttribute("aria-expanded") !== "true") await channels.click();
  await page.locator(".channel-button").filter({hasText: "# global"}).click();
  await expectComposerText(input, "Keep my global draft");
  await expect(page.locator(".recipient-chips")).toHaveText(recipients);
});

test("live refresh preserves loaded older pages and previews never mark hidden channel entries Seen", async ({page, request}) => {
  await load(page);
  await forYou(page);
  await page.getByRole("button", {name: "Load older messages for you", exact: true}).click();
  await expect(rows(page)).toHaveCount(40);
  await request.post(`${mock}/test/append-message`, {data: message(201, {accepted_sequence: 201, channel_id: "chn_global", read_state: [replyReceipt("human_self", null)]})});
  await expect(rows(page).first()).toHaveAttribute("data-for-you-id", "msg_for_201");
  await expect(rows(page)).toHaveCount(41);
  await expect(rows(page).last()).toHaveAttribute("data-for-you-id", "msg_for_20");
  const calls = await (await request.get(`${mock}/test/mailbox-calls`)).json();
  expect(calls.some((call: {ids?: string[]}) => call.ids?.includes("msg_for_201"))).toBe(false);
  await page.locator('[data-for-you-id="msg_for_201"] button').click();
  await expect(page.locator("#messages-heading")).toHaveText("# global");
  await reachMessage(page, "msg_for_201");
  const before = await windowCount(page);
  // the opened message is Seen once the person scrolls past it, so the channel gets later messages to read on through.
  for (let n = 202; n < 232; n++) await request.post(`${mock}/test/append-message`, {data: message(n, {accepted_sequence: n, channel_id: "chn_global", recipient_member_ids: [], read_state: []})});
  await expectWindowCount(page, before + 30);
  await readToLatest(page);
  await expect(page.locator('[data-message-id="msg_for_231"]')).toBeInViewport();
  await expect.poll(async () => (await (await request.get(`${mock}/test/mailbox-calls`)).json()).some((call: {ids?: string[]}) => call.ids?.includes("msg_for_201")), {timeout: 5000}).toBe(true);
});

test("a stale older page cannot replace a fresh live result", async ({page, request}) => {
  await load(page);
  await forYou(page);
  let release!: () => void;
  const gate = new Promise<void>((resolve) => { release = resolve; });
  let captured!: () => void;
  const sent = new Promise<void>((resolve) => { captured = resolve; });
  await page.route(messagesURL, async (route) => {
    const url = new URL(route.request().url());
    if (url.searchParams.has("involving_member_id") && url.searchParams.get("at_or_before_sequence") === "139") {
      const response = await route.fetch(); captured(); await gate; await route.fulfill({response});
    } else await route.continue();
  });
  try {
    await page.getByRole("button", {name: "Load older messages for you", exact: true}).click();
    await sent;
    await request.post(`${mock}/test/append-message`, {data: message(201, {accepted_sequence: 201})});
    await expect(rows(page).first()).toHaveAttribute("data-for-you-id", "msg_for_201");
    release();
    await expect(rows(page)).toHaveCount(21);
    await expect(rows(page).last()).toHaveAttribute("data-for-you-id", "msg_for_40");
  } finally { release(); }
});

test("a removed target reports failure and leaves the list", async ({page, request}) => {
  await load(page);
  await forYou(page);
  const target = page.locator('[data-for-you-id="msg_for_59"] button');
  await request.post(`${mock}/test/mailbox`, {data: {history: history().filter((item) => item.id !== "msg_for_59"),
    inbox: {messages: [], has_more: false, next_after_sequence: 0, unseen_total: 0, unseen_urgent: 0}}});
  await target.click();
  await expect(page.getByRole("alert").filter({hasText: "This message isn't available."})).toBeVisible();
  await expect(page.locator('[data-for-you-id="msg_for_59"]')).toHaveCount(0);
  await expect(page.locator("#messages-heading")).toHaveText("For you");
});

test("a delayed open cannot undo a newer For-you navigation", async ({page}) => {
  await load(page);
  await forYou(page);
  let release!: () => void;
  const gate = new Promise<void>((resolve) => { release = resolve; });
  let captured!: () => void;
  const sent = new Promise<void>((resolve) => { captured = resolve; });
  await page.route(messagesURL, async (route) => {
    if (new URL(route.request().url()).searchParams.get("channel_id") === "chn_ops") {
      const response = await route.fetch(); captured(); await gate; await route.fulfill({response});
    } else await route.continue();
  });
  try {
    await page.locator('[data-for-you-id="msg_for_59"] button').click();
    await sent;
    await forYou(page);
    const completed = page.waitForResponse((response) => new URL(response.url()).searchParams.get("channel_id") === "chn_ops");
    release();
    // Wait for the delayed channel page to finish before asserting which
    // view owns the result, not just the state from before the response.
    await (await completed).finished();
    await page.evaluate(() => new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(resolve))));
    await expect(page.locator("#messages-heading")).toHaveText("For you");
    await expect(page.getByRole("alert")).toHaveCount(0);
    await expect(page.getByRole("textbox", {name: "Message", exact: true})).toHaveCount(0);
  } finally { release(); }
});

test("an empty view is explicit, and a failed read can be retried", async ({page, request}) => {
  await request.post(`${mock}/test/mailbox`, {data: {history: [message(3, {recipient_member_ids: ["mem_claude"]})],
    inbox: {messages: [], has_more: false, next_after_sequence: 0, unseen_total: 0, unseen_urgent: 0}}});
  await load(page);
  let fail = true, intercepted = 0;
  await page.route(messagesURL, async (route) => {
    if (fail && new URL(route.request().url()).searchParams.has("involving_member_id")) {
      fail = false; intercepted++;
      await route.fulfill({status: 503, contentType: "application/json", body: JSON.stringify({error: {code: "unavailable"}})});
    } else await route.continue();
  });
  await forYou(page);
  await expect.poll(() => intercepted).toBe(1);
  await expect(page.getByRole("alert")).toContainText("Something went wrong. Try again.");
  await expect(page.getByRole("alert")).not.toContainText("503");
  await page.getByRole("button", {name: "Retry", exact: true}).click();
  await expect(page.getByRole("region", {name: "Messages for you"})).toContainText("No messages for you yet.");
  await expect(rows(page)).toHaveCount(0);
});

test("a reconnect refreshes the view without switching channels or acknowledging previews", async ({page, request}) => {
  await load(page);
  await forYou(page);
  await request.post(`${mock}/test/core-down`);
  await expect(page.locator(".connection")).toHaveAttribute("data-state", "lost");
  await request.post(`${mock}/test/append-message`, {data: message(201, {accepted_sequence: 201})});
  await request.post(`${mock}/test/core-up`);
  await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
  await expect(page.locator("#messages-heading")).toHaveText("For you");
  await expect(rows(page).first()).toHaveAttribute("data-for-you-id", "msg_for_201");
  const calls = await (await request.get(`${mock}/test/mailbox-calls`)).json();
  expect(calls.some((call: {ids?: string[]}) => call.ids?.includes("msg_for_201"))).toBe(false);
});

for (const colorScheme of ["light", "dark"] as const) {
  test(`For you fits and supports keyboard navigation in ${colorScheme}`, async ({page}, testInfo) => {
    await page.emulateMedia({colorScheme});
    await load(page);
    await forYou(page);
    await expect(page.locator("#messages-heading")).toBeFocused();
    expect(await page.locator(".for-you").evaluate((element) => element.scrollWidth - element.clientWidth)).toBeLessThanOrEqual(1);
    expect((await new AxeBuilder({page}).options({resultTypes: ["violations"]}).withTags(["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa"]).analyze()).violations).toEqual([]);

    const first = rows(page).first().getByRole("button");
    await first.focus();
    await page.keyboard.press("Enter");
    await expect(page.locator('[data-message-id="msg_for_59"] article')).toBeFocused();
  });
}
