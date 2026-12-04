import {openPaired} from "./auth-helpers";
import AxeBuilder from "./axe";
import {expect, test} from "./csp-test";
import {receiptList, receiptsTrigger} from "./message-actions";
import {p5Receipt} from "./p5-receipt-fixture";
import {reachMessage, useDemoHistory} from "./conversation-window";

// P5 R-22/R-35: presentation has one Seen fact; acknowledgment/Read is removed.
const mock = `http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}`;
const at = "2026-10-12T10:41:00Z";
const message = (readState: unknown) => ({id: "msg_seen", accepted_sequence: 81, sender_member_id: "human_self", channel_id: "chn_global",
  recipient_member_ids: ["mem_codex"], content: {format: "text/markdown", text: "Please review the seen design"}, priority: "normal",
  reply_to_message_id: null, created_at: "2026-10-12T10:40:00Z", read_state: readState});

test.beforeEach(async ({request}) => {
  await request.post(`${mock}/test/reset`);
  await request.post(`${mock}/test/seed-demo`);
  await useDemoHistory(request);
});
test.afterAll(async ({request}) => { await request.post(`${mock}/test/reset`); });

test("an unseen message becomes Seen live", async ({page, request}) => {
  await request.post(`${mock}/test/append-message`, {data: message([p5Receipt("mem_codex")])});
  await openPaired(page);
  await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
  const row = await reachMessage(page, "msg_seen");
  await expect(receiptsTrigger(row)).toHaveAttribute("aria-label", "Sent; show who");
  const sent = await receiptList(page, row);
  await expect(sent.locator("li")).toContainText("Sent");
  await page.keyboard.press("Escape");
  await request.post(`${mock}/test/update-read-state`, {data: {id: "msg_seen", read_state: [p5Receipt("mem_codex", at)]}});
  await expect(receiptsTrigger(row)).toHaveAttribute("aria-label", "Seen by Codex 01a0b89d; show who");
  let list = await receiptList(page, row);
  await expect(list.locator("li")).toContainText("Seen"); await expect(list.locator("li")).not.toContainText("Read");
  await expect(list.locator("time")).toHaveAttribute("datetime", new Date(at).toISOString());
  // R-22 deletes the second acknowledgment/Read transition as obsolete.
});

for (const colorScheme of ["light", "dark"] as const) {
  test(`a seen receipt has no axe violations in the ${colorScheme} theme`, async ({page, request}) => {
    await page.emulateMedia({colorScheme});
    await request.post(`${mock}/test/append-message`, {data: message([p5Receipt("mem_codex", at)])});
    await openPaired(page);
    const row = await reachMessage(page, "msg_seen");
    await expect(row.getByRole("button", {name: "Seen by Codex 01a0b89d; show who"})).toBeVisible();
    const results = await new AxeBuilder({page}).options({resultTypes: ["violations"]}).include("#message-scroller").withTags(["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa"]).analyze();
    expect(results.violations).toEqual([]);
  });
}
