import {p5Receipt} from "./p5-receipt-fixture";
import {openPaired, expectPageConnected} from "./auth-helpers";
import AxeBuilder from "@axe-core/playwright";
import {expect, test, type Page} from "@playwright/test";
import {actionControl, messageAction} from "./message-actions";

const mock = `http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}`;
const target = "msg_077";
const quote = (page: Page) => page.locator(".composer-reply .reply-quote");
async function load(page: Page) {
  await openPaired(page);
  await expectPageConnected(page);
}
async function reply(page: Page, id = target) {
  const row = page.locator(`[data-message-id="${id}"]`);
  await messageAction(page, row, "Reply");
  await expect(page.getByRole("textbox", {name: "Message", exact: true})).toBeFocused();
}
async function webui(page: Page) {
  if (page.viewportSize()!.width < 600) await page.getByRole("button", {name: "Channels", exact: true}).click();
  await page.locator(".channel-button").filter({hasText: "# webui"}).click();
  await expect(page.locator("#messages-heading")).toHaveText("# webui");
}
test.beforeEach(async ({request}) => {
  await request.post(`${mock}/test/reset`);
  await request.post(`${mock}/test/seed-demo`);
});
test.afterAll(async ({request}) => { await request.post(`${mock}/test/reset`); });

// Decision: exercise the target through the draft, not only posted-message
// quotes. Serves: the owner's raw-ID report. Evidence: those surfaces had
// separate markup. Alternative: reuse posted-reply tests (missed the bug).
// Cost: focused draft, navigation, cancellation and accessibility cases.
test("the composer quotes the sender and text and links to the exact original without losing the draft", async ({page, request}) => {
  await load(page);
  await reply(page);
  await expect(quote(page)).toContainText("Codex 01a0b89d: Status update 77: finished step 77");
  await expect(quote(page)).not.toContainText("msg_");
  const link = quote(page).getByRole("button", {name: /^Replying to Codex/});
  await expect(link).toBeVisible();
  const input = page.getByRole("textbox", {name: "Message", exact: true});
  await input.fill("Keep this draft\nand this line");
  await link.click();
  const original = page.locator(`[data-message-id="${target}"] article`);
  await expect(original).toBeFocused();
  await expect(original).toHaveAttribute("data-highlight", "true");
  await expect(input).toHaveValue("Keep this draft\nand this line");
  await input.press("Control+Enter");
  await expect.poll(async () => (await (await request.get(`${mock}/test/last-message`)).json())?.reply_to_message_id).toBe(target);
  await expect(page.locator(".composer-reply")).toHaveCount(0);
});

test("Cancel reply removes only the target and keeps the draft text", async ({page, request}) => {
  await load(page);
  await reply(page);
  const input = page.getByRole("textbox", {name: "Message", exact: true});
  await input.fill("Send this without a reply target");
  await page.getByRole("button", {name: "Cancel reply", exact: true}).click();
  await expect(page.locator(".composer-reply")).toHaveCount(0);
  await expect(input).toHaveValue("Send this without a reply target");
  await page.getByRole("button", {name: "Send message", exact: true}).click();
  await expect.poll(async () => (await (await request.get(`${mock}/test/last-message`)).json())?.reply_to_message_id).toBeNull();
});

test("the draft quote fetches an unloaded original and returns to its channel without retargeting", async ({page, request}) => {
  await load(page);
  await reply(page);
  const input = page.getByRole("textbox", {name: "Message", exact: true});
  await input.fill("Still a global reply");
  let release!: () => void;
  const gate = new Promise<void>((resolve) => { release = resolve; });
  let intercepted = 0;
  await page.route(url => url.pathname.endsWith(`/api/v1/messages/${target}`), async route => { intercepted++; await gate; await route.continue(); });
  try {
    await webui(page);
    await expect.poll(() => intercepted).toBe(1);
    await expect(quote(page)).toContainText("Loading the original message");
    await expect(page.getByRole("button", {name: "Send message", exact: true})).toBeDisabled();
    release();
    await expect(quote(page)).toContainText("Codex 01a0b89d: Status update 77");
    await quote(page).getByRole("button").click();
    await expect(page.locator("#messages-heading")).toHaveText("# global");
    await expect(page.locator(`[data-message-id="${target}"] article`)).toBeFocused();
    await expect(input).toHaveValue("Still a global reply");
    await input.press("Control+Enter");
    await expect.poll(async () => (await (await request.get(`${mock}/test/last-message`)).json()))
      .toMatchObject({channel_id: "chn_global", reply_to_message_id: target, content: {text: "Still a global reply"}});
  } finally { release(); }
});

test("a posted reply opens an unloaded original in another channel without changing the draft", async ({page, request}) => {
  const room = await (await request.get(`${mock}/test/snapshot`)).json();
  const original = {id: "msg_cross_channel_original", accepted_sequence: room.through_sequence + 1,
    sender_member_id: "mem_codex", channel_id: "chn_ops", recipient_member_ids: ["human_self"], priority: "normal",
    reply_to_message_id: null, content: {format: "text/plain", text: "Original from operations"},
    created_at: "2026-10-13T16:00:00Z", read_state: [{member_id: "human_self", state: "acknowledged"}]};
  await request.post(`${mock}/test/append-message`, {data: original});
  await request.post(`${mock}/test/append-message`, {data: {...original, id: "msg_cross_channel_reply",
    accepted_sequence: room.through_sequence + 2, channel_id: "chn_global", reply_to_message_id: original.id,
    content: {format: "text/plain", text: "Reply posted in global"}}});
  await load(page);
  await expect(page.locator(`[data-message-id="${original.id}"]`)).toHaveCount(0);
  await reply(page);
  const input = page.getByRole("textbox", {name: "Message", exact: true});
  await input.fill("Keep my separate global reply");
  const recipients = await page.locator(".recipient-chips").innerText();
  const link = page.locator('[data-message-id="msg_cross_channel_reply"] .reply-quote').getByRole("button");
  await expect(link).toContainText("Original from operations");
  await link.click();
  await expect(page.locator("#messages-heading")).toHaveText("# ops");
  await expect(page.locator(`[data-message-id="${original.id}"] article`)).toBeFocused();
  await expect(page.locator(`[data-message-id="${original.id}"] article`)).toHaveAttribute("data-highlight", "true");
  await expect(input).toHaveValue("Keep my separate global reply");
  await expect(quote(page)).toContainText("Status update 77");
  await expect(page.locator(".recipient-chips")).toHaveText(recipients);
  await expect(page.getByRole("button", {name: "Send message", exact: true})).toBeDisabled();
});

test("a missing original has an honest non-link placeholder and can be cancelled", async ({page}) => {
  await load(page);
  await reply(page);
  await page.getByRole("textbox", {name: "Message", exact: true}).fill("Keep this even if the original is gone");
  let intercepted = 0;
  await page.route(url => url.pathname.endsWith(`/api/v1/messages/${target}`), route => {intercepted++;return route.fulfill({status: 404, contentType: "application/json", body: JSON.stringify({error: {code: "not_found"}})});});
  await webui(page);
  await expect.poll(() => intercepted).toBe(1);
  await expect(quote(page)).toContainText("The original message isn't available.");
  await expect(quote(page).getByRole("button")).toHaveCount(0);
  await expect(quote(page)).not.toContainText("msg_");
  await page.getByRole("button", {name: "Cancel reply", exact: true}).click();
  await expect(page.getByRole("textbox", {name: "Message", exact: true})).toHaveValue("Keep this even if the original is gone");
});

test("a long unbroken reply excerpt stays within the composer and leaves Cancel reachable", async ({page, request}) => {
  const room = await (await request.get(`${mock}/test/snapshot`)).json();
  await request.post(`${mock}/test/append-message`, {data: {id: "msg_long_draft_quote", accepted_sequence: room.through_sequence + 1,
    sender_member_id: "mem_codex", channel_id: "chn_global", recipient_member_ids: ["human_self"], priority: "normal", reply_to_message_id: null,
    content: {format: "text/plain", text: "Unbroken".repeat(100)}, created_at: "2026-10-13T16:00:00Z", read_state: [p5Receipt("human_self")]}});
  await load(page);
  await reply(page, "msg_long_draft_quote");
  const box = (await quote(page).boundingBox())!;
  expect(box.x).toBeGreaterThanOrEqual(0);
  expect(box.x + box.width).toBeLessThanOrEqual(page.viewportSize()!.width);
  expect(await page.locator(".composer").evaluate((element) => element.scrollWidth - element.clientWidth)).toBeLessThanOrEqual(1);
  await page.getByRole("button", {name: "Cancel reply", exact: true}).click();
  await expect(page.locator(".composer-reply")).toHaveCount(0);
});

for (const colorScheme of ["light", "dark"] as const) {
  test(`the composer reply quote has no axe violations in ${colorScheme}`, async ({page}) => {
    await page.emulateMedia({colorScheme});
    await load(page);
    await reply(page);
    expect((await new AxeBuilder({page}).withTags(["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa"]).options({resultTypes: ["violations"]}).analyze()).violations).toEqual([]);
  });
}
