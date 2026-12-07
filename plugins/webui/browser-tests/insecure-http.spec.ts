import {expect, test, type APIRequestContext, type Page} from "./csp-test";
import {messageAction} from "./message-actions";

const port = process.env.TEAMUP_MOCK_PORT ?? "4179";
const control = `http://127.0.0.1:${port}`;
const pageOrigin = `http://${process.env.TEAMUP_MOCK_HOST ?? "insecure-http.test"}:${port}`;
const targetID = "msg_INSECURE_HTTP_insecure";
const targetText = "Copy this exact insecure-page message.";
const uuidV4 = /^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/;

const targetMessage = {
  id: targetID, accepted_sequence: 1, sender_member_id: "human_peer", channel_id: "chn_global", recipient_member_ids: ["human_self"],
  content: {format: "text/plain", text: targetText}, priority: "normal", reply_to_message_id: null, created_at: "2026-11-29T10:00:00Z",
  read_state: [{member_id: "human_self", seen_at: "2026-11-29T10:01:00Z", reply_state: null, replied_at: null}], attachments: [],
  reactions: {sequence: 1, items: [{emoji: "👍", count: 1, reacted_by_caller: false, member_ids: ["human_peer"], more_members: 0}], more_emoji: 0, next_cursor: null},
  all_reactions: [{emoji: "👍", count: 1, reacted_by_caller: false, member_ids: ["human_peer"], more_members: 0}], reactor_pages: {}, question_batch: null
};

async function seed(request: APIRequestContext) {
  await request.post(`${control}/test/reset`);
  await request.post(`${control}/test/reactions-seed`, {data: {history: [targetMessage]}});
  await request.post(`${control}/test/persist-sends`, {data: {on: true}});
}

async function pairAtInsecureHost(page: Page, request: APIRequestContext) {
  const auth = await (await request.get(`${control}/test/auth`)).json();
  await page.goto(`${pageOrigin}${auth.public_prefix}`);
  await page.getByRole("textbox", {name: "Enter code", exact: true}).fill(auth.code);
  await page.getByRole("button", {name: "Pair browser", exact: true}).click();
  await page.getByRole("textbox", {name: "Browser name", exact: true}).fill("insecure-http insecure browser");
  await page.getByRole("button", {name: "Save and continue", exact: true}).click();
  await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
}

test.beforeEach(async ({request}) => seed(request));
test.afterAll(async ({request}) => { await request.post(`${control}/test/reset`); });

test("plain HTTP at a non-loopback host sends, reacts and copies", async ({page, request}, info) => {
  test.skip(info.project.name !== "phone", "exercises the phone-width insecure-host journey");
  expect(new URL(pageOrigin).hostname).not.toMatch(/^(localhost|127(?:\.|$)|\[?::1\]?$)/);
  await pairAtInsecureHost(page, request);
  expect(await page.evaluate(() => window.isSecureContext)).toBe(false);
  expect(await page.evaluate(() => typeof crypto.randomUUID)).toBe("undefined");
  expect(await page.evaluate(() => typeof navigator.clipboard)).toBe("undefined");

  const sentText = "insecure-http one insecure send";
  await page.getByRole("textbox", {name: "Message", exact: true}).fill(sentText);
  await page.getByRole("button", {name: "Send message", exact: true}).click();
  await expect.poll(async () => (await (await request.get(`${control}/test/message-attempts`)).json()).admissions).toBe(1);
  const sends = await (await request.get(`${control}/test/message-attempts`)).json();
  expect(sends.attempts).toHaveLength(1);
  expect(sends.attempts[0].key).toMatch(uuidV4);
  await expect(page.locator('[data-message-id="msg_sent_1"]')).toContainText(sentText);

  const target = page.locator(`[data-message-id="${targetID}"]`);
  await target.scrollIntoViewIfNeeded();
  await messageAction(page, target, "Add reaction");
  const picker = page.getByRole("dialog", {name: "Reactions", exact: true});
  await picker.getByRole("searchbox", {name: "Search emoji"}).fill("thumbs up");
  await picker.getByRole("button", {name: "thumbs up", exact: true}).click();
  await expect(target.getByRole("button", {name: /^👍, 2 reactions; remove your reaction$/})).toBeVisible();
  const reactions = await (await request.get(`${control}/test/reaction-calls`)).json();
  const reactionWrites = reactions.calls.filter((call: {method: string}) => call.method === "POST");
  expect(reactionWrites).toHaveLength(1);
  expect(reactionWrites[0].key).toMatch(uuidV4);

  await page.evaluate(() => {
    document.addEventListener("copy", () => {
      (window as unknown as {insecureHttpCopied?: string}).insecureHttpCopied = document.getSelection()?.toString() ?? "";
    }, {once: true});
  });
  await messageAction(page, target, "Copy text");
  await expect(target.locator(".actions-anchor").getByRole("status")).toHaveText("Message copied.");
  expect(await page.evaluate(() => (window as unknown as {insecureHttpCopied?: string}).insecureHttpCopied)).toBe(targetText);
  await expect(page.getByText("Something went wrong on this page. Reload it.", {exact: true})).toHaveCount(0);
});
