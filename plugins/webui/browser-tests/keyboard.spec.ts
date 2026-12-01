import {settleSeen, watchSeen} from "./seen-helpers";
import {reachMessage} from "./conversation-window";
const messagesURL = (url: URL) => url.pathname.endsWith("/api/v1/messages");
import {openPaired, expectPageConnected} from "./auth-helpers";
import {expect, test, type Page} from "./csp-test";
import {firstVisibleArticle} from "./conversation-window";
import {touchDevice} from "./message-actions";
import {latestBeforeUnread, seedDemoRead, seedLongDemo} from "./readscroll-test-setup";
import {topAligned} from "./readscroll-fixture";

// Phase 6 of the Web UI polish plan: a keyboard-only walk of the whole page
// at every viewport. Each Tab stop must be on screen, not hidden under
// another element, and show a focus indicator; the walk must come back
// round (no trap outside a dialog); and the core tasks must be doable
// without a pointer.
const mock = `http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}`;
const sizes = [{width: 1440, height: 900}, {width: 850, height: 900}, {width: 833, height: 700}, {width: 390, height: 844}, {width: 320, height: 568}, {width: 640, height: 360}];

async function loadDemo(page: Page) {
  await openPaired(page);
  await expectPageConnected(page);
  await expect(page.locator("#message-scroller li[data-message-id]").first()).toBeVisible();
}

interface Stop { label: string; visible: boolean; covered: boolean; indicator: boolean }
// Describes the focused element after the browser has scrolled it into view.
async function focusedStop(page: Page): Promise<Stop | null> {
  return page.evaluate(() => {
    const element = document.activeElement as HTMLElement | null;
    if (!element || element === document.body) return null;
    const box = element.getBoundingClientRect();
    const x = Math.min(Math.max(box.left + box.width / 2, 0), innerWidth - 1);
    const y = Math.min(Math.max(box.top + box.height / 2, 0), innerHeight - 1);
    const visible = box.width > 0 && box.height > 0 && box.right > 0 && box.bottom > 0 && box.left < innerWidth && box.top < innerHeight;
    const hit = document.elementFromPoint(x, y);
    const covered = !(hit && (element.contains(hit) || hit.contains(element) || (element instanceof HTMLInputElement && element.labels?.[0]?.contains(hit))));
    const style = getComputedStyle(element);
    let indicator = (style.outlineStyle !== "none" && Number.parseFloat(style.outlineWidth) > 0) || style.boxShadow !== "none";
    // AT-361 / Alice's ruling: the phone textarea's visible ring is drawn
    // on its composer wrapper, rather than on the textarea itself.
    if (!indicator && innerWidth <= 640 && element.matches("textarea#composer-text:focus-visible") && element.parentElement?.matches(".composer-box")) {
      const ring = getComputedStyle(element.parentElement, "::before");
      indicator = ring.content !== "none" && ring.visibility === "visible" && Number(ring.opacity) > 0
        && ring.outlineStyle !== "none" && Number.parseFloat(ring.outlineWidth) > 0
        && ring.outlineColor !== "transparent" && ring.outlineColor !== "rgba(0, 0, 0, 0)"
        && ring.borderColor === ring.outlineColor;
    }
    const name = element.getAttribute("aria-label") ?? (element instanceof HTMLInputElement ? `${element.type} ${element.labels?.[0]?.textContent?.trim().slice(0, 30) ?? ""} @${Math.round(box.top)}` : element.textContent?.trim().slice(0, 40)) ?? "";
    return {label: `${element.tagName.toLowerCase()}${element.id ? `#${element.id}` : ""} "${name}"`, visible, covered, indicator};
  });
}

test.beforeEach(async ({request}) => {
  await request.post(`${mock}/test/reset`);
  await request.post(`${mock}/test/seed-demo`);
  await seedDemoRead(request); // nothing unread unless a case seeds its own: the demo opens at its latest message
});
test.afterAll(async ({request}) => { await request.post(`${mock}/test/reset`); });

// Presses Tab until the target holds focus, using keys only; fails if it is
// not reached within the bound (an unreachable control, or a lost focus).
// Bound the walk by the rendered controls, including the larger latest page.
async function tabTo(page: Page, target: ReturnType<Page["locator"]>) {
  const bound = await page.locator('button,input,select,textarea,a[href],[tabindex]').count() + 2;
  for (let index = 0; index < bound; index++) {
    // A virtual row can leave and re-enter the mounted range during the
    // walk. Check the current matches without waiting for an absent row,
    // so the next Tab can move the viewport and mount it again.
    if (await target.evaluateAll(nodes => nodes.some(node => node === document.activeElement))) return;
    await page.keyboard.press("Tab");
  }
  throw new Error(`not reached with ${bound} Tab presses: ${target}`);
}

test("native Tab focus leaves the in-flow unread bar in place, before deferred scroll-handler delivery", async ({page, request}, info) => {
  await page.setViewportSize({width: 833, height: 700});
  await seedLongDemo(request); await latestBeforeUnread(page);
  await loadDemo(page);
  const banner = page.getByRole("button", {name: /^Jump to first unread:/});
  await expect(banner).toBeVisible();
  const count = await banner.textContent();
  const scroller = page.locator("#message-scroller");
  await scroller.focus();
  expect(await scroller.evaluate(element => element.scrollTop)).toBeGreaterThan(0);
  let olderReads = 0;
  await page.route(messagesURL, route => {
    if (Number(new URL(route.request().url()).searchParams.get("at_or_before_sequence")) <= 100) olderReads++;
    return route.continue();
  });
  await page.evaluate(() => {
    const host = window as unknown as {__deferFocusScroll: boolean; __nativeFocusScrolls: number; __deliverFocusScroll: () => void};
    host.__deferFocusScroll = true; host.__nativeFocusScrolls = 0;
    window.addEventListener("scroll", event => {
      if (host.__deferFocusScroll && (event.target as Element).id === "message-scroller") {
        if (event.isTrusted) host.__nativeFocusScrolls++;
        event.stopImmediatePropagation();
      }
    }, true);
    host.__deliverFocusScroll = () => {
      host.__deferFocusScroll = false;
      document.querySelector("#message-scroller")!.dispatchEvent(new Event("scroll", {bubbles: false}));
    };
  });
  await page.keyboard.press("Tab");
  const older = page.getByRole("button", {name: "Load older messages", exact: true});
  await expect(older).toBeFocused();
  await expect.poll(() => page.evaluate(() => (window as unknown as {__nativeFocusScrolls: number}).__nativeFocusScrolls)).toBeGreaterThan(0);
  // Focus dispatch has completed; only native scroll-handler delivery is held.
  const centerHit = () => older.evaluate(element => {
    const box = element.getBoundingClientRect();
    const hit = document.elementFromPoint(box.x + box.width / 2, box.y + box.height / 2);
    return {control: Boolean(hit && element.contains(hit)), hit: hit?.tagName + "." + hit?.className,
      button: box.toJSON(), paging: element.parentElement!.getBoundingClientRect().toJSON()};
  });
  const hit = await centerHit();
  const stop = await focusedStop(page);
  await info.attach("post-focus-hit.json", {body: JSON.stringify({stop, hit}), contentType: "application/json"});
  expect(hit.control).toBe(true);
  expect(stop).toMatchObject({visible: true, covered: false, indicator: true});
  const visible = await firstVisibleArticle(page);
  const anchor = page.locator(`#message-scroller [data-message-id="${visible.id}"] article`);
  const y = visible.top;
  const relative = y - (await scroller.boundingBox())!.y;
  await page.evaluate(() => (window as unknown as {__deliverFocusScroll: () => void}).__deliverFocusScroll());
  await page.evaluate(() => new Promise<void>(done => requestAnimationFrame(() => requestAnimationFrame(() => done()))));
  await expect(older).toBeFocused();
  expect(await focusedStop(page)).toMatchObject({visible: true, covered: false});
  expect((await centerHit()).control).toBe(true);
  expect(Math.abs((await anchor.boundingBox())!.y - y)).toBeLessThan(4);
  expect(Math.abs((await anchor.boundingBox())!.y - (await scroller.boundingBox())!.y - relative)).toBeLessThan(4);
  expect(olderReads).toBe(0);
  await scroller.evaluate(element => { element.scrollTop = 220; });
  await expect(banner).toBeVisible();
  await page.getByRole("textbox", {name: "Message", exact: true}).focus();
  await expect(banner).toBeVisible(); await expect(banner).toHaveText(count!);
  expect(olderReads).toBe(0);
});

test("landscape focus keeps the captured unread action in place even after the live badge clears", async ({page, request}, info) => {
  await page.setViewportSize({width: 640, height: 360});
  // This case is about the captured unread entry: restore the demo's own unread and offer the bar (a scroll precedes the late summary).
  await request.post(`${mock}/test/seed-demo`); await latestBeforeUnread(page);
  // Use one receipt source for the legacy page inbox and the new unread summary.
  await request.post(`${mock}/test/derived-inbox`, {data:{on:true}});
  // P-2: capture the same initial unread summary as the page, before presentation Seen.
  const unread = await (await request.get(`${mock}/test/room/api/v1/members/human_self/unread`)).json();
  const history = (await (await request.get(`${mock}/test/room/api/v1/messages?channel_id=chn_global`)).json()).messages;
  const unseenIDs = history.filter((m: {id:string;read_state:Array<{member_id:string;seen_at:string|null}>})=>m.read_state.some(r=>r.member_id==='human_self'&&r.seen_at===null)).map((m:{id:string})=>m.id);
  watchSeen(page);
  await loadDemo(page);
  await settleSeen(page);
  const earliest = {id: unread.channels.find((c:{channel_id:string})=>c.channel_id==="chn_global").first_unread_message_id};
  const banner = page.getByRole("button", {name: /^Jump to first unread:/});
  await expect(banner).toBeVisible(); const count = await banner.textContent();
  const target = page.locator(`#message-scroller li[data-message-id="${earliest.id}"]`);
  await expect(target).toHaveCount(0);
  // Another viewer sends Seen: the mock lowers its inbox totals and emits read-state events.
  const seen = await request.post(`${mock}/test/room/api/v1/members/human_self/inbox:seen`, {data:{ids:unseenIDs}});
  expect(seen.ok()).toBe(true);
  expect((await seen.json()).items.every((item:{state:string})=>item.state==="seen")).toBe(true);
  const snapshot = await (await request.get(`${mock}/test/snapshot`)).json();
  await request.post(`${mock}/test/append-message`, {data: {id: "focus_badge_zero", accepted_sequence: snapshot.through_sequence + 1,
    sender_member_id: "mem_codex", channel_id: "chn_global", recipient_member_ids: [], content: {format: "text/plain", text: "Passive refresh completed"},
    priority: "normal", reply_to_message_id: null, created_at: "2026-10-13T12:00:00Z", read_state: []}});
  await expect(page.locator('#message-scroller li[data-message-id="focus_badge_zero"]')).toHaveCount(0);
  await expect(page.locator('.channel-unread-action[aria-label^="Jump to first unread in # global:"]')).toHaveCount(0);
  await expect(banner).toHaveText(count!);
  const draft = page.getByRole("textbox", {name: "Message", exact: true});
  await draft.fill("Landscape draft stays intact");
  await page.evaluate(() => new Promise<void>(done => requestAnimationFrame(() => requestAnimationFrame(() => done()))));
  let olderReads = 0, exactReads = 0, acknowledgments = 0;
  page.on("request", request => {
    const url = new URL(request.url());
    // P5 R-22/R-28: presentation uses the passive Seen write.
    if (url.pathname.endsWith("inbox:seen")) acknowledgments++;
    if (url.pathname.endsWith(`/messages/${earliest.id}`)) exactReads++;
    if (url.pathname.endsWith("/messages") && Number(url.searchParams.get("at_or_before_sequence")) <= 40) olderReads++;
  });
  const scroller = page.locator("#message-scroller");
  const outside = page.getByRole("button", {name: "Edit channel", exact: true});
  // The unread bar is in the flow before the messages, so it is the next Tab stop after the header's edit button.
  await outside.focus(); await page.keyboard.press("Tab"); await expect(banner).toBeFocused();
  await page.keyboard.press("Tab"); await expect(scroller).toBeFocused();
  expect(await focusedStop(page)).toMatchObject({visible: true, covered: false, indicator: true});
  await expect(banner).toBeVisible();
  await page.keyboard.press("Shift+Tab"); await expect(banner).toBeFocused(); await expect(banner).toHaveText(count!);
  await page.keyboard.press("Shift+Tab"); await expect(outside).toBeFocused();
  await page.keyboard.press("Tab"); await page.keyboard.press("Tab"); await expect(scroller).toBeFocused(); await expect(banner).toBeVisible();
  await page.evaluate(() => {
    const host = window as unknown as {__bannerFlashes: number}; host.__bannerFlashes = 0;
    new MutationObserver(records => { for (const record of records) for (const node of record.addedNodes) {
      if (node instanceof Element && (node.matches(".unread-navigation-banner") || node.querySelector(".unread-navigation-banner"))) host.__bannerFlashes++;
    }}).observe(document.querySelector(".message-pane")!, {subtree: true, childList: true});
  });
  const firstQuote = page.locator("#message-scroller .reply-quote button").first();
  const quoteMessageID = await firstQuote.evaluate(element => element.closest<HTMLElement>("li[data-message-id]")!.dataset.messageId!);
  const quote = page.locator(`#message-scroller li[data-message-id="${quoteMessageID}"] .reply-quote button`);
  await tabTo(page, quote);
  const quoteHit = await quote.evaluate(element => { const box = element.getBoundingClientRect(); const hit = document.elementFromPoint(box.x + box.width / 2, box.y + box.height / 2); return {control: Boolean(hit && element.contains(hit)), box: box.toJSON(), hit: hit?.className}; });
  await info.attach("landscape-quote-hit.json", {body: JSON.stringify(quoteHit), contentType: "application/json"});
  expect(quoteHit.control).toBe(true); expect(await focusedStop(page)).toMatchObject({visible: true, covered: false, indicator: true});
  await page.keyboard.press("Tab"); await expect(banner).toBeVisible();
  await page.keyboard.press("Shift+Tab"); await expect(quote).toBeFocused(); await expect(banner).toBeVisible();
  expect(await page.evaluate(() => (window as unknown as {__bannerFlashes: number}).__bannerFlashes)).toBe(0);
  const before = (await quote.boundingBox())!.y, relative = before - (await scroller.boundingBox())!.y;
  await draft.focus(); await expect(banner).toHaveText(count!);
  expect(Math.abs((await quote.boundingBox())!.y - before)).toBeLessThan(4);
  expect(Math.abs((await quote.boundingBox())!.y - (await scroller.boundingBox())!.y - relative)).toBeLessThan(4);
  expect({olderReads, exactReads, acknowledgments}).toEqual({olderReads: 0, exactReads: 0, acknowledgments: 0});
  // Native Tab may mount the captured row while walking the virtual window;
  // only the explicit unread action reveals and focuses it.
  await banner.focus(); await page.keyboard.press("Enter");
  await expect(target).toHaveCount(1);
  await expect(target.locator("article")).toBeFocused(); await expect(target.locator("article")).toBeInViewport();
  await expect(target.getByText("New messages", {exact: true})).toHaveCount(1);
  await expect(draft).toHaveValue("Landscape draft stays intact");
  expect(exactReads).toBe(0); expect(olderReads).toBe(0);
});

test("passive For you remount keeps the unread bar without reading focus; explicit channel entry focuses its unread target", async ({page, request}) => {
  await page.setViewportSize({width: 1280, height: 360});
  // b3758db: returning to global recaptures an unread message never loaded/Seen.
  const history = await seedLongDemo(request); await latestBeforeUnread(page);
  const unread = {...history.find((item: {id: string}) => item.id === "msg_000"), read_state: [{member_id: "human_self", seen_at: null, reply_state: null, replied_at: null}]};
  expect(unread.id).toBe("msg_000");
  expect((await request.post(`${mock}/test/mailbox`, {data: {history: history.map((item: {id: string}) => item.id === unread.id ? unread : item), inbox: {messages: [unread], has_more: false, next_after_sequence: 1, unseen_total: 1, unseen_urgent: 1}}})).ok()).toBe(true);
  await loadDemo(page);
  const banner = page.getByRole("button", {name: /^Jump to first unread:/});
  const scroller = page.locator("#message-scroller");
  await expect(banner).toBeVisible();
  await scroller.focus(); await expect(banner).toBeVisible();
  await page.getByRole("button", {name: "For you", exact: true}).click();
  await expect(page.locator("#messages-heading")).toHaveText("For you");
  await expect(scroller).toHaveCount(0);
  await page.locator(".channel-button").filter({hasText: "# global"}).click();
  await expect(page.locator("#messages-heading")).toHaveText("# global");
  expect(await scroller.evaluate(element => element.contains(document.activeElement))).toBe(false);
  await expect(banner).toBeVisible();
  await scroller.focus(); await expect(banner).toBeVisible();
  await page.locator(".channel-button").filter({hasText: "# ops"}).click();
  await expect(page.locator("#messages-heading")).toHaveText("# ops");
  await page.locator(".channel-button").filter({hasText: "# global"}).click();
  await expect(page.locator("#messages-heading")).toHaveText("# global");
  await expect(page.locator(`#message-scroller li[data-message-id="${unread.id}"] article`)).toBeFocused();
  await topAligned(page, unread.id);
  await expect(banner).toHaveCount(0);
});

test("remote removal of focused channel content restores the captured unread action", async ({page, request}, info) => {
  await page.setViewportSize({width: 640, height: 360});
  const history = await seedLongDemo(request); await latestBeforeUnread(page);
  expect(history).toHaveLength(200);
  const original = {...history[0], id: "ops_original", channel_id: "chn_ops", accepted_sequence: 201,
    recipient_member_ids: [], read_state: [], content: {format: "text/plain", text: "Original ops message"}};
  const reply = {...original, id: "ops_reply", accepted_sequence: 202, reply_to_message_id: original.id,
    content: {format: "text/plain", text: "A reply in ops"}};
  // P5 R-33/R-34: the unread entry and loaded history share a null Seen fact.
  const unread = {...history[0], read_state: [{member_id: "human_self", seen_at: null, reply_state: null, replied_at: null}]};
  const inbox = {messages: [unread], has_more: false, next_after_sequence: 1, unseen_total: 1, unseen_urgent: 0};
  // The single unread entry is a history receipt, the source of /unread.
  for (const item of history) item.read_state = item.id === unread.id ? unread.read_state
    : item.read_state.map((receipt: {member_id: string; seen_at: string | null}) => receipt.member_id === "human_self"
      ? {...receipt, seen_at: receipt.seen_at ?? "2026-10-22T12:00:00Z"} : receipt);
  await request.post(`${mock}/test/mailbox`, {data: {history: [...history, original, reply], inbox}});
  const setupSnapshot = await (await request.get(`${mock}/test/snapshot`)).json();
  await request.post(`${mock}/test/snapshot?notify=0`, {data: {...setupSnapshot, through_sequence: 202}});
  await loadDemo(page);
  const banner = page.getByRole("button", {name: /^Jump to first unread:/});
  await expect(banner).toContainText("1 unread message");
  await page.getByRole("button", {name: "Channels", exact: true}).click();
  await page.locator(".channel-button").filter({hasText: "# ops"}).click();
  await expect(page.locator("#messages-heading")).toHaveText("# ops");
  const quote = page.locator('#message-scroller li[data-message-id="ops_reply"] .reply-quote button');
  await quote.focus(); await expect(quote).toBeFocused();
  const snapshot = await (await request.get(`${mock}/test/snapshot`)).json();
  snapshot.channels = snapshot.channels.filter((channel: {id: string}) => channel.id !== "chn_ops");
  await request.post(`${mock}/test/mailbox`, {data: {history, inbox}});
  await request.post(`${mock}/test/snapshot?notify=0`, {data: snapshot});
  await request.post(`${mock}/test/p6-event`, {data:{event_type:"channel.deleted",resource_type:"channel",resource_id:"chn_ops"}});
  await request.post(`${mock}/test/append-message`, {data: {...history[0], id: "remote_channel_removed", accepted_sequence: 203,
    recipient_member_ids: [], read_state: [], reply_to_message_id: null, content: {format: "text/plain", text: "Ops channel was removed"}}});
  await expect(page.locator("#messages-heading")).toHaveText("# global");
  await expect(quote).toHaveCount(0);
  await expect(page.locator('#message-scroller li[data-message-id="remote_channel_removed"]')).toHaveCount(1);
  // The fallback channel opens at its latest page and follows the arrived row to the bottom; compare after that layout has settled.
  const settled = () => page.locator("#message-scroller").evaluate(async el => { const t = el.scrollTop; await new Promise(r => setTimeout(r, 300)); return el.scrollTop === t; });
  await expect.poll(settled, {message: "the arrival's layout settles"}).toBe(true);
  const draft = page.getByRole("textbox", {name: "Message", exact: true});
  await draft.focus(); await expect(draft).toBeFocused();
  const geometry = await page.locator("#message-scroller").evaluate(scroller => {
    const box = scroller.getBoundingClientRect(), paging = scroller.querySelector(".history-paging")?.getBoundingClientRect();
    return {readingHasFocus: scroller.contains(document.activeElement), pagingVisible: Boolean(paging && paging.bottom > box.top && paging.top < box.bottom), scrollTop: scroller.scrollTop};
  });
  await info.attach("removed-focus-geometry.json", {body: JSON.stringify(geometry), contentType: "application/json"});
  expect(geometry).toMatchObject({readingHasFocus: false, pagingVisible: false});
  await expect(banner).toBeVisible(); await expect(banner).toContainText("1 unread message");
  // Restoring presentation must not transfer focus, scroll, or reveal by itself.
  await expect(draft).toBeFocused();
  expect(await page.locator("#message-scroller").evaluate(element => element.scrollTop)).toBe(geometry.scrollTop);
  await expect(page.locator(`#message-scroller li[data-message-id="${unread.id}"]`)).toHaveCount(0);
  await banner.click();
  const target = page.locator(`#message-scroller li[data-message-id="${unread.id}"]`);
  await expect(target.locator("article")).toBeFocused(); await expect(target.locator("article")).toBeInViewport();
  await expect(target.getByText("New messages", {exact: true})).toHaveCount(1);
});

// Hold only the existing folded-focus reveal callback, during its native
// focus dispatch. Unrelated animation work continues at normal delivery.
test("native Tab reveals folded Copy at commit before deferred reveal-frame delivery", async ({page}, info) => {
  await page.setViewportSize({width: 640, height: 360});
  await loadDemo(page);
  await reachMessage(page, "msg_055");
  const draft = page.getByRole("textbox", {name: "Message", exact: true});
  await draft.fill("Fold focus preserves this draft");
  const row = page.locator('#message-scroller li[data-message-id="msg_055"]');
  const body = row.locator(".message-content");
  const prior = row.locator(".reply-quote button");
  await tabTo(page, prior);
  await expect(prior).toBeFocused();
  await expect(body).toHaveAttribute("data-folded", "true");
  const copy = row.getByRole("button", {name: "Copy code", exact: true});
  const identity = await copy.elementHandle();
  await page.evaluate(() => {
    const host = window as unknown as {__foldProbe: {trustedTab: boolean; trustedFocus: boolean; held: number; release: () => void}};
    const nativeRAF = window.requestAnimationFrame.bind(window);
    const held: FrameRequestCallback[] = [];
    let transitionTarget: Element | null = null;
    let transitionBody: Element | null = null;
    let unrelatedDelivered = 0;
    const registrations: {source: string; activeTarget: boolean; folded: string | null}[] = [];
    host.__foldProbe = {trustedTab: false, trustedFocus: false, held: 0, release: () => {
      transitionTarget = null; transitionBody = null;
      window.requestAnimationFrame = nativeRAF;
      for (const callback of held.splice(0)) nativeRAF(callback);
    }};
    window.addEventListener("keydown", event => {
      if (event.key === "Tab" && !event.shiftKey) host.__foldProbe.trustedTab = event.isTrusted;
    }, {capture: true, once: true});
    window.addEventListener("focusin", event => {
      const target = event.target as Element;
      if (event.isTrusted && target.matches('li[data-message-id="msg_055"] .code-copy') && target.closest(".message-content")?.getAttribute("data-folded") === "true") {
        transitionTarget = target;
        transitionBody = target.closest(".message-content");
        host.__foldProbe.trustedFocus = true;
      }
    }, true);
    window.addEventListener("focusout", event => {
      if (event.target === transitionTarget) { transitionTarget = null; transitionBody = null; }
    }, true);
    Object.defineProperties(host.__foldProbe, {
      registrations: {get: () => registrations}, unrelatedDelivered: {get: () => unrelatedDelivered}
    });
    window.requestAnimationFrame = callback => {
      // Match only the old reveal operation; never hold pointer anchoring or
      // other RAF work. The corrected implementation need not queue a frame.
      const source = Function.prototype.toString.call(callback);
      const activeTarget = transitionTarget === document.activeElement && Boolean(transitionTarget?.isConnected && transitionBody?.contains(transitionTarget));
      if (transitionTarget) registrations.push({source, activeTarget, folded: transitionBody!.getAttribute("data-folded")});
      if (activeTarget && source.includes("scrollTop=0") && source.includes('scrollIntoView({block:"nearest"})')) {
        held.push(callback); host.__foldProbe.held++;
        return -host.__foldProbe.held;
      }
      return nativeRAF(callback);
    };
    window.requestAnimationFrame(() => { unrelatedDelivered++; });
  });
  try {
    await page.keyboard.press("Tab");
    // One immediate sample, without a polling assertion or a reveal-frame wait.
    const geometry = await copy.evaluate(element => {
      const host = window as unknown as {__foldProbe: {trustedTab: boolean; trustedFocus: boolean; held: number; registrations: unknown[]; unrelatedDelivered: number}};
      const box = element.getBoundingClientRect();
      const pane = document.querySelector("#message-scroller")!.getBoundingClientRect();
      const x = box.left + box.width / 2, y = box.top + box.height / 2;
      const hit = document.elementFromPoint(x, y);
      return {registrations: host.__foldProbe.registrations, unrelatedDelivered: host.__foldProbe.unrelatedDelivered, trustedTab: host.__foldProbe.trustedTab, trustedFocus: host.__foldProbe.trustedFocus, held: host.__foldProbe.held,
        connected: element.isConnected, focused: document.activeElement === element,
        folded: element.closest(".message-content")!.getAttribute("data-folded"), box: box.toJSON(), pane: pane.toJSON(),
        centerInPane: x >= pane.left && x < pane.right && y >= pane.top && y < pane.bottom,
        hit: Boolean(hit && element.contains(hit))};
    });
    await info.attach("fold-focus-before-frame.json", {body: JSON.stringify(geometry, null, 2), contentType: "application/json"});
    expect(geometry).toMatchObject({trustedTab: true, trustedFocus: true, connected: true, focused: true, folded: "false", centerInPane: true, hit: true});
    expect(geometry.held).toBeLessThanOrEqual(1);
    await expect.poll(() => page.evaluate(() => (window as unknown as {__foldProbe: {unrelatedDelivered: number}}).__foldProbe.unrelatedDelivered)).toBeGreaterThan(0);
    expect(await identity!.evaluate(element => element === document.activeElement)).toBe(true);
    await expect(draft).toHaveValue("Fold focus preserves this draft");
  } finally {
    await page.evaluate(() => (window as unknown as {__foldProbe: {release: () => void}}).__foldProbe.release());
  }
  await page.keyboard.press("Tab");
  await expect(row.getByRole("group", {name: "Code block", exact: true})).toBeFocused();
  expect(await focusedStop(page)).toMatchObject({visible: true, covered: false, indicator: true});
});

for (const size of sizes) {
  test(`every Tab stop is visible, unobscured and indicated, and the walk returns to the first at ${size.width}×${size.height}`, async ({page}) => {
    if (size.width === 850 && size.height === 900) test.setTimeout(45_000);
    await page.setViewportSize(size);
    const settleRoomReadState = size.width === 850 && size.height === 900;
    if (settleRoomReadState) watchSeen(page);
    await loadDemo(page);
    if (settleRoomReadState) {
      await settleSeen(page);
      await expect(page.locator(".channel-unread-action")).toHaveCount(0);
      await expect(page.getByRole("button", {name: /^Jump to first unread:/})).toHaveCount(0);
    }
    const problems: string[] = [];
    const seen: string[] = [];
    await page.keyboard.press("Tab");
    // The first stop, kept by identity: the walk must come back to it.
    const first = await page.evaluateHandle(() => document.activeElement!);
    let returnedToFirst = false;
    let bodyStops = 0;
    const bound = await page.locator('button,input,select,textarea,a[href],[tabindex]').count() + 2;
    for (let index = 0; index < bound; index++) {
      if (index > 0) {
        await page.keyboard.press("Tab");
        if (await first.evaluate((node) => node === document.activeElement)) { returnedToFirst = true; break; }
      }
      const stop = await focusedStop(page);
      // Chromium passes focus through the document once per cycle.
      if (!stop) { bodyStops++; continue; }
      seen.push(stop.label);
      if (!stop.visible) problems.push(`off screen: ${stop.label}`);
      else if (stop.covered) problems.push(`covered: ${stop.label}`);
      if (!stop.indicator) problems.push(`no focus indicator: ${stop.label}`);
    }
    expect(returnedToFirst, "the walk comes back to the first stop").toBe(true);
    expect(bodyStops, "focus passes through the document at most once").toBeLessThanOrEqual(1);
    expect(seen.length).toBeGreaterThan(10);
    expect(problems).toEqual([]);
  });

  test(`a message is replied to and sent with Tab and Enter alone at ${size.width}×${size.height}`, async ({page, request}) => {
    await page.setViewportSize(size);
    await loadDemo(page);
    await page.keyboard.press("Tab");
    // Chromium can pass focus through the document before entering the page.
    // The skip link must still be the first actual control in the Tab order.
    const skipMessages = page.getByRole("link", {name: /Skip to messages/i});
    if (!await skipMessages.evaluate((element) => element === document.activeElement)) {
      expect(await page.evaluate(() => document.activeElement === document.body)).toBe(true);
      await page.keyboard.press("Tab");
    }
    await expect(skipMessages).toBeFocused();
    await page.keyboard.press("Enter");
    const scroller = page.locator("#message-scroller");
    await expect(scroller).toBeFocused();
    // The skip link returns to the latest virtual range. Reach the target
    // after that navigation so the row stays mounted for the keyboard walk.
    const message = await reachMessage(page, "msg_079");
    await expect(scroller).toBeFocused();
    // With a pointer the Reply button is a Tab stop of the row; on touch the row's one stop is the overflow button, whose sheet opens on Enter with Reply first.
    const touch = await touchDevice(page);
    await tabTo(page, message.getByRole("button", {name: touch ? "Message actions" : "Reply", exact: true}));
    await page.keyboard.press("Enter");
    if (touch) {
      // The sheet (below 640 px) or the menu (above) opens with Reply focused.
      await expect.poll(() => page.evaluate(() => document.activeElement?.textContent?.trim())).toBe("Reply");
      await page.keyboard.press("Enter");
    }
    await expect(page.locator("#composer-text")).toBeFocused();
    await page.keyboard.type("Keyboard-only reply");
    await page.keyboard.press("Control+Enter");
    await expect.poll(async () => (await (await request.get(`${mock}/test/last-message`)).json())?.content?.text).toBe("Keyboard-only reply");
  });

  test(`every dialog is reached, held and left with the keyboard at ${size.width}×${size.height}`, async ({page}) => {
    await page.setViewportSize(size);
    await loadDemo(page);
    for (const [opener, dialog] of [["Edit channel", /^# /], ["Settings", "Settings"]] as const) {
      const phoneSettings = opener === "Settings" && size.width <= 640;
      const button = page.getByRole("button", {name: phoneSettings ? "More" : opener, exact: true});
      await tabTo(page, button);
      await page.keyboard.press("Enter");
      if (phoneSettings) {
        const menu = page.getByRole("menu");
        await expect(menu).toBeVisible();
        const settings = menu.getByRole("menuitem", {name: "Settings", exact: true});
        const count = await menu.getByRole("menuitem").count();
        for (let index = 0; index <= count && !await settings.evaluate(el => el === document.activeElement); index++)
          await page.keyboard.press("ArrowDown");
        await expect(settings).toBeFocused();
        await page.keyboard.press("Enter");
      }
      const panel = page.getByRole("dialog", {name: dialog});
      await expect(panel.getByRole("button", {name: "Close"})).toBeFocused();
      for (let index = 0; index < 60; index++) {
        await page.keyboard.press("Tab");
        // Base UI's focus guards hand focus back on the next frame: it must be inside the dialog within a second.
        await expect.poll(() => panel.evaluate((element) => element.contains(document.activeElement) ? "" : `${document.activeElement?.tagName} ${document.activeElement?.textContent?.slice(0, 40)}`), {message: `${opener}: Tab ${index + 1} left the dialog`, timeout: 1000}).toBe("");
      }
      await page.keyboard.press("Escape");
      await expect(panel).toHaveCount(0);
      await expect(button).toBeFocused();
    }
  });
}

test("landmarks and headings give screen-reader users a map of the page", async ({page, request}) => {
  // 6924946 / X-7: this heading-map arm needs a configured project title.
  const configured = await request.post(`${mock}/test/project-config`, {data: {display_name: "Teamup"}});
  expect(configured.ok()).toBe(true);
  await loadDemo(page);
  await expect(page.getByRole("banner")).toHaveCount(1);
  await expect(page.getByRole("main")).toHaveCount(1);
  await expect(page.getByRole("navigation", {name: "Skip links"})).toHaveCount(1);
  // On a phone the channel and people drawers join the tree when opened.
  const drawers = page.viewportSize()!.width >= 600 ? 1 : 0;
  await expect(page.getByRole("navigation", {name: "Room navigation"})).toHaveCount(drawers);
  await expect(page.getByRole("complementary", {name: "Members"})).toHaveCount(drawers);
  await expect(page.getByRole("region", {name: "Messages in # global"})).toHaveCount(1);
  await expect(page.getByRole("form", {name: "Compose in # global"})).toHaveCount(1);
  const levels = await page.evaluate(() => [...document.querySelectorAll("h1, h2, h3, h4, h5, h6")].map((heading) => Number(heading.tagName[1])));
  expect(levels.filter((level) => level === 1)).toHaveLength(1);
  // No heading skips a level below the one before it.
  levels.forEach((level, index) => { if (index > 0) expect(level, `heading ${index + 1}`).toBeLessThanOrEqual(levels[index - 1] + 1); });
});
