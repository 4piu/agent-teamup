import {readToLatest} from "./readscroll-test-setup";
import {expect, test, type APIRequestContext, type Page} from "./csp-test";
import {openPaired} from "./auth-helpers";
import {arrive, expectConnected, mock, paint, readLog, rows, scroller, seedBusyRoom, type Seeded} from "./pagescale-helpers";
import {topAligned} from "./readscroll-fixture";
import {reachMessage, windowCount} from "./conversation-window";

// Spec PAGESCALE acceptance A-3..A-6 (page.md MB-11 window, PS-1..PS-6, PS-9).
// The soak cases A-1, A-2 and A-7 are in pagescale-soak.spec.ts. Desktop only:
// the rules are about the message list, not the width.
const WINDOW = 300;
const jump = (page: Page, text: string | RegExp) => page.getByRole("button", {name: text});
const newer = (page: Page) => page.getByRole("button", {name: "Load newer messages", exact: true});

test.afterEach(async ({request}) => { await request.post(`${mock}/test/reset`); });

async function bulk(request: APIRequestContext, room: Seeded, count: number, extra: Record<string, unknown> = {}, start = 1, channel = "chn_global", prefix = "bulk") {
  const answer = await request.post(`${mock}/test/bulk-append`, {data: {channel_id: channel, count, start, prefix, sender: room.agents[0], recipients: [], markdown: true, ...extra}});
  expect(answer.ok(), "setup: bulk history").toBe(true);
}
const rowOf = (page: Page, n: number, prefix = "bulk") => page.locator(`#message-scroller li[data-message-id="msg_${prefix}_${n}"]`);
/** Top of a row inside the scroller, in px: where the reader's eye is. */
const offset = (page: Page, id: string) => page.evaluate(id => {
  const row = document.querySelector(`#message-scroller li[data-message-id="${id}"]`), box = document.querySelector("#message-scroller");
  return row && box ? row.getBoundingClientRect().top - box.getBoundingClientRect().top : null;
}, id);

/** Scrolls to older pages until the wanted virtual row is mounted. Asserts the loaded window at every step. */
async function loadOlderUntil(page: Page, wanted: () => ReturnType<Page["locator"]>, limit = 40) {
  for (let step = 0; step < limit; step++) {
    if (await wanted().count()) return;
    // Establish a position just inside the virtual history-autoload
    // threshold. Starting at zero makes an upward wheel a native no-op, so
    // the hook cannot observe movement toward older history.
    await scroller(page).evaluate(element => {
      element.scrollTop = Math.min(48, Math.max(0, element.scrollHeight - element.clientHeight));
      element.dispatchEvent(new Event("scroll"));
    });
    await paint(page);
    const response = page.waitForResponse(reply => {
      const url = new URL(reply.url());
      return url.pathname.endsWith("/api/v1/messages") && url.searchParams.has("at_or_before_sequence") && reply.request().method() === "GET";
    });
    await scroller(page).hover();
    await page.mouse.wheel(0, -120);
    const body = await (await response).json() as {messages: Array<{id: string}>};
    expect(body.messages.length, "an older page arrives").toBeGreaterThan(0);
    await paint(page);
    expect.soft(await windowCount(page), `at most ${WINDOW} messages in the window after older page ${step + 1} (PS-1)`).toBeLessThanOrEqual(WINDOW);
  }
  throw new Error("setup: the wanted message never came from Load older messages");
}

async function open(page: Page, request: APIRequestContext, total: number, read = false) {
  const room = await seedBusyRoom(request);
  await bulk(request, room, total, read ? {unseen_for_human: [], clear: true} : {});
  await openPaired(page);
  await expectConnected(page);
  await expect(rows(page).first()).toBeVisible();
  return room;
}

test("A-3 320 messages, scrolled up to the 10th, then 30 live arrivals: the reader stays put, newer pages load on demand within the window", async ({page, request}) => {
  test.setTimeout(120_000);
  const room = await open(page, request, 320);
  // This message is already in A-3's loaded window; reach its virtual row
  // without asking the room for history beyond that window.
  const anchor = await reachMessage(page, "msg_bulk_10");
  await anchor.scrollIntoViewIfNeeded();
  await paint(page);
  const before = (await offset(page, "msg_bulk_10"))!;
  const ids: string[] = [];
  for (let i = 0; i < 30; i++) ids.push((await arrive(request, room, 1000 + i, {channel_id: "chn_global", recipient_member_ids: []})).id);
  await expect(jump(page, "Jump to latest: 30 new messages")).toBeVisible({timeout: 15_000});
  await paint(page);
  expect.soft(await offset(page, "msg_bulk_10"), "the message being read and its offset don't move (PS-1)").toBeCloseTo(before, 0);
  for (const id of ids) expect.soft(await page.locator(`#message-scroller li[data-message-id="${id}"]`).count(), `arrival ${id} isn't shown while the window doesn't reach the latest (PS-2)`).toBe(0);
  expect.soft(await windowCount(page)).toBeLessThanOrEqual(WINDOW);
  await expect(newer(page), "Load newer messages shows at the foot (PS-2, PS-3)").toBeVisible();
  // scrolling down loads newer pages until the latest is shown; never more than 300 shown
  const last = page.locator(`#message-scroller li[data-message-id="${ids.at(-1)}"]`);
  for (let step = 0; step < 30 && !(await last.count()); step++) {
    await scroller(page).evaluate(el => { el.scrollTop = el.scrollHeight; });
    if (await newer(page).isVisible()) await newer(page).click();
    await paint(page);
    expect.soft(await windowCount(page), `at most ${WINDOW} messages in the window after newer page ${step + 1} (PS-1, PS-3)`).toBeLessThanOrEqual(WINDOW);
  }
  await expect(last, "the latest arrival is shown at the end of the newer pages").toHaveCount(1);
  await expect(newer(page), "Load newer messages goes when the window reaches the latest").toHaveCount(0);
  expect(await windowCount(page)).toBeLessThanOrEqual(WINDOW);
});

test("A-4 Jump to latest from A-3's position, and the person's own send 600 messages back, show the latest at the bottom", async ({page, request}) => {
  test.setTimeout(180_000);
  const room = await open(page, request, 1000, true);
  await request.post(`${mock}/test/persist-sends`, {data: {on: true}});
  await loadOlderUntil(page, () => rowOf(page, 300));
  await rowOf(page, 300).scrollIntoViewIfNeeded();
  const arrivals: string[] = [];
  for (let i = 0; i < 5; i++) arrivals.push((await arrive(request, room, 2000 + i, {channel_id: "chn_global", recipient_member_ids: []})).id);
  await expect(jump(page, /^Jump to latest/)).toBeVisible({timeout: 15_000});
  await jump(page, /^Jump to latest/).click();
  const lastArrival = page.locator(`#message-scroller li[data-message-id="${arrivals.at(-1)}"]`);
  await expect(lastArrival, "the latest page shows (PS-4)").toBeVisible();
  const atBottom = () => scroller(page).evaluate(el => el.scrollHeight - el.scrollTop - el.clientHeight);
  await expect.poll(atBottom, {message: "the latest message is at the bottom"}).toBeLessThan(4);
  expect(await windowCount(page)).toBeLessThanOrEqual(WINDOW);
  // the person's own send while scrolled 600 messages back
  await loadOlderUntil(page, () => rowOf(page, 300));
  await rowOf(page, 300).scrollIntoViewIfNeeded();
  const text = page.locator("#composer-text");
  await text.fill("PAGESCALE own send");
  await text.press("Control+Enter");
  const mine = page.locator("#message-scroller li[data-message-id]").filter({hasText: "PAGESCALE own send"});
  await expect(mine, "the send shows its own message (PS-4)").toBeVisible({timeout: 10_000});
  await expect.poll(atBottom, {message: "the sent message is at the bottom"}).toBeLessThan(4);
  expect(await windowCount(page)).toBeLessThanOrEqual(WINDOW);
});

test("A-5 an unread entry whose first unread is 500 messages back loads, top-aligns and focuses the target within 300 shown", async ({page, request}) => {
  test.setTimeout(120_000);
  const room = await seedBusyRoom(request);
  await bulk(request, room, 600, {unseen_for_human: [100, 101, 102], recipients: ["human_self"], clear: true});
  await request.post(`${mock}/test/derived-inbox`, {data: {on: true}});
  await openPaired(page);
  await expectConnected(page);
  const toggle = page.getByRole("button", {name: "Channels", exact: true});
  if (await toggle.isVisible() && await toggle.getAttribute("aria-expanded") !== "true") await toggle.click();
  const entry = page.getByRole("button", {name: /^Jump to first unread in # global: 3 unread messages/});
  await expect(entry).toBeVisible({timeout: 15_000});
  await entry.click();
  const target = rowOf(page, 100);
  await expect(target, "the target is loaded").toBeVisible({timeout: 30_000});
  await paint(page);
  await topAligned(page, "msg_bulk_100");
  expect(await page.evaluate(() => document.activeElement?.closest("li[data-message-id]")?.getAttribute("data-message-id")), "the target is focused").toBe("msg_bulk_100");
  expect(await windowCount(page)).toBeLessThanOrEqual(WINDOW);
});

const unreceipt = [{member_id: "human_self", seen_at: null, reply_state: null, replied_at: null}];
const channelBadges = (page: Page) => page.evaluate(() => {
  const out: Record<string, number> = {};
  for (const button of document.querySelectorAll("button[aria-label^='Jump to first unread in']")) {
    const m = /in # ([^:]+): (\d+) unread/.exec(button.getAttribute("aria-label") ?? "");
    if (m) out[m[1]] = Number(m[2]);
  }
  return out;
});
const freshInbox = async (request: APIRequestContext): Promise<{perChannel: Record<string, number>; firstUnread: Record<string, string>; total: number}> => (await request.get(`${mock}/test/inbox-truth`)).json();

test("A-6 2000 unread over 4 channels, then arrivals, Seen here, Seen elsewhere and a deletion: badges and first-unread targets equal a fresh inbox read, which ran only once", async ({page, request}) => {
  test.setTimeout(240_000);
  const room = await seedBusyRoom(request);
  const snap = await (await request.get(`${mock}/test/snapshot`)).json();
  const names = new Map<string, string>(snap.channels.map((c: {id: string; name: string}) => [c.id, c.name]));
  for (const [i, channel] of room.channels.entries()) await bulk(request, room, 500, {unseen_for_human: true, recipients: ["human_self"], clear: i === 0}, 1, channel, `c${i}`);
  await request.post(`${mock}/test/derived-inbox`, {data: {on: true}});
  // Measure startup before presentation Seen can legitimately refresh the summary.
  let releaseSeen!: () => void;
  const startup = new Promise<void>(done => { releaseSeen = done; });
  await page.route(url => url.pathname.endsWith("/inbox:seen"), async route => {
    await startup; await route.continue();
  });
  const toggle = page.getByRole("button", {name: "Channels", exact: true});
  try {
    await openPaired(page);
    await expectConnected(page);
    if (await toggle.isVisible() && await toggle.getAttribute("aria-expanded") !== "true") await toggle.click();
    await expect.poll(async () => Object.keys(await channelBadges(page)).length, {timeout: 30_000}).toBeGreaterThanOrEqual(3);
    const summaries = (await readLog(request)).filter(r => r.path.endsWith("/unread"));
    expect.soft(summaries.length, "the unread summary is read once at start (PS-6)").toBe(1);
  } finally { releaseSeen(); }
  await page.waitForTimeout(3000);
  // 50 arrivals for the person, 30 of them in channels other than the open one
  let n = 0;
  const open = room.open, others = room.channels.filter(c => c !== open);
  for (let i = 0; i < 30; i++) await arrive(request, room, 3000 + n++, {channel_id: others[i % others.length], read_state: unreceipt});
  // 20 in the open channel, which the page follows: it shows them and writes Seen for them
  for (let i = 0; i < 20; i++) { await arrive(request, room, 3000 + n++, {channel_id: open, read_state: unreceipt}); await page.waitForTimeout(150); }
  await page.waitForTimeout(3500);
  // 10 Seen from another tab, 1 deleted unread message
  for (let i = 1; i <= 10; i++) await request.post(`${mock}/test/update-read-state`, {data: {id: `msg_c1_${i}`, read_state: [{member_id: "human_self", seen_at: "2026-11-04T01:00:00Z", reply_state: null, replied_at: null}]}});
  await request.post(`${mock}/test/delete-message`, {data: {id: "msg_c2_7"}});
  await page.waitForTimeout(4000);
  const reads = (await readLog(request)).filter(r => r.path.endsWith("/inbox"));
  const expected = await freshInbox(request);
  const shown = await channelBadges(page);
  for (const channel of room.channels) {
    const name = names.get(channel)!;
    expect.soft(shown[name] ?? 0, `badge of # ${name} equals a fresh full inbox read (PS-6)`).toBe(expected.perChannel[channel] ?? 0);
  }
  expect.soft(reads.length, "no retired inbox read (PS-6)").toBe(0);
  // each first-unread target equals the fresh read's: the entry of each channel lands on that message, focused
  for (const channel of room.channels) {
    const name = names.get(channel)!, id = expected.firstUnread[channel];
    if (!id) continue;
    if (await toggle.isVisible() && await toggle.getAttribute("aria-expanded") !== "true") await toggle.click();
    await page.getByRole("button", {name: new RegExp(`^Jump to first unread in # ${name}:`)}).click();
    await expect.poll(() => page.evaluate(() => document.activeElement?.closest("li[data-message-id]")?.getAttribute("data-message-id")),
      {message: `the first unread of # ${name} is ${id} (PS-6)`, timeout: 20_000}).toBe(id);
  }
  // R-1: opening at a first unread does not read it; the page writes Seen when the person scrolls past a message.
  await readToLatest(page);
  await expect.poll(async () => (await (await request.get(`${mock}/test/mailbox-calls`)).json()).filter((c: {path: string}) => c.path.endsWith("inbox:seen")).length,
    {message: "setup: this page wrote Seen for messages it showed"}).toBeGreaterThan(0);
});
