import {expect, test, type APIRequestContext, type Page} from "@playwright/test";
import {openPaired} from "./auth-helpers";

const mock = `http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}`;
const now = "2026-10-24T12:00:00Z";
const sameDayReplyBy = "2026-10-24T09:00:00Z";
const laterReplyBy = "2026-10-25T09:00:00Z";

test.use({locale: "en-GB", timezoneId: "UTC"});

const message = (id: string, sequence: number, text: string, replyBy: string, readState: unknown[]) => ({
  id,
  accepted_sequence: sequence,
  sender_member_id: "human_self",
  channel_id: "chn_global",
  recipient_member_ids: readState.map((entry) => (entry as {member_id: string}).member_id),
  content: {format: "text/plain", text},
  priority: "normal",
  reply_to_message_id: null,
  created_at: "2026-10-24T08:30:00Z",
  reply_by: replyBy,
  read_state: readState,
});

async function seed(request: APIRequestContext, history: unknown[], notices: unknown[] = []) {
  await request.post(`${mock}/test/reset`);
  await request.post(`${mock}/test/seed-demo`);
  await request.post(`${mock}/test/mailbox`, {data: {history, inbox: {
    messages: [], notices, has_more: false, next_after_sequence: 204,
    unread_total: notices.length, unread_priority: 0, unread_notices: notices.length,
  }}});
}

async function load(page: Page) {
  await page.clock.install({time: new Date(now)});
  await openPaired(page);
  await expect(page.getByRole("status").filter({hasText: "Connected"})).toBeVisible();
}

async function expectFits(page: Page, target: ReturnType<Page["locator"]>) {
  expect(await target.evaluate((element) => element.scrollWidth - element.clientWidth)).toBeLessThanOrEqual(1);
  expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth)).toBeLessThanOrEqual(1);
}

test.afterEach(async ({request}) => { await request.post(`${mock}/test/reset`); });

test("C2/C15 deadlines and per-recipient reply state stay visible on desktop and phone in light and dark", async ({page, request}, testInfo) => {
  const due = message("msg_deadline_due", 201, "Return the review result", sameDayReplyBy, [
    {member_id: "mem_codex", state: "acknowledged", acknowledged_at: "2026-10-24T08:40:00Z", reply_state: "notified", replied_at: null},
    {member_id: "mem_claude", state: "acknowledged", acknowledged_at: "2026-10-24T08:41:00Z", reply_state: "replied", replied_at: "2026-10-24T08:50:00Z"},
  ]);
  const later = message("msg_deadline_later", 202, "Return tomorrow's plan", laterReplyBy, [
    {member_id: "mem_codex", state: "unread", reply_state: null, replied_at: null},
  ]);
  await seed(request, [due, later]);
  await load(page);

  const dueRow = page.locator('[data-message-id="msg_deadline_due"]');
  const laterRow = page.locator('[data-message-id="msg_deadline_later"]');
  await expect(dueRow.getByText("Reply by 09:00", {exact: true})).toBeVisible();
  await expect(laterRow.getByText("Reply by Oct 25, 09:00", {exact: true})).toBeVisible();

  await dueRow.getByRole("button", {name: /^Seen by/}).click();
  const states = page.getByRole("dialog", {name: /Who has seen this message|Seen by/});
  await expect(states.getByText("Codex 01a0b89d", {exact: true}).locator("..")).toContainText("Overdue");
  await expect(states.getByText("Claude 98d7fe32", {exact: true}).locator("..")).toContainText("Replied");

  for (const colorScheme of ["light", "dark"] as const) {
    await page.emulateMedia({colorScheme});
    await expectFits(page, dueRow);
    await expectFits(page, laterRow);
    await page.screenshot({path: testInfo.outputPath(`deadline-states-${testInfo.project.name}-${colorScheme}.png`), fullPage: true});
  }
});

test("C15 reminder and overdue notices use the two exact templates on desktop and phone in light and dark", async ({page, request}, testInfo) => {
  const source = message("msg_deadline_notice", 203, "Please return the result", sameDayReplyBy, [
    {member_id: "human_self", state: "acknowledged", acknowledged_at: "2026-10-24T08:40:00Z", reply_state: "reminded", replied_at: null},
  ]);
  const requested = {id: "ntc_reply_requested", sequence: 203, kind: "reply_requested", created_at: sameDayReplyBy, state: "unread", body: {
    message_id: source.id, channel_id: "chn_global", channel_name: "global",
    sender_member_id: "human_peer", sender_label: "Reviewer", reply_by: sameDayReplyBy,
    excerpt: "Please return the result", text_bytes: 24,
  }};
  const overdue = {id: "ntc_reply_overdue", sequence: 204, kind: "reply_overdue", created_at: sameDayReplyBy, state: "unread", body: {
    message_id: source.id, channel_id: "chn_global", channel_name: "global",
    recipient_member_id: "mem_codex", recipient_label: "Codex 01a0b89d", reply_by: sameDayReplyBy,
    excerpt: "Please return the result", text_bytes: 24, reminded: true, read_state: "read", presence: "online", paused: false,
    activity_status: "idle", activity_reason: null, activity_observed_at: "2026-10-24T08:55:00Z",
  }};
  await seed(request, [source], [requested, overdue]);
  await load(page);

  const notices = page.getByRole("region", {name: "Notices"});
  await expect(notices.getByText("Reviewer asked for a reply by 09:00.", {exact: true})).toBeVisible();
  await expect(notices.getByText("No reply from Codex 01a0b89d by 09:00. They read it and stopped without replying.", {exact: true})).toBeVisible();
  await expect(notices.getByText("Please return the result", {exact: true})).toHaveCount(2);

  for (const colorScheme of ["light", "dark"] as const) {
    await page.emulateMedia({colorScheme});
    await expectFits(page, notices);
    await page.screenshot({path: testInfo.outputPath(`deadline-notices-${testInfo.project.name}-${colorScheme}.png`), fullPage: true});
  }
});
