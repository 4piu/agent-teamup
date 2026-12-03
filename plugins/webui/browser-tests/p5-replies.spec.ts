import {readMessageEnd} from "./seen-helpers";
import {readFileSync} from "node:fs";
import {expect, test, type APIRequestContext, type Page} from "./csp-test";
import {openPaired, expectPageConnected} from "./auth-helpers";
import {receiptList, touchDevice} from "./message-actions";
import {batchReadsMessage} from "./message-batch-route";

// P5-2, dev-notes 85af829: R-28/R-29/R-40 and interfaces/p5.yaml.
// These are fail-first presentation tests, not real-server acceptance.
const mock = `http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}`;
const now = "2026-10-30T12:00:00Z";
const past = "2026-10-30T11:00:00Z";
const future = "2026-10-30T13:00:00Z";
const privateID = "chn_p5_private";
const mailID = "msg_p5_teamup_mail";
const refusal = "Messages from Teamup can't be answered.";
type ReplyState = null | "reminded" | "notified" | "replied";
// W5-1: Overdue shows only on a row whose owes_reply is true: an agent recipient
// of a message that carries a deadline. Every other row says false.
const receipt = (memberID: string, state: ReplyState = null, seenAt: string | null = now, owes = false) => ({
  member_id: memberID, owes_reply: owes, seen_at: seenAt, reply_state: state, replied_at: state === "replied" ? now : null,
});
const message = (id: string, replyBy: string | null, state: ReplyState = null) => ({
  id, accepted_sequence: 199, sender_member_id: "human_self", channel_id: "chn_global",
  recipient_member_ids: ["mem_codex"], content: {format: "text/plain", text: `P5 request ${id}`},
  priority: "normal", reply_to_message_id: null, regarding_message_id: null,
  created_at: now, reply_by: replyBy, read_state: [receipt("mem_codex", state, now, replyBy !== null)], attachments: [],
});
const mail = () => ({
  ...message(mailID, null), accepted_sequence: 200, sender_member_id: "mem_p5_teamup",
  sender_label: "Teamup", channel_id: privateID, recipient_member_ids: ["human_self"],
  regarding_message_id: "msg_p5_original", read_state: [receipt("human_self", null, null)],
  content: {format: "text/plain", text: "No reply from Codex 01a0b89d by 11:00: Codex 01a0b89d is offline. Message: Return the review."},
});
type FixtureMessage = Omit<ReturnType<typeof message>, "regarding_message_id"> & {regarding_message_id: string | null};

async function seed(request: APIRequestContext, history: FixtureMessage[], privateMail = false) {
  expect((await request.post(`${mock}/test/reset`)).ok()).toBe(true);
  expect((await request.post(`${mock}/test/seed-demo`)).ok()).toBe(true);
  const snapshot = await (await request.get(`${mock}/test/snapshot`)).json();
  snapshot.channels = snapshot.channels.map((channel: object) => ({...channel, kind: "room"}));
  if (privateMail) {
    snapshot.channels.push({...snapshot.channels[0], id: privateID, name: "Teamup", global: false,
      kind: "private_mail", description: "Your Teamup mail"});
    snapshot.cohorts.push({channel_id: privateID, member_ids: ["human_self"]});
  }
  // Teamup is deliberately absent from members/live.members, as required by R-16.
  expect((await request.post(`${mock}/test/snapshot`, {data: snapshot})).ok()).toBe(true);
  const unseen = history.filter(item => item.read_state.some(entry => entry.member_id === "human_self" && entry.seen_at === null));
  expect((await request.post(`${mock}/test/mailbox`, {data: {history, inbox: {
    messages: unseen, has_more: false, next_after_sequence: unseen.at(-1)?.accepted_sequence ?? 0,
    unseen_total: unseen.length, unseen_urgent: 0,
  }}})).ok()).toBe(true);
}

async function load(page: Page, channelID = "chn_global", expectedIDs: string[] = []) {
  // Pause before navigation, so auth/page startup cannot consume a short deadline.
  await page.clock.install({time: new Date("2026-10-30T11:59:00Z")});
  await page.clock.pauseAt(new Date(now));
  await openPaired(page);
  await expectPageConnected(page);
  const cookie = (await page.context().cookies()).find(item => item.name === "teamup_fixture" && /^\/test-launch\/c\/[^/]+\/$/.test(item.path));
  expect(cookie, "paired locator cookie must be present before checking the fixture").toBeDefined();
  const response = await page.request.get(new URL(`${cookie!.path}api/v1/messages?channel_id=${channelID}&at_or_before_sequence=200&limit=40`, mock).href);
  expect(response.ok()).toBe(true);
  expect((await response.json()).messages.map((item: {id: string}) => item.id)).toEqual(expectedIDs);
}

async function openMail(page: Page) {
  const channelsButton = page.getByRole("button", {name: "Channels", exact: true});
  if (await channelsButton.isVisible()) await channelsButton.click();
  const channel = page.locator(".channel-button").filter({hasText: /^(?:#\s*)?Teamup$/});
  await expect(channel).toHaveCount(1);
  await channel.click();
  const row = page.locator(`[data-message-id="${mailID}"]`);
  await expect(row).toBeVisible();
  return row;
}

function requests(page: Page) {
  const calls: Array<{method: string; path: string; ids?: string[]}> = [];
  page.on("request", request => {
    const path = new URL(request.url()).pathname;
    if (!path.includes("/api/v1/")) return;
    calls.push({method: request.method(), path, ...(request.method() === "POST" ? {ids: request.postDataJSON()?.ids} : {})});
  });
  return calls;
}
const retired = (path: string) => /\/inbox:acknowledge$|\/inbox\/summary$|\/notices\/[^/]+$|\/room-actions$/.test(path);

async function seenDouble(page: Page) {
  const intercepted: string[][] = [];
  await page.route(url => url.pathname.endsWith("/api/v1/members/human_self/inbox:seen"), async route => {
    expect(route.request().method()).toBe("POST");
    const {ids} = route.request().postDataJSON() as {ids: string[]};
    await route.fulfill({json: {items: ids.map(id => ({id, state: "seen", seen_at: now}))}});
    intercepted.push(ids);
  });
  return intercepted;
}

test.use({locale: "en-GB", timezoneId: "UTC"});
test.afterEach(async ({request}) => { expect((await request.post(`${mock}/test/reset`)).ok()).toBe(true); });

test("P5 C-14 R-29: the person's Teamup channel opens their mail and fits", async ({page, request}, info) => {
  await seed(request, [mail()], true);
  await load(page, privateID, [mailID]);
  const row = await openMail(page);
  await expect(row).toContainText("No reply from Codex");
  await expect(page.locator("form.composer")).toHaveCount(0);
  await expect(page.locator("p.composer-closed[role=note]")).toHaveText(refusal);
  expect(await row.evaluate(element => element.scrollWidth - element.clientWidth)).toBeLessThanOrEqual(1);
  expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth)).toBeLessThanOrEqual(1);

});

test("P5 C-14 R-16/R-29: hidden system sender is labelled Teamup", async ({page, request}) => {
  await seed(request, [mail()], true);
  await load(page, privateID, [mailID]);
  const row = await openMail(page);
  await expect(row.locator(".sender")).toHaveText("Teamup");
  await expect(row.getByRole("article", {name: "Message from Teamup", exact: true})).toBeVisible();
});

test("P5 C-14 R-18/R-29: Teamup mail disables Reply and Reply all", async ({page, request}) => {
  await seed(request, [mail()], true);
  await load(page, privateID, [mailID]);
  const row = await openMail(page);
  if (await touchDevice(page)) {
    await row.getByRole("button", {name: "Message actions", exact: true}).click();
    for (const label of ["Reply", "Reply all"]) {
      const action = page.getByRole("dialog", {name: "Message actions", exact: true}).getByRole("button", {name: label, exact: true});
      await expect(action).toBeVisible();
      await expect(action).toBeDisabled();
      await expect(action).toHaveAccessibleDescription(refusal);
    }
  } else {
    await row.hover();
    await expect(row.getByRole("button", {name: "Reply", exact: true})).toBeDisabled();
    await expect(row.getByRole("button", {name: "Reply", exact: true})).toHaveAccessibleDescription(refusal);
    await expect(row.getByRole("button", {name: "Reply all", exact: true})).toBeDisabled();
    await expect(row.getByRole("button", {name: "Reply all", exact: true})).toHaveAccessibleDescription(refusal);
  }
});

test("P5 C-14 R-28: presenting an ordinary incoming message writes Seen without retired calls", async ({page, request}) => {
  const incoming = {...message("msg_p5_incoming", null), sender_member_id: "mem_codex", recipient_member_ids: ["human_self"],
    read_state: [receipt("human_self", null, null)]};
  await seed(request, [incoming]);
  const calls = requests(page);
  const intercepted = await seenDouble(page);
  await load(page, "chn_global", [incoming.id]);
  await expect(page.locator(`[data-message-id="${incoming.id}"]`)).toBeVisible();
  await readMessageEnd(page, page.locator(`#message-scroller li[data-message-id="${incoming.id}"]`), true);
  await expect.poll(() => calls.some(call => call.path.endsWith("/inbox:seen") && call.ids?.includes(incoming.id))).toBe(true);
  await expect.poll(() => intercepted.some(ids => ids.includes(incoming.id))).toBe(true);
  expect(calls.filter(call => retired(call.path))).toEqual([]);
});

test("P5 C-14 R-28/R-29: presenting Teamup mail writes Seen without retired calls", async ({page, request}) => {
  await seed(request, [mail()], true);
  const calls = requests(page);
  const intercepted = await seenDouble(page);
  await load(page, privateID, [mailID]);
  const row = await openMail(page);
  await readMessageEnd(page, row, true);
  await expect.poll(() => calls.some(call => call.path.endsWith("/inbox:seen") && call.ids?.includes(mailID))).toBe(true);
  await expect.poll(() => intercepted.some(ids => ids.includes(mailID))).toBe(true);
  expect(calls.filter(call => retired(call.path))).toEqual([]);
});

test("P5 C-14 R-18/R-29: a refused stale send displays the exact Teamup refusal", async ({page, request}) => {
  await seed(request, [message("msg_p5_send_context", null)]);
  // Fault injection at the send boundary represents a draft invalidated by the room.
  // The actual 409/teamup_mail response and its exact text come from interfaces/p5.yaml.
  let intercepted = 0;
  await page.route(url => url.pathname.endsWith("/api/v1/messages"), async route => {
    if (route.request().method() !== "POST") return route.continue();
    intercepted++;
    return route.fulfill({status: 409, json: {error: {code: "teamup_mail", message: refusal}}});
  });
  await load(page, "chn_global", ["msg_p5_send_context"]);
  await page.getByRole("textbox", {name: "Message", exact: true}).fill("Retained draft");
  const refused = page.waitForResponse(response => new URL(response.url()).pathname.endsWith("/api/v1/messages") && response.request().method() === "POST");
  await page.getByRole("button", {name: "Send message", exact: true}).click();
  const response = await refused;
  expect(intercepted).toBe(1);
  expect(response.status()).toBe(409);
  expect(await response.json()).toEqual({error: {code: "teamup_mail", message: refusal}});
  await expect(page.getByText(refusal, {exact: true})).toBeVisible({timeout: 1000});
  await expect(page.getByRole("textbox", {name: "Message", exact: true})).toHaveValue("Retained draft");
});

for (const [state, deadline, overdue] of [[null, past, false], ["reminded", future, true], ["notified", future, true], ["replied", past, false]] as const) {
  test(`P5 C-3 R-11/R-40: reply_state=${state} is ${overdue ? "Overdue" : "not Overdue"} despite browser clock`, async ({page, request}) => {
    const item = message("msg_p5_deadline", deadline, state);
    await seed(request, [item]);
    await load(page, "chn_global", [item.id]);
    const row = page.locator(`[data-message-id="${item.id}"]`);
    await expect(row.locator(".reply-deadline")).toContainText("Reply by");
    const list = await receiptList(page, row);
    if (overdue) { await expect(list.locator(".receipt-when")).toContainText("Seen"); await expect(list.getByText("Overdue", {exact: true})).toBeVisible(); }
    else await expect(list).not.toContainText("Overdue");
    if (state === "replied") await expect(list).toContainText("Replied");
  });
}

test("P5 C-3 R-40: passing reply_by locally cannot turn an open receipt Overdue", async ({page, request}) => {
  const item = message("msg_p5_clock", "2026-10-30T12:00:02Z");
  await seed(request, [item]);
  await load(page, "chn_global", [item.id]);
  expect(await page.evaluate(() => Date.now())).toBe(Date.parse(now));
  const row = page.locator(`[data-message-id="${item.id}"]`);
  const list = await receiptList(page, row);
  await expect(list).not.toContainText("Overdue");
  await page.clock.fastForward(3000);
  await expect(list).not.toContainText("Overdue");
});

test("P5 C-3 R-40: read-state events drive Overdue and a late reply clears it", async ({page, request}) => {
  const item = message("msg_p5_live_state", future);
  await seed(request, [item]);
  await load(page, "chn_global", [item.id]);
  const row = page.locator(`[data-message-id="${item.id}"]`);
  const list = await receiptList(page, row);
  await expect(list).not.toContainText("Overdue");
  const refreshed: Array<{ok: boolean; state: Promise<ReplyState>}> = [];
  page.on("response", response => {
    if (batchReadsMessage(new URL(response.url()), item.id)) {
      refreshed.push({ok: response.ok(), state: response.json().then(body => body.messages[0].read_state[0].reply_state)});
    }
  });
  for (const state of ["reminded", "notified", "replied"] as const) {
    const before = refreshed.length;
    expect((await request.post(`${mock}/test/update-read-state`, {data: {id: item.id, read_state: [receipt("mem_codex", state, now, true)]}})).ok()).toBe(true);
    // The page clock stays paused elsewhere (including the clock-crossing case).
    // Drive the existing 50 ms coalescer while allowing the SSE hint to arrive.
    await expect.poll(async () => { await page.clock.runFor(50); return refreshed.length; }).toBe(before + 1);
    expect(refreshed[before].ok).toBe(true);
    expect(await refreshed[before].state).toBe(state);
    if (state === "replied") {
      await expect(list).toContainText("Replied");
      await expect(list).not.toContainText("Overdue");
    } else await expect(list).toContainText("Overdue");
  }
});

test("P5 C-1 R-22/R-23/R-34/R-36: browser route allowlist admits Seen and removes retired routes", () => {
  const {allowed} = JSON.parse(readFileSync(new URL("../browser-route-allowlist.json", import.meta.url), "utf8"));
  expect.soft(allowed).toContainEqual(["POST", "/v1/members/{}/inbox:seen"]);
  for (const pair of [["POST", "/v1/members/{}/inbox:acknowledge"], ["GET", "/v1/members/{}/notices/{}"],
    ["GET", "/v1/members/{}/inbox/summary"], ["GET", "/v1/members/{}/room-actions"]]) {
    expect.soft(allowed).not.toContainEqual(pair);
  }
});
