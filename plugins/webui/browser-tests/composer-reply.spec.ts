import {expectComposerText} from "./composer-editor-helpers";
import {replyReceipt} from "./receipt-fixture";
import {openPaired, expectPageConnected} from "./auth-helpers";
import AxeBuilder from "./axe";
import {expect, test, type Page} from "./csp-test";
import {actionControl, messageAction} from "./message-actions";
import {reachMessage} from "./conversation-window";
import {batchReadsMessage} from "./message-batch-route";

const mock = `http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}`;
const target = "msg_077";
const quote = (page: Page) => page.locator(".composer-reply .reply-quote");
async function load(page: Page) {
  await openPaired(page);
  await expectPageConnected(page);
}
async function reply(page: Page, id = target) {
  const row = await reachMessage(page, id);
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
// Cost: focused draft, navigation, cancellation and accessibility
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
  await expectComposerText(input, "Keep this draft\nand this line");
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
  await expectComposerText(input, "Send this without a reply target");
  await page.getByRole("button", {name: "Send message", exact: true}).click();
  await expect.poll(async () => (await (await request.get(`${mock}/test/last-message`)).json())?.reply_to_message_id).toBeNull();
});

// a reply draft belongs to its own channel. Another channel shows
// its own composer; coming back restores the quote, text and recipients.
const draftKey = (channel: string) => `teamup.webui.v1:["prj_browser_test","/test-launch/","draft","human_self","${channel}"]`;
async function seedDraft(page: Page, channel: string, value: object) {
  await page.addInitScript(([key, raw]) => { if (!localStorage.getItem(key)) localStorage.setItem(key, raw); }, [draftKey(channel), JSON.stringify(value)] as [string, string]);
}

test("the draft quote stays with its channel and returns with its text and a working send", async ({page, request}) => {
  await load(page);
  await reply(page);
  const input = page.getByRole("textbox", {name: "Message", exact: true});
  await input.fill("Still a global reply");
  await webui(page);
  await expect(quote(page)).toHaveCount(0);
  await expectComposerText(input, "");
  if (page.viewportSize()!.width < 600) await page.getByRole("button", {name: "Channels", exact: true}).click();
  await page.locator(".channel-button").filter({hasText: "# global"}).click();
  await expect(page.locator("#messages-heading")).toHaveText("# global");
  await expect(quote(page)).toContainText("Codex 01a0b89d: Status update 77");
  await quote(page).getByRole("button").click();
  await expect(page.locator(`[data-message-id="${target}"] article`)).toBeFocused();
  await expectComposerText(input, "Still a global reply");
  await input.press("Control+Enter");
  await expect.poll(async () => (await (await request.get(`${mock}/test/last-message`)).json()))
    .toMatchObject({channel_id: "chn_global", reply_to_message_id: target, content: {text: "Still a global reply"}});
});

test("a posted reply opens an unloaded original in another channel; the global draft is kept and returns", async ({page, request}) => {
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
  // # ops has its own (empty) draft; the global one is kept for its channel.
  await expectComposerText(input, "");
  await expect(quote(page)).toHaveCount(0);
  if (page.viewportSize()!.width < 600) await page.getByRole("button", {name: "Channels", exact: true}).click();
  await page.locator(".channel-button").filter({hasText: "# global"}).click();
  await expectComposerText(input, "Keep my separate global reply");
  await expect(quote(page)).toContainText("Status update 77");
  await expect(page.locator(".recipient-chips")).toHaveText(recipients);
  await expect(page.getByRole("button", {name: "Send message", exact: true})).toBeEnabled();
});

test("a stored reply whose original is gone shows an honest non-link placeholder and can be cancelled", async ({page}) => {
  const gone = "msg_gone_original";
  await seedDraft(page, "chn_global", {v: 1, text: "Keep this even if the original is gone", mentions: [], recipients: ["mem_codex"], everyone: false,
    priority: "normal", reply_to: gone, files: [], sending: false});
  let intercepted = 0;
  await page.route(url => batchReadsMessage(url, gone), route => {intercepted++;return route.fulfill({status: 200, json: {messages: [], missing_message_ids: [gone]}});});
  await load(page);
  await expect.poll(() => intercepted).toBe(1);
  await expect(quote(page)).toContainText("The original message isn't available.");
  await expect(quote(page).getByRole("button")).toHaveCount(0);
  await expect(quote(page)).not.toContainText("msg_");
  await page.getByRole("button", {name: "Cancel reply", exact: true}).click();
  await expectComposerText(page.getByRole("textbox", {name: "Message", exact: true}), "Keep this even if the original is gone");
});

test("a long unbroken reply excerpt stays within the composer and leaves Cancel reachable", async ({page, request}) => {
  const room = await (await request.get(`${mock}/test/snapshot`)).json();
  await request.post(`${mock}/test/append-message`, {data: {id: "msg_long_draft_quote", accepted_sequence: room.through_sequence + 1,
    sender_member_id: "mem_codex", channel_id: "chn_global", recipient_member_ids: ["human_self"], priority: "normal", reply_to_message_id: null,
    content: {format: "text/plain", text: "Unbroken".repeat(100)}, created_at: "2026-10-13T16:00:00Z", read_state: [replyReceipt("human_self")]}});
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
    // Scan the settled composer after the Message actions sheet and its exit guards unmount.
    const actionsSheet = page.locator('[data-slot="sheet-portal"]').filter({
      has: page.locator('[data-slot="sheet-title"]').filter({hasText: /^Message actions$/}),
    });
    await expect(actionsSheet).toHaveCount(0);
    expect((await new AxeBuilder({page}).options({resultTypes: ["violations"]}).withTags(["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa"]).analyze()).violations).toEqual([]);
  });
}
