import {openSettings as openRoomSettings} from "./phone-controls";
import {readMessageEnd} from "./seen-helpers";
const sidebarOrderURL = (url: URL) => url.pathname.endsWith("/sidebar-order");
const unreadURL = (url: URL) => url.pathname.endsWith("/api/v1/members/human_self/unread");
// P5 R-22/R-28/R-34/R-35: migrate presentation callers to Seen; intent/assertions retained.
import {expect, test, type APIRequestContext, type Page} from "./csp-test";
import {p5Receipt} from "./p5-receipt-fixture";
import {openPaired, expectPageConnected} from "./auth-helpers";
import {reachMessage} from "./conversation-window";

const origin = () => new URL(test.info().project.use.baseURL as string).origin;

/*
AT-144 cases, in the owner's words:
T-1 A failed read mark is visible and its one explicit retry saves the same mark.
T-2 Each stale read (inbox count, reaction, sidebar order and question) shows one shared warning; Retry clears it.
T-3 A refused agent check replaces the waiting state, and Check again makes one request.
T-4 A failed exact-request retry keeps the one uncertain-send notice beside that retry.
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
  await expectPageConnected(page);
}

async function retryStale(page: Page, afterClick?: () => void) {
  const notice = staleNotice(page);
  await expect(notice).toHaveCount(1);
  await notice.getByRole("button", {name: "Retry", exact: true}).click();
  afterClick?.();
  await expect(notice).toHaveCount(0);
}

const message = (id: string, unread = false) => ({
  id, accepted_sequence: 1, sender_member_id: "human_peer", channel_id: "chn_global", recipient_member_ids: ["human_self"],
  content: {format: "text/plain", text: "A message whose state must stay trustworthy."}, priority: "normal", reply_to_message_id: null,
  created_at: "2026-10-22T12:00:00Z", attachments: [], reactions: {sequence: 1, items: [], more_emoji: 0, next_cursor: null},
  read_state: [p5Receipt("human_self", unread ? null : "2026-10-22T12:00:00Z")], question_batch: null
});

test.beforeEach(async ({request}) => reset(request));
test.afterAll(async ({request}) => reset(request, false));

test("T-1 a failed read mark is visible and Try again saves that same mark", async ({page, request}) => {
  const unread = message("msg_read_mark", true);
  await request.post(`${origin()}/test/mailbox`, {data: {history: [unread], inbox: {messages: [unread], has_more: false,
    next_after_sequence: 1, unseen_total: 1, unseen_urgent: 0}}});
  let attempts = 0, failing = true;
  await page.route(url => url.pathname.endsWith("/api/v1/members/human_self/inbox:seen"), route => {
    attempts++;
    return failing ? route.fulfill({status: 503, json: {error: {code: "fixture_secret", message: "raw cause must stay hidden"}}}) : route.continue();
  });
  await connected(page);
  await readMessageEnd(page, page.locator('#message-scroller li[data-message-id="msg_read_mark"]'));
  await expect.poll(() => attempts).toBe(1);
  const notice = unsavedNotice(page);
  await expect(notice).toHaveCount(1);
  await expect(notice).not.toContainText(raw);
  failing = false;
  await notice.getByRole("button", {name: "Try again", exact: true}).click();
  await expect.poll(() => attempts).toBe(2);
  await expect(notice).toHaveCount(0);
});

test("T-2 an inbox-count failure shows one stale warning and Retry clears it", async ({page}) => {
  let reads = 0, failing = true;
  let release!: () => void;
  const successfulRead = new Promise<void>(resolve => { release = resolve; });
  await page.route(unreadURL, async route => {
    reads++;
    if (failing) return route.fulfill({status: 503, json: {error: {code: "fixture_secret", message: "raw inbox cause"}}});
    // A background reread must not clear the notice before the user clicks Retry.
    await successfulRead;
    return route.continue();
  });
  try {
    await connected(page);
    await expect(staleNotice(page)).toBeVisible();
    failing = false;
    await retryStale(page, release);
    expect(reads).toBeGreaterThanOrEqual(2);
  } finally { release(); }
});

test("T-2 a reaction re-read failure shows one stale warning and Retry clears it", async ({page, request}) => {
  await request.post(`${origin()}/test/reactions-seed`, {data: {history: [message("msg_stale_reaction")], lose: {POST: 0, DELETE: 0}}});
  await connected(page);
  let reads = 0;
  await page.route(url => url.pathname.endsWith("/api/v1/messages/msg_stale_reaction"), route => ++reads === 1
    ? route.fulfill({status: 503, json: {error: {code: "fixture_secret", message: "raw reaction cause"}}}) : route.continue());
  await request.post(`${origin()}/test/reactions-event`, {data: {message_id: "msg_stale_reaction",
    reactions: {sequence: 2, items: [{emoji: "👍", count: 1, reacted_by_caller: false, member_ids: ["human_peer"], more_members: 0}], more_emoji: 0, next_cursor: null}}});
  await expect.poll(() => reads).toBe(1);
  await retryStale(page);
});

test("T-2 a sidebar-order failure keeps the default order, shows one warning and Retry clears it", async ({page}) => {
  let reads = 0;
  await page.route(sidebarOrderURL, route => route.request().method() === "GET" && ++reads === 1
    ? route.fulfill({status: 503, json: {error: {code: "fixture_secret", message: "raw order cause"}}}) : route.continue());
  await connected(page);
  const drawer = page.getByRole("button", {name: "Channels", exact: true});
  if (await drawer.isVisible() && await drawer.getAttribute("aria-expanded") !== "true") await drawer.click();
  await expect(page.locator(".channel-button").first()).toBeVisible();
  if (await drawer.isVisible() && await drawer.getAttribute("aria-expanded") === "true") { await page.getByRole("navigation", {name: "Room navigation", exact: true}).getByRole("button", {name: "Close", exact: true}).click(); await expect(drawer).toHaveAttribute("aria-expanded", "false"); }
  await retryStale(page);
});

test("T-2 a question re-read after an already-answered result shows one warning and Retry clears it", async ({page, request}) => {
  const question = {...message("msg_stale_question"), content: {format: "text/plain", text: "Choose one"}, question_batch: {
    answerer_member_id: "human_self", state: "open", questions: [{id: "q1", prompt: "Which?", multi_select: false,
      choices: [{id: "a", label: "A", recommended: true}]}], answers: null, closed_by_member_id: null, closed_at: null,
    reply_status: null, reply_message_id: null
  }};
  await request.post(`${origin()}/test/qa-seed`, {data: [question]});
  await request.post(`${origin()}/test/qa-script`, {data: [{operation: "submit", outcome: "closed", state: "answered"}]});
  await connected(page);
  await reachMessage(page, "msg_stale_question");
  const form = page.getByRole("region", {name: "Questions for you"});
  await expect(form).toBeVisible();
  let reads = 0, failing = true;
  await page.route(url => url.pathname.endsWith("/api/v1/messages/msg_stale_question"), route => {
    reads++;
    return failing ? route.fulfill({status: 503, json: {error: {code: "fixture_secret", message: "raw question cause"}}}) : route.continue();
  });
  await form.getByRole("radio", {name: /^A/}).check();
  await form.getByRole("button", {name: "Submit answers", exact: true}).click();
  await expect.poll(() => reads).toBeGreaterThanOrEqual(1);
  const notice = staleNotice(page);
  await expect(notice).toBeVisible();
  failing = false;
  await notice.getByRole("button", {name: "Retry", exact: true}).click();
  await expect(notice).toHaveCount(0);
});

test("P6 R-34/R-35: a refused host read shows one stale notice and Retry retries explicitly", async ({page}) => {
  let reads=0,refuse=true;
  await page.route(url=>url.pathname.endsWith("/api/v1/hosts"),route=>{reads++;return refuse?route.fulfill({status:403,json:{error:{code:"fixture_secret",message:"raw inspect refusal"}}}):route.continue();});
  await connected(page);const notice=staleNotice(page);await expect(notice).toHaveCount(1);await expect(notice).not.toContainText(raw);const before=reads;refuse=false;await notice.getByRole("button",{name:"Retry",exact:true}).click();await expect.poll(()=>reads).toBe(before+1);await expect(notice).toHaveCount(0);
});

test("T-4 a failed exact-request Retry keeps only the uncertain notice beside the retry", async ({page, request}) => {
  await connected(page);
  await request.post(`${origin()}/test/lose-next-message-response`);
  await page.getByRole("textbox", {name: "Message", exact: true}).fill("This exact request must stay visible");
  await page.getByRole("button", {name: "Send message", exact: true}).click();
  const retry = page.locator(".composer").getByRole("button", {name: "Retry", exact: true});
  await expect(retry).toBeVisible();
  let retries = 0;
  await page.route(url => url.pathname.endsWith("/api/v1/messages"), route => {
    if (route.request().method() !== "POST") return route.continue();
    retries++;
    return route.fulfill({status: 503, json: {error: {code: "fixture_secret", message: "raw retry cause"}}});
  });
  await retry.click();
  await expect.poll(() => retries).toBe(1);
  const composer = page.locator(".composer");
  const notice = composer.locator(".notice.warning");
  await expect(notice).toHaveText("The message may have been sent. Retry sends the same message; it won't arrive twice.Retry");
  await expect(notice).not.toContainText(raw);
  await expect(composer.getByRole("alert")).toHaveCount(0);
  await expect(composer.locator('.notice.warning, [role="alert"].validation-error')).toHaveCount(1);
  await expect(retry).toBeVisible();
});

test("T-5 denied notifications are off and disabled in Settings with the browser-blocked explanation", async ({page}) => {
  await page.addInitScript(() => {
    class DeniedNotification { static permission = "denied" as NotificationPermission; static requestPermission = async () => "denied" as NotificationPermission; }
    Object.defineProperty(window, "Notification", {value: DeniedNotification, configurable: true});
    localStorage.setItem('teamup.webui.v1:["prj_browser_test","/test-launch/","notifications"]', "true");
  });
  await connected(page);
  await openRoomSettings(page);
  const settings = page.getByRole("dialog", {name: "Settings", exact: true});
  const toggle = settings.getByRole("switch", {name: "Desktop notifications", exact: true});
  await expect(toggle).not.toBeChecked();
  await expect(toggle).toBeDisabled();
  const name = "Why Desktop notifications is unavailable";
  const warning = settings.getByRole("button", {name, exact: true});
  await warning.click();
  await expect(page.getByRole("dialog", {name, exact: true}).getByText("Your browser blocked notifications for this page.", {exact: true})).toBeVisible();
});

// P6 R-35 withdraws T-6: the Conversation room-action panel and its Retry
// are removed. Room-message/reaction/read-mark failure assertions remain.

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
  // ca46296 M-034 / P2-P3 R-11: delayed rate-limit arm retired; undelayed stays.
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
  let intercepted = 0;
  await page.route(url => url.pathname.endsWith("/api/v1/messages"), route => {if(route.request().method() !== "POST") return route.continue();intercepted++;return route.fulfill({status: failure.status,
    headers: {"X-Teamup-Proxy-Admission": "not-sent"}, contentType: "application/json",
    body: JSON.stringify({error: {code: failure.code, message: failure.message ?? `fixture_secret raw cause ${failure.status}`, details: failure.details}})});});
  await page.getByRole("textbox", {name: "Message", exact: true}).fill(`Show the ${failure.name} failure`);
  await page.getByRole("button", {name: "Send message", exact: true}).click();
  await expect.poll(() => intercepted).toBe(1);
  const error = page.locator(".composer").getByRole("alert");
  await expect(error).toContainText(failure.expected);
  await expect(error).not.toContainText(raw);
  await expect(error).not.toHaveAttribute("title");
  await expect.poll(() => warnings.some(value => value.includes(failure.message ?? "fixture_secret"))).toBe(true);
});

test("T-7 an unreadable reply keeps the exact request and retries without a duplicate key", async ({page}) => {
  await connected(page);
  const keys:string[]=[];
  await page.route(url => url.pathname.endsWith("/api/v1/messages"), route => {
    if(route.request().method()!=="POST")return route.continue();
    keys.push(route.request().headers()["idempotency-key"]);
    return keys.length===1 ? route.fulfill({status:200,contentType:"application/json",body:"{not valid json"}) : route.continue();
  });
  await page.getByRole("textbox", {name: "Message", exact: true}).fill("Show the unreadable-reply failure");
  await page.getByRole("button", {name: "Send message", exact: true}).click();
  await expect.poll(()=>keys.length).toBe(1);
  const status=page.locator(".composer").getByRole("status").filter({hasText:"The message may have been sent."});
  await expect(status).toContainText("The message may have been sent. Retry sends the same message; it won't arrive twice.");
  await expect(status).not.toContainText(raw);
  await page.locator(".composer").getByRole("button", {name:"Retry",exact:true}).click();
  await expect.poll(()=>keys.length).toBe(2);expect(keys[1]).toBe(keys[0]);expect(keys[0]).toMatch(/^[0-9a-f-]{36}$/);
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
  await page.route(unreadURL, route => failInbox
    ? route.fulfill({status: 503, json: {error: {code: "fixture_secret", message: "raw inbox cause"}}}) : route.continue());
  await connected(page);
  await expect(staleNotice(page)).toBeVisible();
  await request.post(`${origin()}/test/core-down`);
  const disconnected = page.getByRole("alert").filter({hasText: "Lost the live connection. Reconnecting…"});
  await expect(disconnected).toBeVisible();
  await expect(staleNotice(page)).toBeHidden();
  await request.post(`${origin()}/test/core-up`);
  await expect(disconnected.getByRole("button", {name: /Reconnect|Try again|Retry/})).toHaveCount(0);
  await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected", {timeout: 11000});
  await expect(disconnected).toHaveCount(0);
  await expect(staleNotice(page)).toBeVisible();
  failInbox = false;
  await retryStale(page);
});
