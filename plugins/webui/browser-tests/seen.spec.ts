import {openPaired} from "./auth-helpers";
import AxeBuilder from "@axe-core/playwright";
import {expect, test} from "@playwright/test";
import {receiptList, receiptsTrigger} from "./message-actions";

// "Seen by X" (owner-approved design, 2026-10-13): a recipient whose client
// presented the message but who has not acknowledged it is shown as seen;
// acknowledgment turns it into "Read by X", and a seen time is never erased.
const mock = `http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}`;
const at = "2026-10-12T10:41:00Z";
const message = (readState: unknown) => ({id: "msg_seen", accepted_sequence: 81, sender_member_id: "human_self", channel_id: "chn_global",
  recipient_member_ids: ["mem_codex"], content: {format: "text/markdown", text: "Please review the seen design"}, priority: "normal",
  reply_to_message_id: null, created_at: "2026-10-12T10:40:00Z", read_state: readState});

test.beforeEach(async ({request}) => {
  await request.post(`${mock}/test/reset`);
  await request.post(`${mock}/test/seed-demo`);
});
test.afterAll(async ({request}) => { await request.post(`${mock}/test/reset`); });

test("a seen message shows Seen by, then Read by once acknowledged, live", async ({page, request}) => {
  await request.post(`${mock}/test/append-message`, {data: message([{member_id: "mem_codex", state: "unread"}])});
  await openPaired(page);
  await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
  const row = page.locator('#message-scroller li[data-message-id="msg_seen"]');
  await expect(row).toBeVisible();
  await expect(receiptsTrigger(row)).toHaveCount(0);
  await request.post(`${mock}/test/update-read-state`, {data: {id: "msg_seen", read_state: [{member_id: "mem_codex", state: "unread", seen_at: at}]}});
  await expect(receiptsTrigger(row)).toHaveAttribute("aria-label", "Seen by Codex 01a0b89d; show who");
  let list = await receiptList(page, row);
  await expect(list.locator("li")).toContainText("Seen"); await expect(list.locator("li")).not.toContainText("Read");
  await page.keyboard.press("Escape");
  await request.post(`${mock}/test/update-read-state`, {data: {id: "msg_seen", read_state: [{member_id: "mem_codex", state: "acknowledged", seen_at: at, acknowledged_at: "2026-10-12T10:45:00Z"}]}});
  await expect(receiptsTrigger(row)).toHaveAttribute("aria-label", "Seen by Codex 01a0b89d; show who");
  list = await receiptList(page, row);
  await expect(list.locator("li")).toContainText("Read"); await expect(list.locator("li")).not.toContainText("Seen");
});

for (const colorScheme of ["light", "dark"] as const) {
  test(`a seen receipt has no axe violations in the ${colorScheme} theme`, async ({page, request}) => {
    await page.emulateMedia({colorScheme});
    await request.post(`${mock}/test/append-message`, {data: message([{member_id: "mem_codex", state: "unread", seen_at: at}])});
    await openPaired(page);
    await expect(page.locator('#message-scroller li[data-message-id="msg_seen"]').getByRole("button", {name: "Seen by Codex 01a0b89d; show who"})).toBeVisible();
    const results = await new AxeBuilder({page}).include("#message-scroller").withTags(["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa"]).analyze();
    expect(results.violations).toEqual([]);
  });
}
