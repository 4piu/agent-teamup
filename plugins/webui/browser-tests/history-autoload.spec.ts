import {openSettings as openRoomSettings, toggleChoiceAtPaintedCenter} from "./phone-controls";
const messagesURL = (url: URL) => url.pathname.endsWith("/api/v1/messages");
import {openPaired} from "./auth-helpers";
import AxeBuilder from "@axe-core/playwright";
import {expect, test, type Page} from "./csp-test";
import {expectWindowCount, firstVisibleArticle} from "./conversation-window";

const mock = `http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}`;
const rows = (page: Page) => page.locator("#message-scroller li[data-message-id]");
const scroller = (page: Page) => page.locator("#message-scroller");
const paint = (page: Page) => page.evaluate(() => new Promise<void>(done => requestAnimationFrame(() => requestAnimationFrame(() => done()))));
async function up(page: Page) {
  await scroller(page).hover();
  // Reach the boundary with native input even when the 100-row window is taller than one delta.
  const steps = Math.ceil(await scroller(page).evaluate(element => element.scrollHeight) / 10000) + 2;
  for (let step = 0; step < steps; step++) {
    await page.mouse.wheel(0, -10000); await paint(page);
    if (await scroller(page).evaluate(element => element.scrollTop <= 64)) break;
  }
}
async function channel(page: Page, name: string) {
  const toggle = page.getByRole("button", {name: "Channels", exact: true});
  if (await toggle.isVisible() && await toggle.getAttribute("aria-expanded") !== "true") await toggle.click();
  await page.locator(".channel-button").filter({hasText: `# ${name}`}).click();
}
async function settings(page: Page) {
  await openRoomSettings(page);
  return page.getByRole("checkbox", {name: "Load more messages on scroll", exact: true});
}
const older = (url: string) => {
  const query = new URL(url).searchParams;
  return query.get("channel_id") === "chn_global" && query.has("at_or_before_sequence") && Number(query.get("at_or_before_sequence")) <= 100;
};
test.beforeEach(async ({request, page}) => {
  await page.addInitScript(() => {
    const events: Array<{type: string; top: number}> = [];
    (window as unknown as {historyEvents: typeof events}).historyEvents = events;
    for (const type of ["wheel", "keydown", "touchmove", "scroll", "scrollend"]) {
      document.addEventListener(type, event => {
        const element = document.querySelector("#message-scroller");
        if (element && (event.target === element || element.contains(event.target as Node))) events.push({type, top: element.scrollTop});
      }, true);
    }
  });
  await request.post(`${mock}/test/reset`);
  await request.post(`${mock}/test/seed-demo`);
  // Keep two real pages under R-7's 100-message size, with no unread-open jump.
  const {demoRoom} = await import("./demo-room.mjs");
  const demo = demoRoom();
  const history = Array.from({length: 200}, (_, index) => ({...demo.history[index % 80], id: `history_${index + 1}`, accepted_sequence: index + 1,
    reply_to_message_id: null, read_state: demo.history[index % 80].read_state.map((receipt: {member_id: string}) => ({...receipt, seen_at: "2026-11-01T04:00:00Z"}))}));
  await request.post(`${mock}/test/mailbox`, {data: {history, inbox: {messages: [], has_more: false, next_after_sequence: 200, unseen_total: 0, unseen_urgent: 0}}});
  await openPaired(page);
  await expectWindowCount(page, 100);
});

test.afterEach(async ({page}, info) => {
  await info.attach("history-input-scroll-order", {body: JSON.stringify(await page.evaluate(() =>
    (window as unknown as {historyEvents: unknown[]}).historyEvents), null, 2), contentType: "application/json"});
});

test("default on loads one bounded page from actual scrolling and preserves anchor, focus and draft", async ({page}) => {
  let release!: () => void;
  const held = new Promise<void>(done => { release = done; });
  let calls = 0;
  await page.route(messagesURL, async route => {
    if (older(route.request().url())) { calls++; await held; }
    await route.continue();
  });
  const draft = page.getByRole("textbox", {name: "Message", exact: true});
  await draft.fill("Keep my draft");
  await paint(page);
  expect(calls).toBe(0);
  await up(page);
  await expect.poll(() => calls).toBe(1);
  const {id, top: before} = await firstVisibleArticle(page);
  await page.mouse.wheel(0, -1000);
  expect(calls).toBe(1);
  release();
  await expectWindowCount(page, 200);
  await expect.poll(async () => Math.abs((await page.locator(`[data-message-id="${id}"] article`).boundingBox())!.y - before)).toBeLessThan(4);
  await expect(draft).toHaveValue("Keep my draft");
  await expect(draft).toBeFocused();
  await expect(page.getByRole("button", {name: "Load older messages", exact: true})).toHaveCount(0);
  await up(page); await paint(page);
  expect(calls).toBe(1);
});

test("persisted off keeps keyboard/manual paging and can be changed back on", async ({page}) => {
  const choice = await settings(page);
  await expect(choice).toBeChecked();
  await toggleChoiceAtPaintedCenter(page, choice);
  await expect(choice).not.toBeChecked();
  await page.reload();
  await expectWindowCount(page, 100);
  await up(page); await paint(page);
  await expectWindowCount(page, 100);
  const button = page.getByRole("button", {name: "Load older messages", exact: true});
  await button.focus(); await page.keyboard.press("Enter");
  await expectWindowCount(page, 200);
  await expect(scroller(page)).toBeFocused();
  await expect(await settings(page)).not.toBeChecked();
  const reopened = page.getByRole("checkbox", {name: "Load more messages on scroll", exact: true});
  await toggleChoiceAtPaintedCenter(page, reopened);
  await expect(reopened).toBeChecked();
  await page.reload();
  await expect(await settings(page)).toBeChecked();
});

test("a native keyboard Home pages while programmatic reposition after scrollend does not", async ({page}) => {
  let calls = 0;
  await page.route(messagesURL, route => { if (older(route.request().url())) calls++; return route.continue(); });
  await paint(page);
  await page.evaluate(() => { (window as unknown as {historyEvents: unknown[]}).historyEvents.length = 0; });
  await scroller(page).hover(); await page.mouse.wheel(0, -100); await paint(page);
  await expect.poll(() => page.evaluate(() =>
    (window as unknown as {historyEvents: Array<{type: string}>}).historyEvents.at(-1)?.type)).toBe("scrollend");
  await scroller(page).evaluate(element => { element.scrollTop = 0; }); await paint(page);
  expect(calls).toBe(0);
  await scroller(page).evaluate(element => { element.scrollTop = element.clientHeight + 200; }); await paint(page);
  await scroller(page).focus(); await page.keyboard.press("Home");
  await expectWindowCount(page, 200);
  await expect(scroller(page)).toBeFocused();
  expect(calls).toBe(1);
});

test("native touch scrolling reaches the history boundary", async ({page}, info) => {
  test.skip(info.project.name !== "phone", "native touch project");
  let calls = 0;
  await page.route(messagesURL, route => { if (older(route.request().url())) calls++; return route.continue(); });
  await scroller(page).evaluate(element => { element.scrollTop = element.clientHeight + 200; }); await paint(page);
  expect(calls).toBe(0);
  const box = (await scroller(page).boundingBox())!;
  const session = await page.context().newCDPSession(page);
  await session.send("Input.dispatchTouchEvent", {type: "touchStart", touchPoints: [{x: box.x + box.width / 2, y: box.y + 50}]});
  for (let step = 1; step <= 12; step++) {
    await session.send("Input.dispatchTouchEvent", {type: "touchMove", touchPoints: [{x: box.x + box.width / 2, y: box.y + 50 + step * 20}]});
    await paint(page);
  }
  await session.send("Input.dispatchTouchEvent", {type: "touchEnd", touchPoints: []});
  await expectWindowCount(page, 200);
  expect(calls).toBe(1);
  const events = await page.evaluate(() => (window as unknown as {historyEvents: Array<{type: string}>}).historyEvents);
  expect(events.some(event => event.type === "touchmove")).toBe(true);
});

test("multiple real wheel inputs toward the boundary issue only one page", async ({page}) => {
  let calls = 0;
  await page.route(messagesURL, route => { if (older(route.request().url())) calls++; return route.continue(); });
  await scroller(page).evaluate(element => { element.scrollTop = element.clientHeight + 450; }); await paint(page);
  await scroller(page).hover();
  // IBF L-001 arm (b), spec09 §13: reach the boundary using bounded native input.
  // Initial anchor restoration can finish after the setup scroll; four deltas need not reach the top.
  for (let step = 0; step < 64; step++) {
    if (step >= 2 && await scroller(page).evaluate(element => element.scrollTop <= 64)) break;
    await page.mouse.wheel(0, -200); await paint(page);
  }
  await expect.poll(() => calls).toBe(1); // F-ROUTE proof before the row-count oracle.
  await expectWindowCount(page, 200);
  expect(calls).toBe(1);
  const events = await page.evaluate(() => (window as unknown as {historyEvents: Array<{type: string}>}).historyEvents);
  expect(events.filter(event => event.type === "wheel").length).toBeGreaterThan(1);
});

test("storage unavailable keeps the choice working within this tab", async ({page}) => {
  await page.goto("about:blank");
  await page.addInitScript(() => {
    Storage.prototype.getItem = () => { throw new Error("unavailable"); };
    Storage.prototype.setItem = () => { throw new Error("unavailable"); };
  });
  await openPaired(page);
  await expectWindowCount(page, 100);
  const choice = await settings(page);
  await expect(choice).toBeChecked(); await toggleChoiceAtPaintedCenter(page, choice); await expect(choice).not.toBeChecked();
  await page.getByRole("button", {name: "Close", exact: true}).click();
  await up(page); await paint(page);
  await expectWindowCount(page, 100);
});

test("a failed page stops scroll/layout attempts until explicit Retry succeeds", async ({page}, info) => {
  if (info.project.name === "phone") await page.setViewportSize({width: 320, height: 568});
  let failed = true, calls = 0;
  await page.route(messagesURL, async route => {
    if (!older(route.request().url())) return route.continue();
    calls++;
    if (failed) return route.fulfill({status: 503, json: {error: {code: "unavailable", message: "Page unavailable"}}});
    await route.continue();
  });
  await up(page);
  await expect(page.getByRole("alert").filter({hasText: "Couldn't load older messages."})).toBeVisible();
  for (const theme of ["light", "dark"]) {
    await page.evaluate(theme => { document.documentElement.dataset.theme = theme; }, theme);

  }
  await page.mouse.wheel(0, 250); await paint(page); await up(page); await paint(page);
  await page.setViewportSize({...page.viewportSize()!, height: 700}); await paint(page);
  expect(calls).toBe(1);
  failed = false;
  await page.getByRole("button", {name: "Retry", exact: true}).click();
  await expectWindowCount(page, 200);
  await expect(page.getByRole("alert").filter({hasText: "Couldn't load older messages."})).toHaveCount(0);
  expect(calls).toBe(2);
});

test("a short fresh page does not crawl and an old-channel response cannot replace a new channel", async ({page}) => {
  let calls = 0;
  await page.route(messagesURL, async route => {
    if (older(route.request().url())) calls++;
    const response = await route.fetch();
    const body = await response.json();
    if (!older(route.request().url())) body.messages = body.messages.slice(-1);
    await route.fulfill({response, json: body});
  });
  await page.reload();
  await expect(rows(page)).toHaveCount(1); await paint(page);
  await up(page); await paint(page);
  expect(calls).toBe(0);
  await page.unroute(messagesURL); await page.reload(); await expectWindowCount(page, 100);
  let release!: () => void; const held = new Promise<void>(done => { release = done; });
  await page.route(messagesURL, async route => {
    if (older(route.request().url())) { calls++; await held; }
    await route.continue();
  });
  await up(page); await expect.poll(() => calls).toBe(1);
  await channel(page, "ops");
  await expect(page.locator("#messages-heading")).toHaveText("# ops");
  release(); await paint(page);
  await expect(rows(page)).toHaveCount(0);
});

test("For you remount, resize and reconnect preserve browsing position without paging", async ({page, request}) => {
  let calls = 0;
  await page.route(messagesURL, route => { if (older(route.request().url())) calls++; return route.continue(); });
  await scroller(page).hover(); await page.mouse.wheel(0, -100); await paint(page);
  const anchor = await scroller(page).evaluate(element => {
    const top = element.getBoundingClientRect().top;
    const item = [...element.querySelectorAll<HTMLElement>("[data-message-id] article")].find(item => item.getBoundingClientRect().bottom > top)!;
    return {id: item.closest<HTMLElement>("[data-message-id]")!.dataset.messageId!, offset: item.getBoundingClientRect().top - top};
  });
  const offset = async () => (await page.locator(`[data-message-id="${anchor.id}"] article`).boundingBox())!.y - (await scroller(page).boundingBox())!.y;
  const toggle = page.getByRole("button", {name: "Channels", exact: true});
  if (await toggle.isVisible()) await toggle.click();
  await page.getByRole("button", {name: "For you", exact: true}).click();
  await channel(page, "global");
  await expect.poll(async () => Math.abs(await offset() - anchor.offset)).toBeLessThan(4);
  await page.setViewportSize({...page.viewportSize()!, height: 650});
  await expect.poll(async () => Math.abs(await offset() - anchor.offset)).toBeLessThan(4);
  await request.post(`${mock}/test/core-down`); await request.post(`${mock}/test/core-up`);
  await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
  await expect.poll(async () => Math.abs(await offset() - anchor.offset)).toBeLessThan(4);
  expect(calls).toBe(0);
});

for (const theme of ["light", "dark"]) {
  test(`history error dismissal retains Retry and blocks automatic paging in ${theme}`, async ({page, request}, info) => {
    if (info.project.name === "phone") await page.setViewportSize({width: 320, height: 568});
    await page.evaluate(theme => { document.documentElement.dataset.theme = theme; }, theme);
    let failed = true, calls = 0;
    await page.route(messagesURL, async route => {
      if (!older(route.request().url())) return route.continue();
      calls++;
      if (failed) return route.fulfill({status: 503, json: {error: {code: "unavailable", message: "Page unavailable"}}});
      await route.continue();
    });
    await up(page);
    const error = page.getByRole("alert").filter({hasText: "Couldn't load older messages."});
    await expect(error).toBeVisible();
    const close = page.getByRole("button", {name: "Dismiss history error", exact: true});
    await expect(close).toBeVisible();
    const row = rows(page).first(), id = await row.getAttribute("data-message-id");
    const anchor = page.locator(`[data-message-id="${id}"] article`);
    const beforeTop = (await anchor.boundingBox())!.y;
    const beforeControlsHeight = (await page.locator(".history-paging").boundingBox())!.height;
    expect(await scroller(page).evaluate(element => element.scrollTop)).toBe(0);

    expect(await page.locator(".history-paging").evaluate(element => element.scrollWidth <= element.clientWidth)).toBe(true);
    await close.focus(); await page.keyboard.press("Enter");
    await expect(error).toHaveCount(0);
    const retry = page.getByRole("button", {name: "Retry", exact: true});
    await expect(retry).toBeFocused(); await expect(retry).toBeInViewport();
    await expect.poll(() => scroller(page).evaluate(element => element.scrollTop)).toBe(0);
    await expect.poll(async () => {
      const afterTop = (await anchor.boundingBox())!.y;
      const afterControlsHeight = (await page.locator(".history-paging").boundingBox())!.height;
      return Math.abs((beforeTop - afterTop) - (beforeControlsHeight - afterControlsHeight));
    }).toBeLessThan(4);
    expect(calls).toBe(1);

    for (let attempt = 0; attempt < 2; attempt++) {
      await scroller(page).hover(); await page.mouse.wheel(0, 200); await paint(page); await up(page); await paint(page);
    }
    await page.setViewportSize({...page.viewportSize()!, height: 650}); await paint(page);
    await request.post(`${mock}/test/core-down`);
    await expect(page.locator(".connection")).toHaveAttribute("data-state", "lost");
    await request.post(`${mock}/test/core-up`);
    await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected", {timeout: 15000});
    await up(page); await paint(page);
    expect(calls).toBe(1);
    await expect(error).toHaveCount(0); await expect(close).toHaveCount(0);
    await retry.click();
    await expect(error).toBeVisible(); await expect(error).toBeInViewport();
    await expect(close).toBeVisible(); await expect(close).toBeInViewport();
    expect(calls).toBe(2);
    const result = await new AxeBuilder({page}).options({resultTypes: ["violations"]}).withTags(["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa"]).analyze();
    expect(result.violations).toEqual([]);
    failed = false;
    await page.getByRole("button", {name: "Retry", exact: true}).click();
    await expectWindowCount(page, 200);
    await expect(error).toHaveCount(0); await expect(close).toHaveCount(0);
    expect(calls).toBe(3);
  });

  test(`default-on and persisted-off settings are compact and accessible in ${theme}`, async ({page}, info) => {
    if (info.project.name === "phone") await page.setViewportSize({width: 320, height: 568});
    await page.evaluate(theme => { document.documentElement.dataset.theme = theme; }, theme);

    const choice = await settings(page); await expect(choice).toBeChecked();
    await choice.focus(); await page.keyboard.press("Space"); await expect(choice).not.toBeChecked();

    const results = await new AxeBuilder({page}).options({resultTypes: ["violations"]}).withTags(["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa"]).analyze();
    expect(results.violations).toEqual([]);
  });
}
