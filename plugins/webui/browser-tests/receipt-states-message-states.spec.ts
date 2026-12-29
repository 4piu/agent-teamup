import {expect, test, type APIRequestContext, type Page} from "./csp-test";
import {openPaired, expectPageConnected} from "./auth-helpers";
import {firstUnreadPlacement} from "./readscroll-fixture";
import {receiptList, receiptsTrigger, touchDevice} from "./message-actions";
import {batchReadsMessage} from "./message-batch-route";

// 3c099b1: independent wire-shaped fixtures; mock fail-first, not real-room acceptance.
const mock = `http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}`;
const at = "2026-11-01T04:00:00Z";
const refusal = "Messages from Teamup can't be answered.";
const receipt = (member_id: string, seen_at: string | null = null, reply_state: string | null = null) =>
  ({member_id, owes_reply: reply_state !== null, seen_at, reply_state, replied_at: reply_state === "replied" ? at : null});
const message = (id: string, patch: Record<string, unknown> = {}) => ({
  id, accepted_sequence: 200, sender_member_id: "mem_codex", channel_id: "chn_global",
  recipient_member_ids: ["human_self"], content: {format: "text/plain", text: `Receipt message ${id}`},
  priority: "normal", reply_to_message_id: null, regarding_message_id: null, created_at: at,
  reply_by: null, attachments: [], question_batch: null, read_state: [receipt("human_self")], ...patch,
});
const row = (page: Page, id: string) => page.locator(`#message-scroller li[data-message-id="${id}"]`);
async function seed(request: APIRequestContext, history: ReturnType<typeof message>[], privateMail = false) {
  const snapshot = await (await request.get(`${mock}/test/snapshot`)).json();
  snapshot.through_sequence = 200;
  snapshot.channels = snapshot.channels.map((channel: object) => ({...channel, kind: "room"}));
  if (privateMail) {
    snapshot.channels.push({...snapshot.channels[0], id: "chn_receipt_mail", name: "Teamup", kind: "private_mail", global: false});
    snapshot.cohorts.push({channel_id: "chn_receipt_mail", member_ids: ["human_self"]});
  }
  expect((await request.post(`${mock}/test/snapshot`, {data: snapshot})).ok()).toBe(true);
  const unseen = history.filter(item => item.recipient_member_ids.includes("human_self") &&
    item.read_state.some(entry => entry.member_id === "human_self" && entry.seen_at === null));
  expect((await request.post(`${mock}/test/mailbox`, {data: {history, inbox: {messages: unseen, has_more: false,
    next_after_sequence: 200, unseen_total: unseen.length, unseen_urgent: 0}}})).ok()).toBe(true);
}
async function load(page: Page) { await openPaired(page); await expectPageConnected(page); }
async function channels(page: Page) {
  const button = page.getByRole("button", {name: "Channels", exact: true});
  if (await button.isVisible() && await button.getAttribute("aria-expanded") !== "true") await button.click();
}
async function channel(page: Page, name: string) {
  await channels(page);
  await page.locator(".channel-button").filter({hasText: new RegExp(`^(?:#\\s*)?${name}$`)}).click();
}
function seenRequests(page: Page) {
  const calls: string[][] = [];
  page.on("request", request => {
    if (request.method() === "POST" && new URL(request.url()).pathname.endsWith("/api/v1/members/human_self/inbox:seen"))
      calls.push(request.postDataJSON().ids);
  });
  return calls;
}
// actual row/scroller geometry, including folded rows.
async function passTop(page: Page, id: string) {
  await page.bringToFront();
  await row(page, id).evaluate(element => {
    const scroller = document.querySelector<HTMLElement>("#message-scroller")!;
    const article = element.querySelector("article")!;
    scroller.scrollTop += article.getBoundingClientRect().top - scroller.getBoundingClientRect().top + 4;
    scroller.dispatchEvent(new Event("scroll"));
  });
  expect(await page.evaluate(() => document.visibilityState === "visible" && document.hasFocus())).toBe(true);
}
async function visibility(page: Page, value: "visible" | "hidden") {
  await page.evaluate(value => {
    Object.defineProperty(document, "visibilityState", {configurable: true, get: () => value});
    document.dispatchEvent(new Event("visibilitychange"));
  }, value);
}
test.beforeEach(async ({request}) => {
  expect((await request.post(`${mock}/test/reset`)).ok()).toBe(true);
  expect((await request.post(`${mock}/test/seed-demo`)).ok()).toBe(true);
});
test.afterEach(async ({request}) => { expect((await request.post(`${mock}/test/reset`)).ok()).toBe(true); });
test.use({locale: "en-GB", timezoneId: "UTC"});

test("every recipient has an ordered main label and independent badge", async ({page, request}) => {
  const ids = ["receipt_removed", "receipt_replied", "receipt_seen_due", "receipt_sent_due", "receipt_seen", "receipt_sent", "receipt_withdrawn"];
  const snapshot = await (await request.get(`${mock}/test/snapshot`)).json();
  const template = snapshot.members.find((item: {id: string}) => item.id === "mem_codex");
  const members = ids.map(id => ({...template, id, display_name: id, membership: id === ids[0] ? "dismissed" : "active"}));
  snapshot.members.push(...members.slice(1)); snapshot.live.members.push(...members.slice(1));
  await request.post(`${mock}/test/snapshot`, {data: snapshot});
  let retainedReads = 0;
  await page.route(url => url.pathname.endsWith(`/api/v1/members/${ids[0]}`), route => {
    retainedReads++; return route.fulfill({json: members[0]});
  });
  const states = [receipt(ids[0], at, "replied"), receipt(ids[1], null, "replied"), receipt(ids[2], at, "reminded"),
    receipt(ids[3], null, "notified"), receipt(ids[4], at), receipt(ids[5]), receipt(ids[6], null, "reminded")];
  await seed(request, [message("msg_receipt_table", {sender_member_id: "human_self", recipient_member_ids: ids, read_state: states,
    reply_by: "2099-01-01T00:00:00Z", question_batch: {state: "withdrawn", answerer_member_id: ids[6], sequence: 200, answers: null,
      closed_by_member_id: "human_self", closed_at: at, reply_status: null, reply_message_id: null,
      questions: [{id: "q1", prompt: "Choose", choices: [{id: "yes", label: "Yes"}], multi_select: false}]}})]);
  await load(page);
  await expect.poll(() => retainedReads).toBeGreaterThan(0);
  const list = await receiptList(page, row(page, "msg_receipt_table"));
  await expect(list.locator(".receipt-name")).toHaveText(ids);
  const labels = ["Removed", "Replied", "Seen", "Sent", "Seen", "Sent", "Sent"];
  for (let i = 0; i < ids.length; i++) {
    const item = list.locator("li").nth(i);
    await expect(item.locator(".receipt-when")).toHaveText(new RegExp(`^${labels[i]}${[1,2,4].includes(i) ? " · " : "$"}`));
    await expect(item.getByText("Overdue", {exact: true})).toHaveCount([2,3].includes(i) ? 1 : 0);
    await expect(item.getByText("Withdrawn", {exact: true})).toHaveCount(i === 6 ? 1 : 0);
    await expect(item.locator("time")).toHaveCount([1,2,4].includes(i) ? 1 : 0);
    if ([1,2,4].includes(i)) await expect(item.locator("time")).toHaveAttribute("datetime", new Date(at).toISOString());
  }
  await expect(row(page, "msg_receipt_table").locator(".read-closed")).toHaveText(`${ids[0]}: Removed`);
});

test("a dismissed question set shows Dismissed on its answerer, which wins over Overdue", async ({page, request}) => {
  const ids = ["receipt_dismissed_answerer", "receipt_other"];
  const snapshot = await (await request.get(`${mock}/test/snapshot`)).json();
  const template = snapshot.members.find((item: {id: string}) => item.id === "mem_codex");
  const members = ids.map(id => ({...template, id, display_name: id, membership: "active"}));
  snapshot.members.push(...members); snapshot.live.members.push(...members);
  await request.post(`${mock}/test/snapshot`, {data: snapshot});
  await seed(request, [message("msg_receipt_dismissed", {sender_member_id: "human_self", recipient_member_ids: ids,
    read_state: [receipt(ids[0], null, "reminded"), receipt(ids[1], at)], reply_by: "2099-01-01T00:00:00Z",
    question_batch: {state: "dismissed", answerer_member_id: ids[0], sequence: 200, answers: null, closed_by_member_id: ids[0], closed_at: at,
      reply_status: null, reply_message_id: null, questions: [{id: "q1", prompt: "Choose", choices: [{id: "yes", label: "Yes"}], multi_select: false}]}})]);
  await load(page);
  const list = await receiptList(page, row(page, "msg_receipt_dismissed"));
  await expect(list.locator(".receipt-name")).toHaveText(ids);
  const answerer = list.locator("li").nth(0);
  await expect(answerer.getByText("Dismissed", {exact: true})).toHaveCount(1);
  await expect(answerer.getByText("Overdue", {exact: true})).toHaveCount(0);
  await expect(answerer.getByText("Withdrawn", {exact: true})).toHaveCount(0);
  await expect(list.locator("li").nth(1).getByText("Dismissed", {exact: true})).toHaveCount(0);
});

for (const count of [0, 1, 3]) test(`footer counts ${count} seen, excludes Sent, adds overdue, opens the device list`, async ({page, request}, info) => {
  const ids = ["mem_codex", "mem_claude", "human_peer", "human_self"];
  // Three seen-count arms plus an unseen overdue agent.
  const snapshot = await (await request.get(`${mock}/test/snapshot`)).json();
  const extra = {...snapshot.members.find((item: {id: string}) => item.id === "mem_codex"), id: "receipt_extra", display_name: "Extra"};
  snapshot.members.push(extra); snapshot.live.members.push(extra);
  await request.post(`${mock}/test/snapshot`, {data: snapshot});
  await request.post(`${mock}/test/mailbox`, {data: {history: [message("msg_receipt_summary", {sender_member_id: "human_self", reply_by: "2099-01-01T00:00:00Z",
    recipient_member_ids: [...ids.slice(0,3), "receipt_extra"], read_state: [...ids.slice(0,3).map((id, i) => receipt(id, i < count ? at : null)), receipt("receipt_extra", null, "notified")]})],
    inbox: {messages: [], has_more: false, next_after_sequence: 200, unseen_total: 0, unseen_urgent: 0}}});
  await load(page);
  const summary = count === 0 ? "Sent" : count === 1 ? "Seen by Codex 01a0b89d" : "Seen by 3";
  const target = row(page, "msg_receipt_summary"), trigger = receiptsTrigger(target);
  await expect(trigger).toHaveText(`${summary} · 1 overdue`);
  await expect(trigger).toHaveAccessibleName(`${summary} · 1 overdue; show who`);
  await expect(trigger.locator(".avatar-stack > *")).toHaveCount(Math.min(3, count));
  await trigger.click();
  const dialog = page.getByRole("dialog", {name: info.project.name === "phone" ? "Seen by" : "Who has seen this message", exact: true});
  await expect(dialog).toBeVisible(); await expect(dialog.locator(".receipt-list li")).toHaveCount(4);
  await page.keyboard.press("Escape"); await expect(trigger).toBeFocused();
});

test("a row at the top stays unread until its top passes the scroller", async ({page, request}) => {
  await seed(request, [message("msg_receipt_scroll", {accepted_sequence: 160}),
    ...Array.from({length: 20}, (_, index) => message(`msg_receipt_space_${index}`, {accepted_sequence: 161 + index, read_state: [receipt("human_self", at)]}))]);
  const calls = seenRequests(page); await load(page);
  await row(page, "msg_receipt_scroll").scrollIntoViewIfNeeded();
  await page.waitForTimeout(1200); expect(calls.flat()).not.toContain("msg_receipt_scroll");
  await passTop(page, "msg_receipt_scroll");
  await expect.poll(() => calls.flat().filter(id => id === "msg_receipt_scroll").length, {timeout: 950}).toBe(1);
});

test("latest bottom marks Seen without dwell exactly once", async ({page, request}) => {
  await seed(request, [message("msg_receipt_once")]); const calls = seenRequests(page); await load(page);
  await expect.poll(() => calls.flat().filter(id => id === "msg_receipt_once").length, {timeout: 950}).toBe(1);
  await page.waitForTimeout(1200); expect(calls.flat().filter(id => id === "msg_receipt_once")).toHaveLength(1);
});

for (const pause of ["hidden", "blurred"] as const) test(`${pause} prevents Seen and resume checks immediately`, async ({page, request}) => {
  await seed(request, [message("msg_receipt_pause")]);
  if (pause === "hidden") await page.addInitScript(() => Object.defineProperty(document, "visibilityState", {configurable: true, get: () => "hidden"}));
  else await page.addInitScript(() => {Object.defineProperty(document, "hasFocus", {configurable: true, value: () => false});});
  const calls = seenRequests(page); await load(page); await page.waitForTimeout(2000);
  expect(calls.flat()).not.toContain("msg_receipt_pause");
  if (pause === "hidden") await visibility(page, "visible");
  else await page.evaluate(() => {Object.defineProperty(document, "hasFocus", {configurable: true, value: () => true}); window.dispatchEvent(new Event("focus"));});
  await expect.poll(() => calls.flat().filter(id => id === "msg_receipt_pause").length, {timeout: 950}).toBe(1);
});

test("a folded body counts at the latest bottom without expansion", async ({page, request}) => {
  await seed(request, [message("msg_receipt_fold", {content: {format: "text/plain", text: "Long body line\n".repeat(120)}})]);
  const calls = seenRequests(page); await load(page);
  await expect(row(page, "msg_receipt_fold").getByRole("button", {name: "Show more", exact: true})).toBeVisible();
  await expect.poll(() => calls.flat().filter(id => id === "msg_receipt_fold").length, {timeout: 950}).toBe(1);
  await expect(row(page, "msg_receipt_fold").getByRole("button", {name: "Show more", exact: true})).toBeVisible();
});

test("an expanded tall body counts when its top passes, without reaching its end", async ({page, request}) => {
  await page.addInitScript(() => Object.defineProperty(document, "hasFocus", {configurable: true, value: () => false}));
  await seed(request, [message("msg_receipt_tall", {content: {format: "text/plain", text: "Tall body line\n".repeat(160)}})]);
  const calls = seenRequests(page); await load(page);
  await row(page, "msg_receipt_tall").getByRole("button", {name: "Show more", exact: true}).click();
  // A reader at the latest bottom stays pinned there after the body grows, until a person's scroll.
  // Place the row's top on the scroller's top edge with real wheel input, not a programmatic scrollTop the pin would undo.
  const scroller = page.locator("#message-scroller"), box = (await scroller.boundingBox())!;
  const metrics = () => scroller.evaluate(element => ({top: element.scrollTop, height: element.scrollHeight}));
  await expect.poll(async () => { const before = await metrics(); await page.waitForTimeout(200); const after = await metrics(); return before.top === after.top && before.height === after.height; }).toBe(true);
  await page.mouse.move(box.x + box.width / 2, box.y + box.height / 2);
  await page.mouse.wheel(0, -100000);
  await expect.poll(async () => (await metrics()).top).toBe(0);
  const offset = async () => (await row(page, "msg_receipt_tall").locator("article").boundingBox())!.y - box.y;
  await page.mouse.wheel(0, Math.round(await offset()));
  await expect.poll(async () => Math.abs(await offset())).toBeLessThanOrEqual(1);
  expect((await row(page, "msg_receipt_tall").boundingBox())!.height).toBeGreaterThan(page.viewportSize()!.height);
  await page.evaluate(() => {Object.defineProperty(document, "hasFocus", {configurable: true, value: () => true}); window.dispatchEvent(new Event("focus"));});
  await page.waitForTimeout(1200); expect(calls.flat()).not.toContain("msg_receipt_tall");
  await passTop(page, "msg_receipt_tall");
  const body = (await row(page, "msg_receipt_tall").boundingBox())!, view = (await page.locator("#message-scroller").boundingBox())!;
  expect(body.y + body.height).toBeGreaterThan(view.y + view.height);
  await expect.poll(() => calls.flat().filter(id => id === "msg_receipt_tall").length, {timeout: 950}).toBe(1);
});

test("For you preview for three seconds never writes Seen", async ({page, request}) => {
  await seed(request, [message("msg_receipt_cross", {channel_id: "chn_ops"})]);
  const calls = seenRequests(page); await load(page); await channels(page);
  await page.getByRole("button", {name: "For you", exact: true}).click();
  await expect(page.locator('[data-for-you-id="msg_receipt_cross"]')).toBeVisible();
  await page.waitForTimeout(3000); expect(calls.flat()).not.toContain("msg_receipt_cross");
});

test("reconnect and refetch while not attending never write Seen", async ({page, request}) => {
  await page.addInitScript(() => Object.defineProperty(document, "hasFocus", {configurable: true, value: () => false}));
  await seed(request, [message("msg_receipt_reconnect", {content: {format: "text/plain", text: "Folded reconnect\n".repeat(120)}})]);
  const calls = seenRequests(page); await load(page);
  expect(calls.flat()).not.toContain("msg_receipt_reconnect");
  await request.post(`${mock}/test/core-down`);
  await expect(page.locator(".connection")).not.toHaveAttribute("data-state", "connected");
  await request.post(`${mock}/test/core-up`);
  await expectPageConnected(page); await page.waitForTimeout(1500);
  expect(calls.flat()).not.toContain("msg_receipt_reconnect");
});

test("unavailable reply original uses the single reference text", async ({page, request}) => {
  await seed(request, [message("msg_receipt_reply", {reply_to_message_id: "msg_receipt_missing"})]);
  let reads = 0;
  await page.route(url => batchReadsMessage(url, "msg_receipt_missing"), route => {
    reads++; return route.fulfill({status: 200, json: {messages: [], missing_message_ids: ["msg_receipt_missing"]}});
  });
  await load(page); await expect.poll(() => reads).toBeGreaterThan(0);
  await expect(row(page, "msg_receipt_reply").locator(".reply-quote")).toContainText("The original message isn't available.");
});

for (const missing of [false, true]) test(`Teamup mail original ${missing ? "404 replaces link" : "opens exact channel and message"}`, async ({page, request}) => {
  const original = message("msg_receipt_original", {channel_id: "chn_ops", read_state: [receipt("human_self", at)]});
  await seed(request, [original, message("msg_receipt_mail", {channel_id: "chn_receipt_mail", sender_member_id: "mem_receipt_system", sender_label: "Teamup", regarding_message_id: original.id})], true);
  let reads = 0;
  await page.route(url => url.pathname.endsWith(`/api/v1/messages/${original.id}`), async route => {
    reads++; if (missing) return route.fulfill({status: 404, json: {error: {code: "not_found", message: "Not found."}}});
    return route.continue();
  });
  await load(page); await channel(page, "Teamup");
  const mail = row(page, "msg_receipt_mail");
  await mail.getByRole("button", {name: "Open the message", exact: true}).click();
  await expect.poll(() => reads).toBeGreaterThan(0);
  if (missing) { await expect(mail).toContainText("The original message isn't available."); await expect(mail.getByRole("button", {name: "Open the message", exact: true})).toHaveCount(0); }
  else {await expect(page.locator("#messages-heading")).toHaveText("# ops"); await expect(row(page, original.id)).toBeInViewport(); await expect(row(page, original.id).locator("article")).toBeFocused();}
});

test("Teamup has its unread name, closed composer and described disabled reply actions", async ({page, request}) => {
  await seed(request, [message("msg_receipt_mail", {channel_id: "chn_receipt_mail", sender_member_id: "mem_receipt_system", sender_label: "Teamup"})], true);
  await load(page); await channels(page);
  await expect(page.getByRole("button", {name: "Jump to first unread in Teamup: 1 unread messages", exact: true})).toBeVisible();
  await channel(page, "Teamup");
  await expect(page.locator("form.composer")).toHaveCount(0);
  await expect(page.locator("p.composer-closed")).toHaveAttribute("role", "note");
  await expect(page.locator("p.composer-closed")).toHaveText(refusal);
  const mail = row(page, "msg_receipt_mail");
  if (await touchDevice(page)) await mail.getByRole("button", {name: "Message actions", exact: true}).click(); else await mail.hover();
  for (const name of ["Reply", "Reply all"]) {
    const action = await touchDevice(page) ? page.getByRole("dialog", {name: "Message actions", exact: true}).getByRole("button", {name, exact: true}) : mail.getByRole("button", {name, exact: true});
    await expect(action).toBeDisabled(); await expect(action).toHaveAccessibleDescription(refusal);
  }
});

test("Low badge remains and pre-landing wake copy is gone from UI", async ({page, request}) => {
  await seed(request, [message("msg_receipt_low", {priority: "low"})]); await load(page);
  await expect(row(page, "msg_receipt_low").getByText("Low", {exact: true})).toBeVisible();
  await expect(row(page, "msg_receipt_low")).not.toContainText("Shown on your next read or wake.");

});

for (const delays of [[60000,1800000], [0,0], [1001,61000], [60000,-1], [null,null]] as const) test(`Priority descriptions use running delays ${delays}`, async ({page, request}) => {
  await seed(request, [message("msg_receipt_priority", {read_state: [receipt("human_self", at)]})]);
  let reads = 0;
  await page.route(url => url.pathname.endsWith("/api/v1/config"), async route => {
    reads++; if (delays[0] === null) return route.fulfill({status: 500, json: {error: {code: "internal", message: "Config unavailable."}}});
    const response = await route.fetch(), body = await response.json();
    const entries = ["normal_delay_ms", "low_delay_ms"].map((key, i) => ({key, running: delays[i], saved: 777, default: 888, start_only: false, applies_at_next_start: false, meaning: "Fixture delay"}));
    return route.fulfill({response, json: {...body, entries: [...body.entries.filter((entry: {key: string}) => !entries.some(item => item.key === entry.key)), ...entries]}});
  });
  await load(page); await expect.poll(() => reads).toBeGreaterThan(0);
  const duration = (ms: number) => ms % 60000 === 0 ? `${ms / 60000} minute${ms === 60000 ? "" : "s"}` : `${Math.ceil(ms / 1000)} second${Math.ceil(ms / 1000) === 1 ? "" : "s"}`;
  const normal = (ms: number | null) => ms === null ? "Arrives after a short wait." : ms === 0 ? "Arrives now." : `Arrives in about ${duration(ms)}; an agent in the middle of a task gets it when the task ends.`;
  const copy = {urgent: "Arrives now, even mid-task.", normal: normal(delays[0]), low: delays[1] === -1 ? "Arrives only with other messages." : normal(delays[1])};
  const description = (["urgent", "normal", "low"] as const).map(priority => `${priority[0].toUpperCase()}${priority.slice(1)}: ${copy[priority]}`).join("\n");
  for (const priority of ["urgent", "normal", "low"] as const) {
    const field = page.getByRole("combobox", {name: "Priority", exact: true}); await field.selectOption(priority);
    await expect(field).toHaveAccessibleDescription(description);
    await expect(page.locator(".priority-field")).toHaveAttribute("data-tooltip", description);
  }
});


test("opening an unavailable For you item reports the direct-open text", async ({page, request}) => {
  await seed(request, [message("msg_receipt_missing_open", {channel_id: "chn_ops"})]);
  let reads = 0;
  await page.route(url => url.pathname.endsWith("/api/v1/messages/msg_receipt_missing_open"), route => {
    reads++; return route.fulfill({status: 404, json: {error: {code: "not_found", message: "Not found."}}});
  });
  await load(page); await channels(page); await page.getByRole("button", {name: "For you", exact: true}).click();
  await page.locator('[data-for-you-id="msg_receipt_missing_open"] button').click();
  await expect.poll(() => reads).toBe(1);
  await expect(page.getByRole("alert").filter({hasText: "This message isn't available."})).toBeVisible();
  await expect(page.locator("#messages-heading")).toHaveText("For you");
});

test("pending recipient lookup never flashes and a finished failure falls back to its ID", async ({page, request}) => {
  const id = "mem_receipt_unknown";
  await seed(request, [message("msg_receipt_unknown", {sender_member_id: "human_self", recipient_member_ids: [id], read_state: [receipt(id)]})]);
  let release!: () => void; const held = new Promise<void>(resolve => {release = resolve;});
  let reads = 0, fail = true;
  const snapshot = await (await request.get(`${mock}/test/snapshot`)).json();
  const member = {...snapshot.members.find((entry: {id: string}) => entry.id === "mem_codex"), id, display_name: "Recovered recipient"};
  await page.route(url => url.pathname.endsWith(`/api/v1/members/${id}`), async route => {
    reads++; await held;
    return fail ? route.fulfill({status: 503, json: {error: {code: "unavailable", message: "Temporarily unavailable."}}}) : route.fulfill({json: member});
  });
  try {
    await load(page); await expect.poll(() => reads).toBe(1);
    await expect(row(page, "msg_receipt_unknown").locator(".read-state")).toHaveCount(0);
    release();
    await expect(receiptsTrigger(row(page, "msg_receipt_unknown"))).toHaveAccessibleName("Sent; show who");
    let list = await receiptList(page, row(page, "msg_receipt_unknown"));
    await expect(list.locator(".receipt-name")).toHaveText(id);
    await expect(list.locator(".receipt-when")).toHaveText("Sent");
    await expect(row(page, "msg_receipt_unknown").locator(".read-closed")).toHaveCount(0);
    await page.keyboard.press("Escape");
    fail = false; snapshot.through_sequence++;
    await request.post(`${mock}/test/snapshot`, {data: snapshot});
    await expect.poll(() => reads).toBe(2);
    list = await receiptList(page, row(page, "msg_receipt_unknown"));
    await expect(list.locator(".receipt-name")).toHaveText("Recovered recipient");
  } finally {release();}
});

// f89c9da: independent acceptance oracles for product round 2.
for (const leave of [false, true]) test(`late inbox ${leave ? "cannot capture after leaving the channel" : "captures the entered channel before Seen"}`, async ({page, request}) => {
  const target = message("msg_receipt_late_unread", {accepted_sequence: 160});
  await seed(request, [target, ...Array.from({length: 39}, (_, i) => message(`msg_receipt_late_space_${i}`, {
    accepted_sequence: 161 + i, read_state: [receipt("human_self", at)],
  }))]);
  let first = true, answered = false;
  let release!: () => void; const held = new Promise<void>(done => { release = done; });
  await page.route(url => url.pathname.endsWith("/api/v1/members/human_self/unread"), async route => {
    if (!first) return route.continue();
    first = false;
    const response = await route.fetch();
    await held;
    await route.fulfill({response}); answered = true;
  });
  const calls = seenRequests(page);
  await load(page);
  expect(answered, "set-up: the summary stays held until the journey is armed").toBe(false);
  if (leave) await channel(page, "ops");
  release();
  await expect.poll(() => answered, {timeout: 5000}).toBe(true);
  if (leave) {
    await expect(page.locator("#messages-heading")).toHaveText("# ops");
    await expect(page.getByRole("button", {name: /^Jump to first unread:/})).toHaveCount(0);
  } else {
    // Rulings : a late capture with a first unread and no scroll since entering opens the channel there, which
    // consumes the bar; the target is as high as the history allows and still unread.
    await firstUnreadPlacement(page, target.id, "msg_receipt_late_space_38", {fillsViewport: true});
    await expect(page.getByRole("button", {name: /^Jump to first unread:/})).toHaveCount(0);
  }
  expect(calls.flat()).not.toContain(target.id);
});

// Ruling 2 : when the person scrolled before the capture arrived, the bar is offered instead of opening there. Nothing is Seen
// until the capture; reading then resumes, so the row the person scrolled past may be read afterwards.
test("a person's scroll before the late capture offers the bar and reads nothing before the capture", async ({page, request}) => {
  const target = message("msg_receipt_late_unread", {accepted_sequence: 160});
  await seed(request, [target, ...Array.from({length: 39}, (_, i) => message(`msg_receipt_late_space_${i}`, {
    accepted_sequence: 161 + i, read_state: [receipt("human_self", at)],
  }))]);
  const calls = seenRequests(page);
  let first = true, answered = false, seenBeforeCapture = -1;
  let release!: () => void; const held = new Promise<void>(done => { release = done; });
  await page.route(url => url.pathname.endsWith("/api/v1/members/human_self/unread"), async route => {
    if (!first) return route.continue();
    first = false;
    const response = await route.fetch();
    await held;
    seenBeforeCapture = calls.flat().length;
    await route.fulfill({response}); answered = true;
  });
  await load(page);
  const scroller = page.locator("#message-scroller"), box = (await scroller.boundingBox())!;
  expect(answered, "set-up: the summary must still be held when the person scrolls").toBe(false);
  await page.mouse.move(box.x + box.width / 2, box.y + box.height / 2);
  await page.mouse.wheel(0, -300);
  release();
  await expect.poll(() => answered, {timeout: 5000}).toBe(true);
  await expect(page.getByRole("button", {name: "Jump to first unread: 1 unread message", exact: true})).toBeVisible();
  expect(seenBeforeCapture).toBe(0);
  // The capture offers the bar and doesn't open there: the target is not at the top of the scroller.
  if (await row(page, target.id).count()) {
    const offset = (await row(page, target.id).locator("article").boundingBox())!.y - box.y;
    expect(Math.abs(offset)).toBeGreaterThan(40);
  }
  // Reading resumed: the row the person scrolled past is Seen.
  await expect.poll(() => calls.flat()).toContain(target.id);
});

// A click on a message is not a scroll: the late capture still opens at the first unread.
test("a click on a message before the late capture still opens at the first unread", async ({page, request}) => {
  const target = message("msg_receipt_late_unread", {accepted_sequence: 160});
  await seed(request, [target, ...Array.from({length: 39}, (_, i) => message(`msg_receipt_late_space_${i}`, {
    accepted_sequence: 161 + i, read_state: [receipt("human_self", at)],
  }))]);
  let first = true, answered = false;
  let release!: () => void; const held = new Promise<void>(done => { release = done; });
  await page.route(url => url.pathname.endsWith("/api/v1/members/human_self/unread"), async route => {
    if (!first) return route.continue();
    first = false;
    const response = await route.fetch();
    await held;
    await route.fulfill({response}); answered = true;
  });
  const calls = seenRequests(page);
  await load(page);
  await expect(row(page, "msg_receipt_late_space_30")).toHaveCount(1);
  expect(answered, "set-up: the summary must still be held when the person clicks").toBe(false);
  await row(page, "msg_receipt_late_space_30").locator("article").click();
  release();
  await expect.poll(() => answered, {timeout: 5000}).toBe(true);
  await firstUnreadPlacement(page, target.id, "msg_receipt_late_space_38", {fillsViewport: true});
  await expect(page.getByRole("button", {name: /^Jump to first unread:/})).toHaveCount(0);
  expect(calls.flat()).not.toContain(target.id);
});

for (const arm of ["a-network-then-save", "b-refused-then-save", "c-refused-again", "d-real-outage"] as const)
  test(`${arm} automatically resends only unsaved read marks`, async ({page, request}) => {
    const id = `msg_receipt_resend_${arm}`;
    await page.addInitScript(() => Object.defineProperty(document, "hasFocus", {configurable: true, value: () => false}));
    await seed(request, [message(id)]);
    // Record every notice transition, including a notice that appears only briefly.
    await page.addInitScript(() => {
      const observed: string[] = [];
      (window as unknown as {w5Notices: string[]}).w5Notices = observed;
      new MutationObserver(() => {
        const text = [...document.querySelectorAll(".ui-notice-stack")].map(node => node.textContent ?? "").join(" ");
        if (observed.at(-1) !== text) observed.push(text);
      }).observe(document, {childList: true, subtree: true, characterData: true});
    });
    let attempt = 0, reconnected = false;
    const sent: string[][] = [];
    await page.route(url => url.pathname.endsWith("/api/v1/members/human_self/inbox:seen"), async route => {
      const ids = route.request().postDataJSON().ids as string[];
      sent.push(ids); attempt++;
      if (arm === "d-real-outage") return route.continue();
      if (attempt === 1 && arm === "a-network-then-save") return route.abort("failed");
      if (attempt === 1 || arm === "c-refused-again") return route.fulfill({status: 500,
        json: {error: {code: "internal", message: "Controlled read-mark refusal"}}});
      expect(reconnected).toBe(true);
      return route.continue();
    });
    await load(page);
    if (arm === "d-real-outage") await request.post(`${mock}/test/core-down`);
    await page.evaluate(() => {Object.defineProperty(document, "hasFocus", {configurable: true, value: () => true}); window.dispatchEvent(new Event("focus"));});
    await expect.poll(() => attempt, {timeout: 5000}).toBe(1);
    const notice = page.getByText("Couldn't save your read marks.", {exact: true});
    if (arm === "a-network-then-save" || arm === "d-real-outage") await expect(notice).toHaveCount(0);
    else {
      await expect(notice).toBeVisible();
      await expect(page.locator(".ui-notice-stack").getByRole("button", {name: "Try again", exact: true})).toBeVisible();
    }
    if (arm !== "d-real-outage") await request.post(`${mock}/test/core-down`);
    await expect(page.locator(".connection")).not.toHaveAttribute("data-state", "connected");
    if (arm === "d-real-outage") await expect(page.locator(".ui-notice-stack .ui-alert")).toHaveCount(1);
    reconnected = true;
    await request.post(`${mock}/test/core-up`);
    await expectPageConnected(page);
    await expect.poll(() => sent.slice(1).filter(ids => ids.includes(id)).length, {timeout: 3000}).toBe(1);
    if (arm === "c-refused-again") {
      await expect(notice).toBeVisible();
      await expect(page.locator(".ui-notice-stack").getByRole("button", {name: "Try again", exact: true})).toBeVisible();
    } else await expect(notice).toHaveCount(0);
    const transitions = await page.evaluate(() => (window as unknown as {w5Notices: string[]}).w5Notices);
    expect(transitions.some(text => text.includes("Trying again…"))).toBe(false);
    if (arm === "a-network-then-save" || arm === "d-real-outage") expect(transitions.some(text => text.includes("Couldn't save your read marks."))).toBe(false);
    expect(sent.every(ids => ids.length === 1 && ids[0] === id)).toBe(true);
  });
