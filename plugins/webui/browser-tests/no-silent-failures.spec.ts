import {expect, test, type APIRequestContext, type Page, type Route} from "@playwright/test";
import {openPaired} from "./auth-helpers";
import {openMemberCard, personRow} from "./member-card-helpers";

const origin = () => new URL(test.info().project.use.baseURL as string).origin;
const worker = "opencode-worker a1b2c3";
const managedWorker = "claude-live 6b4ffc41";

/*
AT-144 cases, in the owner's words:
T-1 A failed read mark is visible and its one explicit retry saves the same mark.
T-2 Each stale read (inbox count, reaction, sidebar order and question) shows one shared warning; Refresh clears it.
T-3 A refused agent check replaces the waiting state, and Check again makes one request.
T-4 A failed exact-request retry reports the failure beside that retry.
T-5 Browser-denied notifications are visibly off and unavailable in Settings.
T-6 A turn whose room actions cannot be read shows an inline Retry which restores the list.
T-7 Every visible room-action failure uses the reviewed plain sentence and exposes no raw code or browser text.
T-8 Disconnection and re-activation hide unresolved shared notices without forgetting them.
T-9 With desktop and phone networks throttled and made flaky for ten minutes, every attempted action has visible progress,
    success, or a plain failure with its next step. This is the post-build exploratory gate rather than a timed CI case.
*/

const staleNotice = (page: Page) => page.getByRole("alert").filter({hasText: "Some information may be out of date."});
const unsavedNotice = (page: Page) => page.getByRole("alert").filter({hasText: "Couldn't save your read marks."});
const raw = /fixture[_ -]secret|raw cause|failed to fetch|invalid_request|upstream_unavailable|\b40[01349]\b|\b41[23]\b|\b5\d\d\b/i;

async function reset(request: APIRequestContext, demo = true) {
  await request.post(`${origin()}/test/reset`);
  if (demo) await request.post(`${origin()}/test/seed-demo`);
}

async function connected(page: Page) {
  await openPaired(page);
  await expect(page.getByRole("status").filter({hasText: "Connected"})).toBeVisible();
}

async function refreshStale(page: Page) {
  const notice = staleNotice(page);
  await expect(notice).toHaveCount(1);
  await notice.getByRole("button", {name: "Refresh", exact: true}).click();
  await expect(notice).toHaveCount(0);
}

const message = (id: string, unread = false) => ({
  id, accepted_sequence: 1, sender_member_id: "human_peer", channel_id: "chn_global", recipient_member_ids: ["human_self"],
  content: {format: "text/plain", text: "A message whose state must stay trustworthy."}, priority: "normal", reply_to_message_id: null,
  created_at: "2026-10-22T12:00:00Z", attachments: [], reactions: {sequence: 1, items: [], more_emoji: 0, next_cursor: null},
  read_state: [{member_id: "human_self", state: unread ? "unread" : "acknowledged"}], question_batch: null
});

test.beforeEach(async ({request}) => reset(request));
test.afterAll(async ({request}) => reset(request, false));

test("T-1 a failed read mark is visible and Try again saves that same mark", async ({page, request}) => {
  const unread = message("msg_read_mark", true);
  await request.post(`${origin()}/test/mailbox`, {data: {history: [unread], inbox: {messages: [unread], notices: [], has_more: false,
    next_after_sequence: 1, unread_total: 1, unread_priority: 0, unread_notices: 0}}});
  let attempts = 0, failing = true;
  await page.route("**/inbox:acknowledge", route => {
    attempts++;
    return failing ? route.fulfill({status: 503, json: {error: {code: "fixture_secret", message: "raw cause must stay hidden"}}}) : route.continue();
  });
  await connected(page);
  await expect.poll(() => attempts).toBe(1);
  const notice = unsavedNotice(page);
  await expect(notice).toHaveCount(1);
  await expect(notice).not.toContainText(raw);
  failing = false;
  await notice.getByRole("button", {name: "Try again", exact: true}).click();
  await expect.poll(() => attempts).toBe(2);
  await expect(notice).toHaveCount(0);
});

test("T-2 an inbox-count failure shows one stale warning and Refresh clears it", async ({page}) => {
  let reads = 0, failing = true;
  await page.route("**/members/human_self/inbox*", route => {
    reads++;
    return failing ? route.fulfill({status: 503, json: {error: {code: "fixture_secret", message: "raw inbox cause"}}}) : route.continue();
  });
  await connected(page);
  await expect(staleNotice(page)).toBeVisible();
  failing = false;
  await refreshStale(page);
  expect(reads).toBeGreaterThanOrEqual(2);
});

test("T-2 a reaction re-read failure shows one stale warning and Refresh clears it", async ({page, request}) => {
  await request.post(`${origin()}/test/reactions-seed`, {data: {history: [message("msg_stale_reaction")], lose: {POST: 0, DELETE: 0}}});
  await connected(page);
  let reads = 0;
  await page.route("**/api/v1/messages/msg_stale_reaction", route => ++reads === 1
    ? route.fulfill({status: 503, json: {error: {code: "fixture_secret", message: "raw reaction cause"}}}) : route.continue());
  await request.post(`${origin()}/test/reactions-event`, {data: {message_id: "msg_stale_reaction",
    reactions: {sequence: 2, items: [{emoji: "👍", count: 1, reacted_by_caller: false, member_ids: ["human_peer"], more_members: 0}], more_emoji: 0, next_cursor: null}}});
  await expect.poll(() => reads).toBe(1);
  await refreshStale(page);
});

test("T-2 a sidebar-order failure keeps the default order, shows one warning and Refresh clears it", async ({page}) => {
  let reads = 0;
  await page.route("**/sidebar-order", route => route.request().method() === "GET" && ++reads === 1
    ? route.fulfill({status: 503, json: {error: {code: "fixture_secret", message: "raw order cause"}}}) : route.continue());
  await connected(page);
  await expect(page.locator(".channel-button").first()).toBeVisible();
  await refreshStale(page);
});

test("T-2 a question re-read after an already-answered result shows one warning and Refresh clears it", async ({page, request}) => {
  const question = {...message("msg_stale_question"), content: {format: "text/plain", text: "Choose one"}, question_batch: {
    answerer_member_id: "human_self", state: "open", questions: [{id: "q1", prompt: "Which?", multi_select: false,
      choices: [{id: "a", label: "A", recommended: true}]}], answers: null, closed_by_member_id: null, closed_at: null,
    reply_status: null, reply_message_id: null
  }};
  await request.post(`${origin()}/test/qa-seed`, {data: [question]});
  await request.post(`${origin()}/test/qa-script`, {data: [{operation: "submit", outcome: "closed", state: "answered"}]});
  await connected(page);
  const form = page.getByRole("region", {name: "Questions for you"});
  await expect(form).toBeVisible();
  let reads = 0, historyReads = 0, failing = true;
  let releaseHistory!: () => void;
  const heldHistory = new Promise<void>((resolve) => { releaseHistory = resolve; });
  await page.route("**/api/v1/messages/msg_stale_question", route => {
    reads++;
    return failing ? route.fulfill({status: 503, json: {error: {code: "fixture_secret", message: "raw question cause"}}}) : route.continue();
  });
  await page.route("**/api/v1/messages?*", async route => {
    historyReads++;
    if (failing) await heldHistory;
    return route.continue();
  });
  await form.getByRole("radio", {name: /^A/}).check();
  await form.getByRole("button", {name: "Submit answers", exact: true}).click();
  await expect.poll(() => reads).toBeGreaterThanOrEqual(1);
  await expect.poll(() => historyReads).toBeGreaterThanOrEqual(1);
  const notice = staleNotice(page);
  await expect(notice).toBeVisible();
  failing = false;
  await notice.getByRole("button", {name: "Refresh", exact: true}).click();
  releaseHistory();
  await expect(notice).toHaveCount(0);
});

test("T-3 a refused agent check says so and Check again sends exactly one new check", async ({page}) => {
  let inspections = 0, refuse = true;
  await page.route("**/api/v1/services/svc_manager/commands", route => {
    const input = route.request().postDataJSON();
    if (input?.operation_id !== "worker.inspect") return route.continue();
    inspections++;
    return refuse ? route.fulfill({status: 403, json: {error: {code: "fixture_secret", message: "raw inspect refusal"}}}) : route.continue();
  });
  await connected(page);
  if (test.info().project.name === "phone") await page.getByRole("button", {name: "Members", exact: true}).click();
  await expect.poll(() => inspections).toBeGreaterThan(0);
  await personRow(page, managedWorker).getByRole("button", {name: `Actions for ${managedWorker}`}).click();
  const failure = page.getByText("Couldn't check this agent.", {exact: true});
  await expect(failure).toBeVisible();
  const before = inspections;
  refuse = false;
  await page.getByRole("button", {name: "Check again", exact: true}).click();
  await expect.poll(() => inspections).toBe(before + 1);
});

test("T-4 a failed Retry exact request reports its plain error beside the retry", async ({page, request}) => {
  await connected(page);
  await request.post(`${origin()}/test/lose-next-message-response`);
  await page.getByRole("textbox", {name: "Message", exact: true}).fill("This exact request must stay visible");
  await page.getByRole("button", {name: "Send message", exact: true}).click();
  const retry = page.getByRole("button", {name: "Retry exact request", exact: true});
  await expect(retry).toBeVisible();
  let retries = 0;
  await page.route("**/api/v1/messages", route => {
    if (route.request().method() !== "POST") return route.continue();
    retries++;
    return route.fulfill({status: 503, json: {error: {code: "fixture_secret", message: "raw retry cause"}}});
  });
  await retry.click();
  await expect.poll(() => retries).toBe(1);
  const error = page.locator(".composer").getByRole("alert");
  await expect(error).toContainText("The room had a problem with this. Try again; if it keeps happening, restart the room.");
  await expect(error).not.toContainText(raw);
  await expect(retry).toBeVisible();
});

test("T-5 denied notifications are off and disabled in Settings with the browser-blocked explanation", async ({page}) => {
  await page.addInitScript(() => {
    class DeniedNotification { static permission = "denied" as NotificationPermission; static requestPermission = async () => "denied" as NotificationPermission; }
    Object.defineProperty(window, "Notification", {value: DeniedNotification, configurable: true});
    localStorage.setItem('teamup.webui.v1:["prj_browser_test","/test-launch/","notifications"]', "true");
  });
  await connected(page);
  await page.getByRole("button", {name: "Settings", exact: true}).click();
  const settings = page.getByRole("dialog", {name: "Settings", exact: true});
  const toggle = settings.getByRole("checkbox", {name: /notification/i});
  await expect(toggle).not.toBeChecked();
  await expect(toggle).toBeDisabled();
  await expect(settings.getByText("Your browser blocked notifications for this page.", {exact: true})).toBeVisible();
});

async function conversation(page: Page) {
  if (test.info().project.name === "phone") await page.getByRole("button", {name: "Members", exact: true}).click();
  const card = await openMemberCard(page, personRow(page, worker));
  await card.getByRole("button", {name: "Conversation", exact: true}).click();
  return page.getByRole("dialog", {name: `Conversation with ${worker}`});
}

test("T-6 a failed room-action read has an inline Retry which restores the action list", async ({page, request}) => {
  await request.post(`${origin()}/test/managed-conversation`, {data: {action: "room-actions-fail"}});
  await connected(page);
  const panel = await conversation(page);
  const failure = panel.getByText("Couldn't load what this turn did.", {exact: true});
  await expect(failure).toBeVisible();
  await request.post(`${origin()}/test/managed-conversation`, {data: {action: "room-actions-ok"}});
  await panel.getByRole("button", {name: "Retry", exact: true}).click();
  await expect(failure).toHaveCount(0);
  await expect(panel.getByText(/sent 2, acknowledged 1/)).toBeVisible();
});

type Failure = {name: string; status: number; code: string; expected: string | RegExp; message?: string; details?: Record<string, unknown>};
const visibleFailures: Failure[] = [
  {name: "network", status: 502, code: "upstream_unavailable", expected: "Can't reach the room. Check your connection and try again."},
  {name: "permission", status: 403, code: "forbidden", expected: "The room didn't accept this from this browser. Reload the page."},
  {name: "gone", status: 404, code: "not_found", expected: "This no longer exists."},
  {name: "conflict", status: 409, code: "revision_conflict", expected: "Someone changed this first. Refresh and try again."},
  {name: "archived channel", status: 409, code: "channel_archived", expected: "This channel was archived."},
  {name: "deleted channel", status: 409, code: "channel_deleted", expected: "This channel was deleted."},
  {name: "dismissed member", status: 409, code: "member_dismissed", expected: "This member is no longer in the room."},
  {name: "removed file", status: 410, code: "attachment_removed", expected: "This file was removed."},
  {name: "rate limit with delay", status: 429, code: "rate_limited", expected: "Too many requests. Try again in 2 seconds.", details: {retry_after_ms: 1201}},
  {name: "rate limit without delay", status: 429, code: "rate_limited", expected: "Too many requests. Wait a moment and try again."},
  {name: "too large", status: 413, code: "limit_exceeded", expected: /16 KB.*limit/i, details: {setting: "max_message_bytes", limit: 16384}},
  {name: "server", status: 503, code: "internal", expected: "The room had a problem with this. Try again; if it keeps happening, restart the room."},
  {name: "room restarting", status: 503, code: "server_stopping", expected: "The room is restarting. Try again in a moment."},
  {name: "channel cleanup", status: 503, code: "channel_cleanup_pending", expected: "This channel is still being deleted. Try again in a moment."},
  {name: "storage unavailable", status: 507, code: "storage_unavailable", expected: "The room can't save right now. Its disk may be full."},
  {name: "reviewed empty message", status: 400, code: "invalid_request", message: "message content is empty or invalid", expected: "Write a message first."},
  {name: "unreviewed input", status: 400, code: "invalid_request", message: "fixture_secret unlisted reason", expected: "The room didn't accept this. Check what you entered and try again."}
];

for (const failure of visibleFailures) test(`T-7 ${failure.name} uses only its reviewed plain sentence`, async ({page}) => {
  const warnings: string[] = [];
  page.on("console", message => { if (message.type() === "warning") warnings.push(message.text()); });
  await connected(page);
  await page.route("**/api/v1/messages", route => route.request().method() === "POST" ? route.fulfill({status: failure.status,
    headers: {"X-Teamup-Proxy-Admission": "not-sent"}, contentType: "application/json",
    body: JSON.stringify({error: {code: failure.code, message: failure.message ?? `fixture_secret raw cause ${failure.status}`, details: failure.details}})}) : route.continue());
  await page.getByRole("textbox", {name: "Message", exact: true}).fill(`Show the ${failure.name} failure`);
  await page.getByRole("button", {name: "Send message", exact: true}).click();
  const error = page.locator(".composer").getByRole("alert");
  await expect(error).toContainText(failure.expected);
  await expect(error).not.toContainText(raw);
  await expect(error).not.toHaveAttribute("title");
  await expect.poll(() => warnings.some(value => value.includes(failure.message ?? "fixture_secret"))).toBe(true);
});

test("T-7 an unreadable reply uses only the reviewed server-problem sentence", async ({page}) => {
  await connected(page);
  await page.route("**/api/v1/messages", route => route.request().method() === "POST" ? route.fulfill({status: 200,
    contentType: "application/json", body: "{not valid json"}) : route.continue());
  await page.getByRole("textbox", {name: "Message", exact: true}).fill("Show the unreadable-reply failure");
  await page.getByRole("button", {name: "Send message", exact: true}).click();
  const error = page.locator(".composer").getByRole("alert");
  await expect(error).toContainText("The room had a problem with this. Try again; if it keeps happening, restart the room.");
  await expect(error).not.toContainText(raw);
});

test("T-7 an invalid stream document shows only the reconnecting sentence", async ({page, request}) => {
  await connected(page);
  await request.post(`${origin()}/test/invalid-durable-event`);
  const notice = page.getByRole("alert").filter({hasText: "Lost the live connection. Reconnecting…"});
  await expect(notice).toBeVisible();
  await expect(notice).not.toContainText(raw);
  await expect(page.getByText(/invalid durable|fixture_secret/i)).toHaveCount(0);
});

test("T-8 Disconnected hides an unresolved stale notice, and reconnect without a successful read reveals it again", async ({page, request}) => {
  let failInbox = true;
  await page.route("**/members/human_self/inbox*", route => failInbox
    ? route.fulfill({status: 503, json: {error: {code: "fixture_secret", message: "raw inbox cause"}}}) : route.continue());
  await connected(page);
  await expect(staleNotice(page)).toBeVisible();
  await request.post(`${origin()}/test/core-down`);
  const disconnected = page.getByRole("alert").filter({hasText: "Disconnected."});
  await expect(disconnected).toBeVisible();
  await expect(staleNotice(page)).toBeHidden();
  await request.post(`${origin()}/test/core-up`);
  await disconnected.getByRole("button", {name: /Reconnect|Try again|Retry/}).click();
  await expect(page.getByRole("status").filter({hasText: "Connected"})).toBeVisible();
  await expect(staleNotice(page)).toBeVisible();
  failInbox = false;
  await refreshStale(page);
});
