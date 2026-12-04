import {readMessageEnd, settleSeen} from "./seen-helpers";
import {topAligned} from "./readscroll-fixture";
import {personScroll} from "./readscroll-test-setup";
const unreadURL = (url: URL) => url.pathname.endsWith("/api/v1/members/human_self/unread");
const messagesURL = (url: URL) => url.pathname.endsWith("/api/v1/messages");
// P5 R-22/R-28/R-34/R-35: migrate presentation callers to Seen; intent/assertions retained.
import {openPaired} from "./auth-helpers";
import AxeBuilder from "./axe";
import {expect, test, type Page, type APIRequestContext} from "./csp-test";
import {actionControl, messageAction} from "./message-actions";
import {p5Receipt} from "./p5-receipt-fixture";
import {expectWindowCount, firstVisibleArticle, reachMessage} from "./conversation-window";
import {batchReadsMessage} from "./message-batch-route";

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
async function seed(request: APIRequestContext, unread = [3, 60], channelID = "chn_global", {tallFinalMessage = false} = {}) {
  const history = Array.from({length: 200}, (_, index) => message(index + 1, unread.includes(index + 1), channelID));
  if (tallFinalMessage) {
    // STYLEPASS geometry ruling: keep this continuation crossing the scroller
    // after the unchanged −60 px reader scroll and late unread bar.
    history.at(-1)!.content.text += "\n\nAdditional context keeps the final message visible while the reader is above the follow threshold.\n\nThe unread-summary journey starts from this same final message.";
  }
  await request.post(`${mock}/test/mailbox`, {data: {history, inbox: {messages: history.filter(item => unread.includes(item.accepted_sequence)),
    has_more: false, next_after_sequence: 200, unseen_total: unread.length, unseen_urgent: 0}}});
}
const row = (page: Page, id = targetID) => page.locator(`#message-scroller li[data-message-id="${id}"]`);
const article = (page: Page, id = targetID) => row(page, id).locator("article");
const banner = (page: Page) => page.getByRole("button", {name: /^Jump to first unread:/});
const paint = (page: Page) => page.evaluate(() => new Promise<void>(done => requestAnimationFrame(() => requestAnimationFrame(() => done()))));
async function readMessageEndWithWheel(page: Page, targetID: string) {
  const scroller = page.locator("#message-scroller");
  const target = article(page, targetID);
  const viewport = await scroller.boundingBox();
  if (!viewport) throw new Error("Messages region is not visible");
  const crossed = () => target.evaluate(element => {
    const scrollerBox = element.closest("#message-scroller")!.getBoundingClientRect();
    return element.getBoundingClientRect().top < scrollerBox.top;
  });
  await page.mouse.move(viewport.x + viewport.width / 2, viewport.y + viewport.height / 2);
  for (let step = 0; step < 12 && !(await crossed()); step++) {
    await page.mouse.wheel(0, 48);
    await paint(page);
  }
  await expect.poll(crossed).toBe(true);
  await paint(page);
  expect(await crossed()).toBe(true);
}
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
test.beforeEach(async ({page, request}, info) => {
  // These two journeys assert the owner's acknowledgment itself; AT-452 made
  // fresh profiles hide that receipt, so opt into the visible state explicitly.
  await page.addInitScript(() => localStorage.setItem('teamup.webui.v1:["prj_browser_test","/test-launch/","hide-own-receipts"]', "false"));
  await request.post(`${mock}/test/reset`);
  await request.post(`${mock}/test/seed-demo`);
  await seed(request, [3, 60], "chn_global", {tallFinalMessage: info.title === "unread summary arriving after the latest page offers its captured older boundary"});
  // R-6: the summary is unknown when the first page opens. Preserve the bar's
  // existing navigation/retry oracles under that explicitly supported state.
  let releaseLatest!: () => void;
  let latest = new Promise<void>(done => {releaseLatest = done;});
  let scrolled = false; // one person scroll per page load, before the first summary; later summary reads must not move the page
  page.on("framenavigated", frame => {if (frame === page.mainFrame()) { scrolled = false; latest = new Promise<void>(done => {releaseLatest = done;}); }});
  page.on("response", response => {
    const url = new URL(response.url());
    if (messagesURL(url) && response.request().method() === "GET" && url.searchParams.get("limit") === "100" && !url.searchParams.has("after_sequence")) releaseLatest();
  });
  // AT-298 ruling: only a person's scroll before the late capture offers the bar (otherwise the channel opens at the first unread).
  await page.route(unreadURL, async route => {try { await latest; if (!scrolled) { scrolled = true; await personScroll(page); } } catch { /* the case ended */ } await route.continue().catch(() => undefined);});
  await openPaired(page);
  await expectWindowCount(page, 100);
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

test("unread summary arriving after the latest page offers its captured older boundary", async ({page}) => {
  await expect(article(page, "unread_200")).toBeInViewport();
  await expect(row(page)).toHaveCount(0);
  await expect(banner(page)).toContainText("2 unread messages");
  const draft = page.getByRole("textbox", {name: "Message", exact: true});
  await draft.fill("Keep this exact draft");
  await messageAction(page, row(page, "unread_200"), "Reply");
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
  await readMessageEnd(page, row(page)); // R-1: unread_3 is Seen when its top passes, not by the jump itself.
  await settleSeen(page);
  await channels(page);
  await page.locator(".channel-button").filter({hasText: "# ops"}).click();
  await expect(page.locator("#messages-heading")).toHaveText("# ops");
  await (await badge(page)).click();
  await expect(article(page, "unread_60")).toBeFocused();
  await expect(article(page, "unread_60")).toBeInViewport();
  // AT-497: use a trusted scroll and prove the rendered article crossed the
  // scroller edge; a one-shot relative assignment can settle short of it.
  await readMessageEndWithWheel(page, "unread_60");
  await settleSeen(page);
  await channels(page);
  await expect(page.getByRole("button", {name: /^Jump to first unread in # global:/})).toHaveCount(0);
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
    // Native scroll delivery may wait for the next frame, including the
    // helper's synthetic scroll. Coalesce held events and replay within one
    // frame; keep the real scroll and acknowledgment unchanged.
    let pendingFrame: number | undefined;
    let replaying = false;
    const deliver = () => {
      if (pendingFrame !== undefined) cancelAnimationFrame(pendingFrame);
      pendingFrame = undefined;
      replaying = true;
      try { document.querySelector("#message-scroller")!.dispatchEvent(new Event("scroll", {bubbles: false})); }
      finally { replaying = false; }
    };
    document.addEventListener("focusin", event => {
      if ((event.target as Element).closest('li[data-message-id="unread_3"]')) host.__delayScroll = true;
    });
    window.addEventListener("scroll", event => {
      if (host.__delayScroll && !replaying && (event.target as Element).id === "message-scroller") {
        host.__nativeScrolls++; event.stopImmediatePropagation();
        pendingFrame ??= requestAnimationFrame(deliver);
      }
    }, true);
    host.__deliverScroll = () => { host.__delayScroll = false; deliver(); };
  });
  await banner(page).click(); await expect(article(page)).toBeFocused();
  await expect(article(page)).toBeInViewport();
  await readMessageEnd(page, row(page));
  // The page also re-checks on a viewport resize (read-on-scroll.ts, not named by R-1): it triggers the ack while the native scroll is deferred.
  await page.evaluate(() => window.dispatchEvent(new Event("resize")));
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
  const history = Array.from({length: 200}, (_, index) => message(index + 1));
  await request.post(`${mock}/test/mailbox`, {data: {history, inbox: {messages: [], has_more: false,
    next_after_sequence: 200, unseen_total: 0, unseen_urgent: 0}}});
  const arrivalRead = page.waitForResponse(response => batchReadsMessage(new URL(response.url()), "arrival_during_jump"));
  await request.post(`${mock}/test/append-message`, {data: {...message(201, true), id: "arrival_during_jump"}});
  await (await arrivalRead).finished();
  await expect(banner(page)).toContainText("2 unread messages");
  release();
  await expect(article(page)).toBeFocused();
  await expect(row(page).getByText("New messages", {exact: true})).toHaveCount(1);
  expect(reads).toBe(1);
  await expect(article(page)).toBeInViewport();
  // The arrival is outside the view at the captured older boundary. Another
  // reader supplies the Seen fact so this still tests a passive update without scrolling.
  const arrivalURL = (url: URL) => batchReadsMessage(url, "arrival_during_jump");
  let refetches = 0;
  await page.route(arrivalURL, route => { refetches++; return route.continue(); });
  const summary = page.waitForResponse(response => unreadURL(new URL(response.url())));
  await request.post(`${mock}/test/update-read-state`, {data: {id: "arrival_during_jump",
    read_state: [p5Receipt("human_self", "2026-11-01T04:00:00Z")]}});
  await (await summary).finished(); await paint(page);
  expect(refetches).toBe(0); // P-3: no message read outside the window.
  await expect(article(page)).toBeInViewport();
  const box = await article(page).boundingBox();
  const scrollerY = (await page.locator("#message-scroller").boundingBox())!.y;
  const relative = box!.y - scrollerY;
  await request.post(`${mock}/test/append-message`, {data: {...message(202), id: "arrival_after_jump"}});
  await paint(page);
  await expect(article(page)).toBeInViewport();
  await expect.poll(async () => Math.abs((await article(page).boundingBox())!.y - box!.y)).toBeLessThan(4);
  await expect.poll(async () => Math.abs((await article(page).boundingBox())!.y - (await page.locator("#message-scroller").boundingBox())!.y - relative)).toBeLessThan(4);
  expect(refetches).toBe(0);
  await page.getByRole("button", {name: /^Jump to latest/}).click();
  await expect(row(page, "arrival_after_jump")).toHaveCount(1);
  await expect(row(page, "arrival_during_jump").getByRole("button", {name: "Seen by Owner; show who", exact: true})).toHaveCount(1);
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
  await expect(page.getByRole("textbox", {name: "Message", exact: true})).toHaveValue("");
  await channels(page); await page.locator(".channel-button").filter({hasText: "# global"}).click();
  await expect(page.getByRole("textbox", {name: "Message", exact: true})).toHaveValue("Draft survives navigation");
});

// Alice dev-notes 32d9175: AT-134 reads only the named arrival; held history applies once.
test("an arrival during held paging cannot erase the captured boundary even when Seen clears its badge", async ({page, request}) => {
  let release!: () => void; const held = new Promise<void>(done => { release = done; });
  const cursors: number[] = [];
  let pages = 0, arrivalReads = 0;
  await page.route(url => batchReadsMessage(url, "refresh_during_page"), route => {
    if (route.request().method() !== "GET") return route.continue();
    arrivalReads++; return route.continue();
  });
  await page.route(messagesURL, async route => {
    const query = new URL(route.request().url()).searchParams;
    if (route.request().method() === "GET" && query.get("channel_id") === "chn_global" && query.get("at_or_before_sequence") === "3") {
      const cursor = Number(query.get("at_or_before_sequence"));
      cursors.push(cursor);
      if (cursor === 3) { pages++; await held; }
    }
    await route.continue();
  });
  const exactRows = async (first: number, last: number, arrival: boolean) => {
    await expectWindowCount(page, last - first + 1 + Number(arrival));
    const ids = await page.locator("#message-scroller li[data-message-id]").evaluateAll(rows => rows.map(row => row.getAttribute("data-message-id")!));
    expect(new Set(ids).size).toBe(ids.length);
    const expected = new Set([...Array.from({length:last-first+1}, (_,index)=>`unread_${first+index}`), ...(arrival ? ["refresh_during_page"] : [])]);
    expect(ids.every(id => expected.has(id))).toBe(true);
  };
  try {
    await banner(page).click(); await expect.poll(() => pages).toBe(1);
    await request.post(`${mock}/test/append-message`, {data: {...message(201), id: "refresh_during_page"}});
    await expect.poll(() => arrivalReads).toBe(1);
    await expect(row(page, "refresh_during_page")).toHaveCount(1);
    await expect(banner(page)).toContainText("2 unread messages");
    expect(pages).toBe(1); expect(cursors).toEqual([3]);
    await expect(row(page)).toHaveCount(0);
    await exactRows(101, 200, true);
    release();
    await expect(article(page)).toBeFocused();
    await expect(row(page).getByText("New messages", {exact: true})).toHaveCount(1);
    await exactRows(1, 103, false);
    await readMessageEnd(page, row(page)); // R-1: unread_3 is Seen when its top passes, not by the jump itself.
    await settleSeen(page);
    await channels(page);
    await page.locator(".channel-button").filter({hasText: "# ops"}).click();
    await expect(page.locator("#messages-heading")).toHaveText("# ops");
    await (await badge(page)).click();
    await expect(article(page, "unread_60")).toBeFocused();
    await expect(article(page, "unread_60")).toBeInViewport();
    // AT-496: use a trusted scroll and prove the row crossed. The virtual
    // measurements can settle after a one-shot scrollTop assignment.
    await readMessageEndWithWheel(page, "unread_60");
    await settleSeen(page);
    await channels(page);
    await expect(page.getByRole("button", {name: /^Jump to first unread in # global:/})).toHaveCount(0);
    if (test.info().project.name === "phone") await page.getByRole("dialog", {name: "Room navigation", exact: true}).getByRole("button", {name: "Close", exact: true}).click();
    await page.getByRole("button", {name: /^Jump to latest/}).click();
    await expect(row(page, "refresh_during_page")).toHaveCount(1);
    expect(pages).toBe(1); expect(cursors).toEqual([3]); expect(arrivalReads).toBe(1);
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
  await expect.poll(() => intercepted).toBeGreaterThan(0);
  await expect(page.getByRole("alert").filter({hasText: "Couldn't load unread message."})).toHaveCount(1);
  await expect(page.getByRole("alert").filter({hasText: "Couldn't load unread message."})).toBeVisible();
  failed = false;
  await page.getByRole("button", {name: "Retry unread navigation", exact: true}).click();
  await expect(article(page)).toBeFocused();
  await expect(page.locator("#messages-heading")).toHaveText("# ops");
});

test("JUMPTO A-4b: a failed cross-channel unread open stays here and Retry repeats the whole open", async ({page, request}) => {
  const target = "a4b_ops_140";
  const history = [
    ...Array.from({length: 200}, (_, i) => message(i + 1, [3, 60].includes(i + 1))),
    ...Array.from({length: 80}, (_, i) => ({...message(101 + i, i === 39, "chn_ops"), id: `a4b_ops_${101 + i}`}))
  ];
  await request.post(`${mock}/test/mailbox`, {data: {history, inbox: {messages: history.filter(m => m.read_state.some(r => r.seen_at === null)),
    has_more: false, next_after_sequence: 200, unseen_total: 3, unseen_urgent: 0}}});
  await page.reload();
  await expect(page.locator("#messages-heading")).toHaveText("# global");
  await expectWindowCount(page, 100);
  let previous = "", stableSamples = 0;
  await expect.poll(async () => {
    const visible = await firstVisibleArticle(page);
    const viewport = (await page.locator("#message-scroller").boundingBox())!;
    const state = `${visible.id}:${Math.round((visible.top - viewport.y) * 10)}:${Math.round(await page.locator("#message-scroller").evaluate(element => element.scrollTop) * 10)}`;
    stableSamples = state === previous ? stableSamples + 1 : 0;
    previous = state;
    return stableSamples;
  }, {intervals: [100], timeout: 3000}).toBeGreaterThanOrEqual(3);
  const original = await firstVisibleArticle(page);
  const held = article(page, original.id);
  const originalScroller = (await page.locator("#message-scroller").boundingBox())!;
  const relativeTop = original.top - originalScroller.y;
  let fail = true, targetReads = 0, olderReads = 0, newerReads = 0;
  await page.route(url => url.pathname.endsWith(`/api/v1/messages/${target}`), route => {
    targetReads++; return route.continue();
  });
  await page.route(messagesURL, route => {
    const query = new URL(route.request().url()).searchParams;
    if (query.get("channel_id") !== "chn_ops" || !["60", "100"].includes(query.get("limit") ?? "")) return route.continue();
    if (query.get("after_sequence") === "140") newerReads++;
    if (query.get("at_or_before_sequence") === "140") {
      olderReads++;
      if (fail) return route.fulfill({status: 500, json: {error: {code: "unavailable"}}});
    }
    return route.continue();
  });
  await (await badge(page, "ops")).click();
  const error = page.getByRole("alert").filter({hasText: "Couldn't load unread message."});
  const retry = page.getByRole("button", {name: "Retry unread navigation", exact: true});
  await expect(error).toBeVisible(); await expect(error).toHaveCount(1);
  await expect(retry).toBeVisible();
  await expect(page.getByRole("button", {name: "Dismiss unread navigation error", exact: true})).toBeVisible();
  await expect(page.locator("#messages-heading")).toHaveText("# global");
  await paint(page);
  await expect(held).toHaveCount(1);
  await expect.poll(async () => {
    const heldBox = (await held.boundingBox())!, viewport = (await page.locator("#message-scroller").boundingBox())!;
    return Math.abs(heldBox.y - viewport.y - relativeTop);
  }).toBeLessThan(4);
  await expect(row(page, target)).toHaveCount(0);
  await expect.poll(() => ({targetReads, olderReads, newerReads})).toEqual({targetReads: 1, olderReads: 1, newerReads: 1});
  fail = false;
  await retry.click();
  await expect(page.locator("#messages-heading")).toHaveText("# ops");
  await expect(article(page, target)).toBeFocused();
  await expect(article(page, target)).toBeInViewport();
  const box = (await article(page, target).boundingBox())!, viewport = (await page.locator("#message-scroller").boundingBox())!;
  expect(box.x).toBeGreaterThanOrEqual(viewport.x);
  expect(box.y).toBeGreaterThanOrEqual(viewport.y);
  expect(box.x + box.width).toBeLessThanOrEqual(viewport.x + viewport.width);
  expect(box.y + box.height).toBeLessThanOrEqual(viewport.y + viewport.height);
  await topAligned(page, target); // R-6: the first unread sits at the top of the scroller, never centred.
  expect({targetReads, olderReads, newerReads}).toEqual({targetReads: 2, olderReads: 2, newerReads: 2});
  await expect(error).toHaveCount(0); await expect(retry).toHaveCount(0);
});

test("paging failure retains an explicit retry without automatic loops and succeeds at the same target", async ({page}) => {
  let fail = true, pages = 0;
  await page.route(messagesURL, async route => {
    const query = new URL(route.request().url()).searchParams;
    const around = query.get("at_or_before_sequence") === "3" && query.get("limit") === "60";
    const ordinary = query.get("at_or_before_sequence") === "100" && query.get("limit") === "100";
    if (query.get("channel_id") === "chn_global" && (around || ordinary)) {
      if (around) pages++;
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

  expect(pages).toBe(0);
  await page.getByRole("button", {name: "Dismiss unread navigation error", exact: true}).click();
  await expect(page.locator(".unread-bar")).toHaveCount(0);
});

test("initial delayed inbox still captures the older target before any presentation acknowledgment", async ({page}) => {
  let release!: () => void; const held = new Promise<void>(done => { release = done; });
  let acknowledgments = 0, scans = 0;
  await page.route(unreadURL, async route => { scans++; if (scans === 1) await held; await route.continue(); });
  await page.route(url => url.pathname.endsWith("/api/v1/members/human_self/inbox:seen"), route => { acknowledgments++; return route.continue(); });
  await page.reload();
  await expectWindowCount(page, 100);
  expect(acknowledgments).toBe(0);
  await personScroll(page); // AT-298: only a person's scroll before the late capture offers the bar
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
  // The unread anchor releases on reader input. Use a real wheel to reach the
  // second unread instead of setting scrollTop from the test.
  const scroller = page.locator("#message-scroller");
  const target = article(page, "unread_60");
  const isInView = () => target.evaluateAll(nodes => nodes.some(node => {
    const box = node.getBoundingClientRect();
    const viewport = node.closest("#message-scroller")!.getBoundingClientRect();
    return box.bottom > viewport.top && box.top < viewport.bottom;
  }));
  const box = await scroller.boundingBox();
  if (!box) throw new Error("Messages region is not visible");
  await page.mouse.move(box.x + box.width / 2, box.y + box.height / 2);
  for (let step = 0; step < 24 && !(await isInView()); step++) {
    const before = await scroller.evaluate(node => node.scrollTop);
    await page.mouse.wheel(0, Math.floor(box.height * 0.7));
    await expect.poll(() => scroller.evaluate(node => node.scrollTop)).toBeGreaterThan(before);
    await paint(page);
  }
  await expect(target).toBeInViewport();
  await readMessageEnd(page, row(page, "unread_60"));
  await page.getByRole("button", {name: "Jump to latest", exact: true}).click();
  await expect(article(page, "unread_200")).toBeInViewport();
  await expect(page.locator(".unread-divider")).toHaveCount(0);
  await settleSeen(page);
  await channels(page); await page.getByRole("button", {name: "For you", exact: true}).click();
  await channels(page); await page.locator(".channel-button").filter({hasText: "# global"}).click();
  await expect(page.locator(".unread-divider")).toHaveCount(0);
});

test("own send returns to latest and keeps the captured divider without recreating its banner", async ({page, request}) => {
  await request.post(`${mock}/test/persist-sends`, {data: {on: true}});
  await banner(page).click(); await expect(article(page)).toBeFocused();
  const text = page.getByRole("textbox", {name: "Message", exact: true});
  await text.fill("Own send while reading unread history");
  await page.getByRole("button", {name: "Send message", exact: true}).click();
  await expect.poll(async () => (await (await request.get(`${mock}/test/last-message`)).json())?.content?.text).toBe("Own send while reading unread history");
  await expect(text).toHaveValue(""); await expect(text).toBeFocused();
  await expect(page.locator("#message-scroller article").filter({hasText: "Own send while reading unread history"})).toBeInViewport();
  await expect(banner(page)).toHaveCount(0);
  // The virtual list need not keep unread_3 mounted while latest is visible.
  // Reach the captured row through the real scroll surface, then inspect the
  // retained boundary once that row is mounted.
  const captured = await reachMessage(page, targetID);
  await expect(captured).toBeInViewport();
  await expect(captured.getByText("New messages", {exact: true})).toHaveCount(1);
  await expect(page.locator(".unread-divider")).toHaveCount(1);
});

for (const theme of ["light", "dark"]) {
  test(`history Retry stays operable while the in-flow unread bar stays put in ${theme}`, async ({page}, info) => {
    if (info.project.name === "phone") await page.setViewportSize({width: 320, height: 568});
    await page.evaluate(theme => { document.documentElement.dataset.theme = theme; }, theme);
    let fail = true, intercepted = 0;
    await page.route(messagesURL, route => {
      const cursor = Number(new URL(route.request().url()).searchParams.get("at_or_before_sequence"));
      if(cursor === 100 && fail){intercepted++;return route.fulfill({status:503,json:{error:{code:"unavailable"}}});}
      return route.continue();
    });
    const scroller = page.locator("#message-scroller");
    await scroller.evaluate(element => { element.scrollTop = 0; });
    await expect(banner(page)).toBeVisible();
    await page.getByRole("button", {name: "Load older messages", exact: true}).click();
    await expect.poll(() => intercepted).toBe(1);
    const close = page.getByRole("button", {name: "Dismiss history error", exact: true});
    await expect(close).toBeVisible();
    const anchor = article(page, "unread_101");
    const y = (await anchor.boundingBox())!.y;
    const controlsHeight = (await page.locator(".history-paging").boundingBox())!.height;
    await close.focus(); await page.keyboard.press("Enter");
    const retry = page.getByRole("button", {name: "Retry", exact: true});
    await expect(retry).toBeFocused(); await expect(retry).toBeInViewport();
    await expect.poll(() => scroller.evaluate(element => element.scrollTop)).toBe(0);
    await expect.poll(async () => {
      const moved = y - (await anchor.boundingBox())!.y;
      const removed = controlsHeight - (await page.locator(".history-paging").boundingBox())!.height;
      return Math.abs(moved - removed);
    }).toBeLessThan(4);
    // Actual pointer click reproduces the original overlay regression.
    await retry.click(); await expect(close).toBeVisible(); await expect(close).toBeInViewport();
    await close.focus(); await expect(close).toBeFocused();

    await scroller.evaluate(element => { element.scrollTop = 220; }); await paint(page);
    const away = await firstVisibleArticle(page);
    const awayAnchor = article(page, away.id);
    await page.keyboard.press("Enter");
    await expect(retry).toBeFocused();
    await expect.poll(async () => Math.abs((await awayAnchor.boundingBox())!.y - away.top)).toBeLessThan(4);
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
    let failed = true, aroundAttempts = 0, historyAttempts = 0;
    await page.route(messagesURL, route => {
      const cursor = new URL(route.request().url()).searchParams.get("at_or_before_sequence");
      if (cursor !== "3" && cursor !== "100") return route.continue();
      if (cursor === "3") aroundAttempts++; else historyAttempts++;
      return failed ? route.fulfill({status: 503, json: {error: {code: "unavailable"}}}) : route.continue();
    });
    await banner(page).click();
    const unreadClose = page.getByRole("button", {name: "Dismiss unread navigation error", exact: true});
    await expect(unreadClose).toBeVisible(); await unreadClose.click();
    await expect(page.getByRole("alert")).toHaveCount(0);
    const scroller = page.locator("#message-scroller");
    await scroller.evaluate(element => { element.scrollTop = 0; });
    await page.getByRole("button", {name: "Load older messages", exact: true}).click();
    const historyRetry = page.getByRole("button", {name: "Retry", exact: true});
    await expect(historyRetry).toBeVisible();
    await expect.poll(() => historyAttempts).toBe(1);
    const anchor = article(page, "unread_101");
    const before = (await anchor.boundingBox())!.y;
    const relative = before - (await scroller.boundingBox())!.y;
    await historyRetry.click();
    await expect.poll(() => historyAttempts).toBe(2);
    const historyError = page.getByRole("alert").filter({hasText: "Couldn't load older messages."});
    await expect(historyError).toBeVisible();
    const close = page.getByRole("button", {name: "Dismiss history error", exact: true});
    await expect(close).toBeVisible();
    await expect.poll(async () => Math.abs((await anchor.boundingBox())!.y - before)).toBeLessThan(4);
    await expect.poll(async () => Math.abs((await anchor.boundingBox())!.y - (await scroller.boundingBox())!.y - relative)).toBeLessThan(4);

    const controlsHeight = (await page.locator(".history-paging").boundingBox())!.height;
    const beforeDismiss = (await anchor.boundingBox())!.y;
    await close.focus(); await page.keyboard.press("Enter");
    await expect(historyError).toHaveCount(0);
    await expect(historyRetry).toBeFocused(); await expect(historyRetry).toBeInViewport();
    await expect.poll(() => scroller.evaluate(element => element.scrollTop)).toBe(0);
    await expect.poll(async () => {
      const moved = beforeDismiss - (await anchor.boundingBox())!.y;
      const removed = controlsHeight - (await page.locator(".history-paging").boundingBox())!.height;
      return Math.abs(moved - removed);
    }).toBeLessThan(4);
    await historyRetry.click();
    await expect.poll(() => historyAttempts).toBe(3);
    await expect(historyError).toBeVisible(); await expect(historyError).toBeInViewport();
    await close.focus(); await page.keyboard.press("Enter");
    await expect(historyError).toHaveCount(0); await expect(historyRetry).toBeFocused();
    await scroller.evaluate(element => { element.scrollTop = 200; }); await paint(page);
    await scroller.evaluate(element => { element.scrollTop = 0; }); await paint(page);
    expect(historyAttempts).toBe(3); expect(aroundAttempts).toBe(1);
    failed = false;
    await page.getByRole("button", {name: "Retry unread navigation", exact: true}).click();
    await expect(article(page)).toBeFocused(); await expect(article(page)).toBeInViewport();
    await expect(row(page).getByText("New messages", {exact: true})).toHaveCount(1);
    expect(historyAttempts).toBe(3); expect(aroundAttempts).toBe(2);
  });

  test(`unread Retry, the disconnected notice and the visible history controls stack without overlap in ${theme}`, async ({page, request}, info) => {
    if (info.project.name === "phone") await page.setViewportSize({width: 320, height: 568});
    await page.evaluate(theme => { document.documentElement.dataset.theme = theme; }, theme);
    let intercepted = 0;
    await page.route(messagesURL, route => {
      const cursor = Number(new URL(route.request().url()).searchParams.get("at_or_before_sequence"));
      if(cursor === 3 || cursor === 100){if (cursor === 3) intercepted++;return route.fulfill({status:503,json:{error:{code:"unavailable"}}});}
      return route.continue();
    });
    await banner(page).click();
    await expect.poll(() => intercepted).toBe(1);
    const unreadRetry = page.getByRole("button", {name: "Retry unread navigation", exact: true});
    await expect(unreadRetry).toBeVisible();
    await page.locator("#message-scroller").evaluate(element => { element.scrollTop = 0; });
    await page.getByRole("button", {name: "Load older messages", exact: true}).click();
    const historyRetry = page.getByRole("button", {name: "Retry", exact: true});
    await historyRetry.click();
    await request.post(`${mock}/test/core-down`);
    await expect(page.locator(".connection")).toHaveAttribute("data-state", "lost");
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

    await request.post(`${mock}/test/core-up`);
  });
}

for (const theme of ["light", "dark"]) {
  test(`unread/no-unread/large-count/error/long-name are compact and accessible in ${theme}`, async ({page, request}, info) => {
    if (info.project.name === "phone") await page.setViewportSize({width: 320, height: 568});
    const setTheme = async () => {
      await page.evaluate(theme => { document.documentElement.dataset.theme = theme; }, theme);
      // The removed animations-disabled captures settled theme and drawer transitions before axe.
      await page.waitForFunction(() => document.getAnimations().every(animation =>
        animation.playState !== "running" || animation.effect?.getComputedTiming().iterations === Infinity));
    };
    await setTheme();
    await page.route(targetMessageURL, route => route.fulfill({status: 404, json: {error: {code: "not_found"}}}));
    await banner(page).focus(); await page.keyboard.press("Enter");
    await expect(page.getByRole("alert")).toContainText("Unread message is gone.");
    if (info.project.name === "desktop") {
      await page.locator("#message-scroller").focus();
      await expect(page.locator(".tooltip-layer")).toHaveCount(0, {timeout: 420});
    }

    const errors = await new AxeBuilder({page}).options({resultTypes: ["violations"]}).withTags(["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa"]).analyze();
    expect(errors.violations).toEqual([]);
    await page.unroute(targetMessageURL);
    await seed(request, []); await page.reload(); await expect(row(page, "unread_200")).toBeVisible();
    await setTheme(); await expect(banner(page)).toHaveCount(0);

    const many = Array.from({length: 1201}, (_, index) => message(index + 3, true));
    await request.post(`${mock}/test/mailbox`, {data: {history: many, inbox: {messages: [], has_more: false,
      next_after_sequence: 0, unseen_total: 0, unseen_urgent: 0}}});
    await page.reload(); await expect(banner(page)).toContainText("1201 unread messages");
    await setTheme();
    const snapshot = await (await request.get(`${mock}/test/snapshot`)).json();
    const name = "A channel with a very long name that must remain usable";
    snapshot.channels.find((item: {id: string}) => item.id === "chn_ops").name = name;
    await request.post(`${mock}/test/snapshot`, {data: snapshot});
    await seed(request, [3, 60], "chn_ops"); await page.reload();
    await channels(page);
    const action = page.getByRole("button", {name: new RegExp("^Jump to first unread in # A channel")});
    await expect(action).toBeVisible();
    await setTheme();
    const results = await new AxeBuilder({page}).options({resultTypes: ["violations"]}).withTags(["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa"]).analyze();
    expect(results.violations).toEqual([]);
  });
}
