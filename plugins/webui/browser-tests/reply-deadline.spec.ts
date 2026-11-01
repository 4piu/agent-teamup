// P5 R-22/R-35/R-40: canonical receipt fields; deadline/geometry oracles unchanged.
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

async function seed(request: APIRequestContext, history: Array<{id: string}>) {
  await request.post(`${mock}/test/reset`);
  await request.post(`${mock}/test/seed-demo`);
  await request.post(`${mock}/test/mailbox`, {data: {history, inbox: {
    messages: [], has_more: false, next_after_sequence: 200,
    unseen_total: 0, unseen_urgent: 0,
  }}});
}

async function load(page: Page, expectedIDs: string[]) {
  await page.clock.install({time: new Date(now)});
  await openPaired(page);
  await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
  const pairedCookie = (await page.context().cookies()).find((cookie) =>
    cookie.name === "teamup_fixture" && /^\/test-launch\/c\/[^/]+\/$/.test(cookie.path));
  expect(pairedCookie).toBeDefined();
  const seeded = await page.request.get(new URL(`${pairedCookie!.path}api/v1/messages?channel_id=chn_global&at_or_before_sequence=200&limit=40`, mock).href);
  expect(seeded.ok()).toBe(true);
  expect(((await seeded.json()) as {messages: Array<{id: string}>}).messages.map((item) => item.id)).toEqual(expectedIDs);
}

async function expectFits(page: Page, target: ReturnType<Page["locator"]>) {
  expect(await target.evaluate((element) => element.scrollWidth - element.clientWidth)).toBeLessThanOrEqual(1);
  expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth)).toBeLessThanOrEqual(1);
}

test.afterEach(async ({request}) => { await request.post(`${mock}/test/reset`); });

test("A3 reply deadline state applies only to agent recipients on desktop and phone in light and dark", async ({page, request}, testInfo) => {
  const due = message("msg_deadline_due", 199, "Return the review result", sameDayReplyBy, [
    {member_id: "human_peer", seen_at: "2026-10-24T08:39:00Z", reply_state: null, replied_at: null},
    {member_id: "mem_codex", seen_at: "2026-10-24T08:40:00Z", reply_state: "notified", replied_at: null},
    {member_id: "mem_claude", seen_at: "2026-10-24T08:41:00Z", reply_state: "replied", replied_at: "2026-10-24T08:50:00Z"},
  ]);
  const later = message("msg_deadline_later", 200, "Return tomorrow's plan", laterReplyBy, [
    {member_id: "mem_codex", seen_at: null, reply_state: null, replied_at: null},
  ]);
  await seed(request, [due, later]);
  await load(page, [due.id, later.id]);

  const dueRow = page.locator('[data-message-id="msg_deadline_due"]');
  const laterRow = page.locator('[data-message-id="msg_deadline_later"]');
  await expect(dueRow.getByText("Reply by 09:00", {exact: true})).toBeVisible();
  await expect(laterRow.getByText("Reply by Oct 25, 09:00", {exact: true})).toBeVisible();

  await dueRow.getByRole("button", {name: /^Seen by/}).click();
  const states = page.getByRole("dialog", {name: /Who has seen this message|Seen by/});
  await expect(states.getByText("Reviewer", {exact: true}).locator("..")).not.toContainText(/Overdue|Replied/);
  const overdue = states.getByText("Codex 01a0b89d", {exact: true}).locator("..");
  await expect(overdue.locator(".receipt-when")).toContainText("Seen");
  await expect(overdue.getByText("Overdue", {exact: true})).toBeVisible();
  await expect(states.getByText("Claude 98d7fe32", {exact: true}).locator("..")).toContainText("Replied");

  for (const colorScheme of ["light", "dark"] as const) {
    await page.emulateMedia({colorScheme});
    await expectFits(page, dueRow);
    await expectFits(page, laterRow);
    await page.screenshot({path: testInfo.outputPath(`deadline-states-${testInfo.project.name}-${colorScheme}.png`), fullPage: true});
  }
});
