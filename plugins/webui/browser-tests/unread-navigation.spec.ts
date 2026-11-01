import {readMessageEnd, settleSeen} from "./seen-helpers";
const inboxURL = (url: URL) => url.pathname.endsWith("/api/v1/members/human_self/inbox");
const messagesURL = (url: URL) => url.pathname.endsWith("/api/v1/messages");
// P5 R-22/R-28/R-34/R-35: migrate presentation callers to Seen; intent/assertions retained.
import {openPaired} from "./auth-helpers";
import AxeBuilder from "@axe-core/playwright";
import {expect, test, type Page, type APIRequestContext} from "@playwright/test";
import {actionControl, messageAction} from "./message-actions";
import {p5Receipt} from "./p5-receipt-fixture";

const mock = `http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}`;
const targetID = "unread_3";
// Exact message path; browser tab/load query metadata is not part of the ID.
const targetMessageURL = (url: URL) => url.pathname.endsWith(`/api/v1/messages/${targetID}`);
const message = (sequence: number, unread = false, channelID = "chn_global") => ({
  id: `unread_${sequence}`, accepted_sequence: sequence, sender_member_id: "mem_codex", channel_id: channelID,
  recipient_member_ids: ["human_self"], content: {format: "text/plain", text: `History message ${sequence}: a useful conversation line.`},
  priority: "normal", reply_to_message_id: null, created_at: new Date(Date.UTC(2026, 9, 12, 10) + sequence * 1000).toISOString(),
  read_state: [p5Receipt("human_self", unread ? null : "2026-10-22T12:00:00Z")]
});
async function seed(request: APIRequestContext, unread = [3, 60], channelID = "chn_global") {
  const history = Array.from({length: 80}, (_, index) => message(index + 1, unread.includes(index + 1), channelID));
  await request.post(`${mock}/test/mailbox`, {data: {history, inbox: {messages: history.filter(item => unread.includes(item.accepted_sequence)),
    has_more: false, next_after_sequence: 80, unseen_total: unread.length, unseen_urgent: 0}}});
}
const row = (page: Page, id = targetID) => page.locator(`#message-scroller li[data-message-id="${id}"]`);
const article = (page: Page, id = targetID) => row(page, id).locator("article");
const banner = (page: Page) => page.getByRole("button", {name: /^Jump to first unread:/});
const paint = (page: Page) => page.evaluate(() => new Promise<void>(done => requestAnimationFrame(() => requestAnimationFrame(() => done()))));
async function channels(page: Page) {
  const toggle = page.getByRole("button", {name: "Channels", exact: true});
  // Decision: the required phone control must mount before testing its state.
  // Serves: opening unread channel actions after reload. Evidence: an immediate
  // visibility probe skipped the drawer. Alternative: target retries cannot
  // open it. Cost: one phone readiness wait; desktop keeps its optional control.
  if (test.info().project.name === "phone") await expect(toggle).toBeVisible();
  if (await toggle.isVisible() && await toggle.getAttribute("aria-expanded") !== "true") {
    await toggle.click();
    await expect(toggle).toHaveAttribute("aria-expanded", "true");
  }
}
async function badge(page: Page, name = "global") {
  await channels(page);
  return page.getByRole("button", {name: new RegExp(`^Jump to first unread in # ${name}:`)});
}
test.beforeEach(async ({page, request}) => {
  await request.post(`${mock}/test/reset`);
  await request.post(`${mock}/test/seed-demo`);
  await seed(request);
  await openPaired(page);
  await expect(page.locator("#message-scroller li[data-message-id]")).toHaveCount(40);
  await expect(banner(page)).toBeVisible();
});

test("the unread bar sits in the flow under the channel header and covers neither it nor the first message (P10)", async ({page}) => {
  const heading = (await page.locator(".conversation-heading").boundingBox())!;
  const bar = (await banner(page).boundingBox())!;
  const scroller = (await page.locator("#message-scroller").boundingBox())!;
  expect(bar.y).toBeGreaterThanOrEqual(heading.y + heading.height - 1);
  expect(bar.y + bar.height).toBeLessThanOrEqual(scroller.y + 1);
  expect(await banner(page).evaluate((element) => getComputedStyle(element).position)).not.toBe("absolute");
  // Scrolled to the very top, the first message is below the bar, never under it.
  await page.locator("#message-scroller").evaluate((element) => { element.scrollTop = 0; });
  const first = (await page.locator("#message-scroller li[data-message-id]").first().boundingBox())!;
  expect(first.y).toBeGreaterThanOrEqual(bar.y + bar.height - 1);
});

test("ordinary entry stays at latest; badge reveals an older exact boundary despite presentation ack", async ({page}) => {
  await expect(article(page, "unread_80")).toBeInViewport();
  await expect(row(page)).toHaveCount(0);
  await expect(banner(page)).toContainText("2 unread messages");
  const draft = page.getByRole("textbox", {name: "Message", exact: true});
  await draft.fill("Keep this exact draft");
  await messageAction(page, row(page, "unread_80"), "Reply");
  const reply = await page.locator(".composer-reply").textContent();
  const recipients = await page.locator(".recipient-chips").textContent();
  const action = await badge(page);
  expect(await action.evaluate(element => element.parentElement?.closest("button"))).toBeNull();
  if (test.info().project.name === "phone") await action.tap();
  else { await action.focus(); await page.keyboard.press("Enter"); }
  await expect(article(page)).toBeFocused();
  await expect(row(page).getByText("New messages", {exact: true})).toBeVisible();
  await expect(banner(page)).toHaveCount(0);
  await expect(draft).toHaveValue("Keep this exact draft");
  expect(await page.locator(".composer-reply").textContent()).toBe(reply);
  expect(await page.locator(".recipient-chips").textContent()).toBe(recipients);
  await settleSeen(page);
  await readMessageEnd(page, row(page, "unread_60"));
  await settleSeen(page);
  await channels(page);
  await expect(page.getByRole("button", {name: /^Jump to first unread in # global:/})).toHaveCount(0);
});

test("duplicate activation without refresh reads the exact target and older page once", async ({page}) => {
  let release!: () => void; const held = new Promise<void>(done => { release = done; });
  let exact = 0, older = 0;
  await page.route(targetMessageURL, async route => { exact++; await held; await route.continue(); });
  await page.route(messagesURL, route => {
    if (Number(new URL(route.request().url()).searchParams.get("at_or_before_sequence")) === 40) older++;
    return route.continue();
  });
  await banner(page).click(); await expect.poll(() => exact).toBe(1);
  await banner(page).click();
  release(); await expect(article(page)).toBeFocused();
  expect(exact).toBe(1); expect(older).toBe(1);
});

test("programmatic unread reveal records position before a post-focus ack and delayed native scroll delivery", async ({page}) => {
  let releaseAck!: () => void; const held = new Promise<void>(done => { releaseAck = done; });
  let ackReady = false;
  await page.route(url => url.pathname.endsWith("/api/v1/members/human_self/inbox:seen"), async route => {
    if (!route.request().postData()?.includes(targetID)) return route.continue();
    const response = await route.fetch(); ackReady = true; await held; await route.fulfill({response});
  });
  await page.evaluate(() => {
    const host = window as unknown as {__delayScroll: boolean; __nativeScrolls: number; __deliverScroll: () => void};
    host.__delayScroll = false; host.__nativeScrolls = 0;
    // Model a native delivery deferred until after a pending ack's layout.
    // The actual programmatic scroll and real acknowledgment remain intact.
    document.addEventListener("focusin", event => {
      if ((event.target as Element).closest('li[data-message-id="unread_3"]')) host.__delayScroll = true;
    });
    window.addEventListener("scroll", event => {
      if (host.__delayScroll && (event.target as Element).id === "message-scroller") {
        host.__nativeScrolls++; event.stopImmediatePropagation();
      }
    }, true);
    host.__deliverScroll = () => { host.__delayScroll = false; document.querySelector("#message-scroller")!.dispatchEvent(new Event("scroll", {bubbles: false})); };
  });
  await banner(page).click(); await expect(article(page)).toBeFocused();
  await expect(article(page)).toBeInViewport();
  await readMessageEnd(page, row(page));
  await expect.poll(() => ackReady).toBe(true);
  await expect.poll(() => page.evaluate(() => (window as unknown as {__nativeScrolls: number}).__nativeScrolls)).toBeGreaterThan(0);
  const initial = (await article(page).boundingBox())!;
  const scroller = page.locator("#message-scroller");
  const relative = initial.y - (await scroller.boundingBox())!.y;
  releaseAck();
  await expect(row(page).getByRole("button", {name: "Seen by Owner; show who", exact: true})).toHaveCount(1);
  await expect(article(page)).toBeInViewport();
  await expect.poll(async () => Math.abs((await article(page).boundingBox())!.y - (await scroller.boundingBox())!.y - relative)).toBeLessThan(4);
  await page.evaluate(() => (window as unknown as {__deliverScroll: () => void}).__deliverScroll());
  await expect(article(page)).toBeFocused(); await expect(article(page)).toBeInViewport();
  await expect.poll(async () => Math.abs((await article(page).boundingBox())!.y - initial.y)).toBeLessThan(4);
  await expect(row(page).getByText("New messages", {exact: true})).toHaveCount(1);
});

test("repeated activation reuses the jump while later arrivals and ack do not retarget it", async ({page, request}) => {
  let release!: () => void; const held = new Promise<void>(done => { release = done; });
  let reads = 0;
  await page.route(targetMessageURL, async route => { reads++; await held; await route.continue(); });
  await banner(page).click();
  await expect.poll(() => reads).toBe(1);
  await banner(page).click();
  expect(reads).toBe(1);
  const history = Array.from({length: 80}, (_, index) => message(index + 1));
  await request.post(`${mock}/test/mailbox`, {data: {history, inbox: {messages: [], has_more: false,
    next_after_sequence: 80, unseen_total: 0, unseen_urgent: 0}}});
  await request.post(`${mock}/test/append-message`, {data: {...message(81, true), id: "arrival_during_jump"}});
  await expect(banner(page)).toContainText("2 unread messages");
  release();
  await expect(article(page)).toBeFocused();
  await expect(row(page).getByText("New messages", {exact: true})).toHaveCount(1);
  expect(reads).toBe(1);
  await expect(article(page)).toBeInViewport();
  // The arrival is outside the view at the captured older boundary. Another
  // reader supplies the Seen fact so this still tests a passive update without scrolling.
  let releaseSeen!: () => void; const heldSeen = new Promise<void>(done => {releaseSeen = done;});
  const arrivalURL = (url: URL) => url.pathname.endsWith("/api/v1/messages/arrival_during_jump");
  let refetches = 0;
  await page.route(arrivalURL, async route => {
    const response = await route.fetch(); refetches++; await heldSeen; await route.fulfill({response});
  });
  const refetched = page.waitForResponse(response => arrivalURL(new URL(response.url())));
  await request.post(`${mock}/test/update-read-state`, {data: {id: "arrival_during_jump",
    read_state: [p5Receipt("human_self", "2026-11-01T04:00:00Z")]}});
  await expect.poll(() => refetches).toBe(1);
  releaseSeen(); await (await refetched).finished(); await paint(page);
  await expect(row(page, "arrival_during_jump").getByRole("button", {name: "Seen by Owner; show who", exact: true})).toHaveCount(1);
  await expect(article(page)).toBeInViewport();
  const box = await article(page).boundingBox();
  const scrollerY = (await page.locator("#message-scroller").boundingBox())!.y;
  const relative = box!.y - scrollerY;
  await request.post(`${mock}/test/append-message`, {data: {...message(82), id: "arrival_after_jump"}});
  await expect(row(page, "arrival_after_jump")).toHaveCount(1);
  await expect(article(page)).toBeInViewport();
  await expect.poll(async () => Math.abs((await article(page).boundingBox())!.y - box!.y)).toBeLessThan(4);
  await expect.poll(async () => Math.abs((await article(page).boundingBox())!.y - (await page.locator("#message-scroller").boundingBox())!.y - relative)).toBeLessThan(4);
});

test("a rapid ordinary channel switch retires an old unread jump and preserves the draft", async ({page}) => {
  let release!: () => void; const held = new Promise<void>(done => { release = done; });
  let reading = false;
  await page.route(targetMessageURL, async route => { reading = true; await held; await route.continue(); });
  await page.getByRole("textbox", {name: "Message", exact: true}).fill("Draft survives navigation");
  await banner(page).click(); await expect.poll(() => reading).toBe(true);
  await channels(page); await page.locator(".channel-button").filter({hasText: "# ops"}).click();
  await expect(page.locator("#messages-heading")).toHaveText("# ops");
  release(); await paint(page);
  await expect(row(page)).toHaveCount(0);
  await expect(page.locator(".unread-divider")).toHaveCount(0);
  await expect(page.getByRole("textbox", {name: "Message", exact: true})).toHaveValue("Draft survives navigation");
});

// Alice dev-notes 32d9175: AT-134 reads only the named arrival; held history applies once.
test("an arrival during held paging cannot erase the captured boundary even when Seen clears its badge", async ({page, request}) => {
  let release!: () => void; const held = new Promise<void>(done => { release = done; });
  const cursors: number[] = [];
  let pages = 0, arrivalReads = 0;
  await page.route(url => url.pathname.endsWith("/api/v1/messages/refresh_during_page"), route => {
    if (route.request().method() !== "GET") return route.continue();
    arrivalReads++; return route.continue();
  });
  await page.route(messagesURL, async route => {
    const query = new URL(route.request().url()).searchParams;
    if (route.request().method() === "GET" && query.get("channel_id") === "chn_global") {
      const cursor = Number(query.get("at_or_before_sequence"));
      cursors.push(cursor);
      if (cursor === 40) { pages++; await held; }
    }
    await route.continue();
  });
  const exactRows = async (first: number) => {
    const ids = await page.locator("#message-scroller li[data-message-id]").evaluateAll(rows => rows.map(row => row.getAttribute("data-message-id")!));
    expect(new Set(ids).size).toBe(ids.length);
    expect(ids.sort()).toEqual([...Array.from({length:81-first}, (_,index)=>`unread_${first+index}`), "refresh_during_page"].sort());
  };
  try {
    await banner(page).click(); await expect.poll(() => pages).toBe(1);
    await request.post(`${mock}/test/append-message`, {data: {...message(81), id: "refresh_during_page"}});
    await expect.poll(() => arrivalReads).toBe(1);
    await expect(row(page, "refresh_during_page")).toHaveCount(1);
    await expect(banner(page)).toContainText("2 unread messages");
    expect(pages).toBe(1); expect(cursors).toEqual([40]);
    await expect(row(page)).toHaveCount(0);
    await exactRows(41);
    release();
    await expect(article(page)).toBeFocused();
    await expect(row(page).getByText("New messages", {exact: true})).toHaveCount(1);
    await expect(row(page, "refresh_during_page")).toHaveCount(1);
    await exactRows(1);
    await settleSeen(page);
    await readMessageEnd(page, row(page, "unread_60"));
    await settleSeen(page);
    await channels(page);
    await expect(page.getByRole("button", {name: /^Jump to first unread in # global:/})).toHaveCount(0);
    expect(pages).toBe(1); expect(cursors).toEqual([40]); expect(arrivalReads).toBe(1);
  } finally { release(); }
});

test("an initial channel transport failure retries explicitly without reporting the target deleted", async ({page, request}) => {
  await seed(request, [3, 60], "chn_ops"); await page.reload();
  let failed = true, intercepted = 0;
  await page.route(messagesURL, route => {
    const query = new URL(route.request().url()).searchParams;
    if (query.get("channel_id") === "chn_ops" && failed) {intercepted++;return route.fulfill({status: 503, json: {error: {code: "unavailable"}}});}
    return route.continue();
  });
  await (await badge(page, "ops")).click();
  await expect.poll(() => intercepted).toBe(1);
  await expect(page.getByRole("alert").filter({hasText: "Couldn't load unread message."})).toBeVisible();
  failed = false;
  await page.getByRole("button", {name: "Retry unread navigation", exact: true}).click();
  await expect(article(page)).toBeFocused();
  await expect(page.locator("#messages-heading")).toHaveText("# ops");
});

test("paging failure retains an explicit retry without automatic loops and succeeds at the same target", async ({page}) => {
  let fail = true, pages = 0;
  await page.route(messagesURL, async route => {
    const query = new URL(route.request().url()).searchParams;
    if (query.get("channel_id") === "chn_global" && Number(query.get("at_or_before_sequence")) <= 40) {
      pages++;
      if (fail) return route.fulfill({status: 503, json: {error: {code: "unavailable", message: "Paging unavailable"}}});
    }
    await route.continue();
  });
  await banner(page).click();
  const error = page.getByRole("alert").filter({hasText: "Couldn't load unread message."});
  await expect(error).toBeVisible();
  await page.getByRole("button", {name: "Dismiss unread navigation error", exact: true}).click();
  await expect(error).toHaveCount(0);
  await page.locator("#message-scroller").hover(); await page.mouse.wheel(0, -10000); await paint(page);
  expect(pages).toBe(1);
  fail = false;
  await page.getByRole("button", {name: "Retry unread navigation", exact: true}).click();
  await expect(article(page)).toBeFocused();
  expect(pages).toBe(2);
});

test("a purged target has a compact dismissible error without history crawling", async ({page}, info) => {
  let pages = 0;
  await page.route(targetMessageURL, route => route.fulfill({status: 404, json: {error: {code: "not_found", message: "Gone"}}}));
  await page.route(messagesURL, route => { pages++; return route.continue(); });
  await banner(page).click();
  await expect(page.getByRole("alert").filter({hasText: "Unread message is gone."})).toBeVisible();
  await page.screenshot({path: info.outputPath("deleted-target.png"), animations: "disabled"});
  expect(pages).toBe(0);
  await page.getByRole("button", {name: "Dismiss unread navigation error", exact: true}).click();
  await expect(page.locator(".unread-bar")).toHaveCount(0);
});

test("initial delayed inbox still captures the older target before any presentation acknowledgment", async ({page}) => {
  let release!: () => void; const held = new Promise<void>(done => { release = done; });
  let acknowledgments = 0, scans = 0;
  await page.route(inboxURL, async route => { scans++; if (scans === 1) await held; await route.continue(); });
  await page.route(url => url.pathname.endsWith("/api/v1/members/human_self/inbox:seen"), route => { acknowledgments++; return route.continue(); });
  await page.reload();
  await expect(page.locator("#message-scroller li[data-message-id]")).toHaveCount(40);
  expect(acknowledgments).toBe(0);
  release();
  await expect(banner(page)).toBeVisible();
  await banner(page).click();
  await expect(article(page)).toBeFocused();
  await readMessageEnd(page, row(page));
  await expect.poll(() => acknowledgments).toBeGreaterThan(0);
});

test("reach hides the banner but retains the divider until explicit latest or leave", async ({page}) => {
  await banner(page).click(); await expect(article(page)).toBeFocused();
  await settleSeen(page);
  await expect(banner(page)).toHaveCount(0); await expect(page.locator(".unread-divider")).toHaveCount(1);
  await page.getByRole("button", {name: "Jump to latest", exact: true}).click();
  await expect(article(page, "unread_80")).toBeInViewport();
  await expect(page.locator(".unread-divider")).toHaveCount(0);
  await readMessageEnd(page, row(page, "unread_60"));
  await settleSeen(page);
  await channels(page); await page.getByRole("button", {name: "For you", exact: true}).click();
  await channels(page); await page.locator(".channel-button").filter({hasText: "# global"}).click();
  await expect(page.locator(".unread-divider")).toHaveCount(0);
});

test("own send returns to latest and keeps the captured divider without recreating its banner", async ({page, request}) => {
  await banner(page).click(); await expect(article(page)).toBeFocused();
  const text = page.getByRole("textbox", {name: "Message", exact: true});
  await text.fill("Own send while reading unread history");
  await page.getByRole("button", {name: "Send message", exact: true}).click();
  await expect.poll(async () => (await (await request.get(`${mock}/test/last-message`)).json())?.content?.text).toBe("Own send while reading unread history");
  await expect(text).toHaveValue(""); await expect(text).toBeFocused();
  await expect(page.locator("#message-scroller article").filter({hasText: "Own send while reading unread history"})).toBeInViewport();
  await expect(banner(page)).toHaveCount(0);
  await expect(row(page).getByText("New messages", {exact: true})).toHaveCount(1);
});

for (const theme of ["light", "dark"]) {
  test(`history Retry stays operable while the in-flow unread bar stays put in ${theme}`, async ({page}, info) => {
    if (info.project.name === "phone") await page.setViewportSize({width: 320, height: 568});
    await page.evaluate(theme => { document.documentElement.dataset.theme = theme; }, theme);
    let fail = true, intercepted = 0;
    await page.route(messagesURL, route => {
      const cursor = Number(new URL(route.request().url()).searchParams.get("at_or_before_sequence"));
      if(cursor === 40 && fail){intercepted++;return route.fulfill({status:503,json:{error:{code:"unavailable"}}});}
      return route.continue();
    });
    const scroller = page.locator("#message-scroller");
    await scroller.evaluate(element => { element.scrollTop = 0; });
    await expect(banner(page)).toBeVisible();
    await page.getByRole("button", {name: "Load older messages", exact: true}).click();
    await expect.poll(() => intercepted).toBe(1);
    const close = page.getByRole("button", {name: "Dismiss history error", exact: true});
    await expect(close).toBeVisible();
    const anchor = article(page, "unread_41");
    const y = (await anchor.boundingBox())!.y;
    await close.focus(); await page.keyboard.press("Enter");
    const retry = page.getByRole("button", {name: "Retry", exact: true});
    await expect(retry).toBeFocused();
    await expect.poll(async () => Math.abs((await anchor.boundingBox())!.y - y)).toBeLessThan(4);
    // Actual pointer click reproduces the original overlay regression.
    await retry.click(); await expect(close).toBeVisible();
    await retry.focus(); await expect(retry).toBeFocused();
    await page.screenshot({path: info.outputPath("history-retry-clear.png"), animations: "disabled"});
    await scroller.evaluate(element => { element.scrollTop = 220; });
    await expect(banner(page)).toBeVisible();
    await page.getByRole("textbox", {name: "Message", exact: true}).focus();
    await expect(banner(page)).toBeVisible();
    const restoredY = (await anchor.boundingBox())!.y;
    await page.setViewportSize({...page.viewportSize()!, width: page.viewportSize()!.width + 1}); await paint(page);
    await expect.poll(async () => Math.abs((await anchor.boundingBox())!.y - restoredY)).toBeLessThan(4);
    await expect(banner(page)).toContainText("2 unread messages");
    fail = false;
    await banner(page).click(); await expect(article(page)).toBeFocused();
    await expect(row(page).getByText("New messages", {exact: true})).toHaveCount(1);
  });

  test(`a fresh history Retry failure stays dismissible after unread error dismissal in ${theme}`, async ({page}, info) => {
    if (info.project.name === "phone") await page.setViewportSize({width: 320, height: 568});
    await page.evaluate(theme => { document.documentElement.dataset.theme = theme; }, theme);
    let failed = true, attempts = 0;
    await page.route(messagesURL, route => {
      if (Number(new URL(route.request().url()).searchParams.get("at_or_before_sequence")) !== 40) return route.continue();
      attempts++;
      return failed ? route.fulfill({status: 503, json: {error: {code: "unavailable"}}}) : route.continue();
    });
    await banner(page).click();
    const unreadClose = page.getByRole("button", {name: "Dismiss unread navigation error", exact: true});
    await expect(unreadClose).toBeVisible(); await unreadClose.click();
    await expect(page.getByRole("alert")).toHaveCount(0);
    const scroller = page.locator("#message-scroller");
    await scroller.evaluate(element => { element.scrollTop = 0; });
    const anchor = article(page, "unread_41");
    const before = (await anchor.boundingBox())!.y;
    const relative = before - (await scroller.boundingBox())!.y;
    const historyRetry = page.getByRole("button", {name: "Retry", exact: true});
    await historyRetry.click();
    await expect.poll(() => attempts).toBe(2);
    const historyError = page.getByRole("alert").filter({hasText: "Couldn't load older messages."});
    await expect(historyError).toBeVisible();
    const close = page.getByRole("button", {name: "Dismiss history error", exact: true});
    await expect(close).toBeVisible();
    await expect.poll(async () => Math.abs((await anchor.boundingBox())!.y - before)).toBeLessThan(4);
    await expect.poll(async () => Math.abs((await anchor.boundingBox())!.y - (await scroller.boundingBox())!.y - relative)).toBeLessThan(4);
    await page.screenshot({path: info.outputPath("fresh-history-error.png"), animations: "disabled"});
    await close.focus(); await page.keyboard.press("Enter");
    await expect(historyError).toHaveCount(0); await expect(historyRetry).toBeFocused();
    await scroller.evaluate(element => { element.scrollTop = 200; }); await paint(page);
    await scroller.evaluate(element => { element.scrollTop = 0; }); await paint(page);
    expect(attempts).toBe(2);
    failed = false;
    await page.getByRole("button", {name: "Retry unread navigation", exact: true}).click();
    await expect(article(page)).toBeFocused(); await expect(article(page)).toBeInViewport();
    await expect(row(page).getByText("New messages", {exact: true})).toHaveCount(1);
    expect(attempts).toBe(3);
  });

  test(`unread Retry, the disconnected notice and the visible history controls stack without overlap in ${theme}`, async ({page, request}, info) => {
    if (info.project.name === "phone") await page.setViewportSize({width: 320, height: 568});
    await page.evaluate(theme => { document.documentElement.dataset.theme = theme; }, theme);
    let intercepted = 0;
    await page.route(messagesURL, route => {
      const cursor = Number(new URL(route.request().url()).searchParams.get("at_or_before_sequence"));
      if(cursor === 40){intercepted++;return route.fulfill({status:503,json:{error:{code:"unavailable"}}});}
      return route.continue();
    });
    await banner(page).click();
    await expect.poll(() => intercepted).toBe(1);
    const unreadRetry = page.getByRole("button", {name: "Retry unread navigation", exact: true});
    await expect(unreadRetry).toBeVisible();
    await page.locator("#message-scroller").evaluate(element => { element.scrollTop = 0; });
    const historyRetry = page.getByRole("button", {name: "Retry", exact: true});
    await historyRetry.click();
    await request.post(`${mock}/test/core-down`);
    await expect(page.locator(".connection")).toHaveAttribute("data-state", "disconnected");
    const paging = (await page.locator(".history-paging").boundingBox())!;
    // In the flow, top to bottom: the disconnected notice, the unread error, then the history controls. None covers another.
    const notice = (await page.locator(".ui-notice-stack .ui-alert").boundingBox())!;
    const error = (await page.locator(".unread-navigation-error").boundingBox())!;
    expect(error.y).toBeGreaterThanOrEqual(notice.y + notice.height - 1);
    expect(paging.y).toBeGreaterThanOrEqual(error.y + error.height - 1);
    await unreadRetry.click();
    const close = page.getByRole("button", {name: "Dismiss unread navigation error", exact: true});
    await expect(close).toBeVisible(); await close.click();
    await expect(unreadRetry).toBeVisible(); await unreadRetry.focus(); await expect(unreadRetry).toBeFocused();
    await page.screenshot({path: info.outputPath("overlays-clear.png"), animations: "disabled"});
    await request.post(`${mock}/test/core-up`);
  });
}

for (const theme of ["light", "dark"]) {
  test(`unread/no-unread/large-count/error/long-name are compact and accessible in ${theme}`, async ({page, request}, info) => {
    if (info.project.name === "phone") await page.setViewportSize({width: 320, height: 568});
    const setTheme = () => page.evaluate(theme => { document.documentElement.dataset.theme = theme; }, theme);
    await setTheme(); await page.screenshot({path: info.outputPath("default.png"), animations: "disabled"});
    await page.route(targetMessageURL, route => route.fulfill({status: 404, json: {error: {code: "not_found"}}}));
    await banner(page).focus(); await page.keyboard.press("Enter");
    await expect(page.getByRole("alert")).toContainText("Unread message is gone.");
    await page.screenshot({path: info.outputPath("error.png"), animations: "disabled"});
    const errors = await new AxeBuilder({page}).withTags(["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa"]).analyze();
    expect(errors.violations).toEqual([]);
    await page.unroute(targetMessageURL);
    await seed(request, []); await page.reload(); await expect(row(page, "unread_80")).toBeVisible();
    await setTheme(); await expect(banner(page)).toHaveCount(0);
    await page.screenshot({path: info.outputPath("no-unread.png"), animations: "disabled"});
    const many = Array.from({length: 1201}, (_, index) => message(index + 3, true));
    await page.route(inboxURL, route => {
      const after = Number(new URL(route.request().url()).searchParams.get("after_sequence"));
      const available = many.filter(item => item.accepted_sequence > after), messages = available.slice(0, 100);
      return route.fulfill({json: {messages, has_more: available.length > 100,
        next_after_sequence: messages.at(-1)?.accepted_sequence ?? after, unseen_total: many.length, unseen_urgent: 0}});
    });
    await page.reload(); await expect(banner(page)).toContainText("1201 unread messages");
    await setTheme(); await page.screenshot({path: info.outputPath("large-count.png"), animations: "disabled"});
    await page.unroute(inboxURL);
    const snapshot = await (await request.get(`${mock}/test/snapshot`)).json();
    const name = "A channel with a very long name that must remain usable";
    snapshot.channels.find((item: {id: string}) => item.id === "chn_ops").name = name;
    await request.post(`${mock}/test/snapshot`, {data: snapshot});
    await seed(request, [3, 60], "chn_ops"); await page.reload();
    await channels(page);
    const action = page.getByRole("button", {name: new RegExp("^Jump to first unread in # A channel")});
    await expect(action).toBeVisible();
    await setTheme(); await page.screenshot({path: info.outputPath("long-name.png"), animations: "disabled"});
    const results = await new AxeBuilder({page}).withTags(["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa"]).analyze();
    expect(results.violations).toEqual([]);
  });
}
