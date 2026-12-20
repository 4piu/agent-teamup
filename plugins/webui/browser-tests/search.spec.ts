import {expectComposerText} from "./composer-editor-helpers";
import {openPhoneSearch} from "./phone-controls";
import {replyReceipt} from "./receipt-fixture";
const messagesURL = (url: URL) => url.pathname.endsWith("/api/v1/messages");
import {openPaired} from "./auth-helpers";
import AxeBuilder from "./axe";
import {expect, test, type Page} from "./csp-test";

const mock = `http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}`;
const panel = (page: Page) => page.getByRole("dialog", {name: "Search messages", exact: true});
const field = (page: Page) => page.getByRole("combobox", {name: "Search messages"});
const results = (page: Page) => panel(page).locator(".search-result");
const query = 'cafe "deployment confirmed"';
// Decision: pause the browser clock for debounce races and intercept only
// selected replies. Serves: query/filter changes never reuse stale pages.
// Evidence: an old reply can arrive within the 250 ms typing delay.
// Alternative: timing sleeps do not pin that interleaving. Cost: focused
// model-free fixtures; real-core tests separately prove matching semantics.
async function open(page: Page) {
  await openPhoneSearch(page);
  await field(page).click();
  await expect(field(page)).toBeFocused();
  await expect(field(page)).toHaveAttribute("placeholder", "Search");
  const icon = page.locator(".search-input-wrap > .icon");
  await expect(icon).toBeVisible();
  const [iconBox, fieldBox] = await Promise.all([icon.boundingBox(), field(page).boundingBox()]);
  expect(iconBox!.x + iconBox!.width).toBeLessThan(fieldBox!.x + fieldBox!.width / 2);
}
async function search(page: Page, text = query) {
  await field(page).fill(text);
  await field(page).press("Enter");
  await expect(panel(page).locator(".search-results")).toHaveAttribute("data-stale", "false");
}
test.beforeEach(async ({page, request}) => {
  await request.post(`${mock}/test/reset`);
  await request.post(`${mock}/test/seed-demo`);
  const snapshot = await (await request.get(`${mock}/test/snapshot`)).json();
  const history = Array.from({length: 25}, (_, index) => ({
    id: `msg_search_${index + 1}`, accepted_sequence: index + 1, sender_member_id: "mem_codex",
    channel_id: index % 2 === 0 ? "chn_global" : "chn_webui", recipient_member_ids: ["human_self"], priority: "normal", reply_to_message_id: null,
    content: {format: "text/plain", text: `old-start-marker ${"irrelevant opening ".repeat(38)}last context line\nsecond context line\n🙂 Café deployment confirmed ${index + 1} <script>window.badSearch=true</script> ${"ending ".repeat(90)}`},
    created_at: "2026-10-13T12:00:00Z", read_state: [replyReceipt("human_self")],
  }));
  history.push({...history[0], id: "msg_nonmatch", accepted_sequence: 26, content: {format: "text/plain", text: "cafeteria redeployment confirmed"}});
  await request.post(`${mock}/test/mailbox`, {data: {history, inbox: {messages: [], has_more: false, unseen_total: 0, unseen_urgent: 0, next_after_sequence: 0}}});
  await request.post(`${mock}/test/snapshot`, {data: {...snapshot, through_sequence: 26}});
  await openPaired(page);
  await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
});
test.afterAll(async ({request}) => { await request.post(`${mock}/test/reset`); });

test("live search highlights words safely and pages newest first with the same query", async ({page, request}) => {
  await open(page);
  await field(page).fill(query);
  await expect(results(page)).toHaveCount(20); // debounce, no Enter
  await expect(results(page).first()).toContainText("confirmed 25");
  await expect(results(page).last()).toContainText("confirmed 6");
  await expect(results(page).first().locator("mark")).toHaveText(["Café", "deployment confirmed"]);
  const excerpt = results(page).first().locator(".search-excerpt");
  await expect(excerpt).not.toContainText("old-start-marker");
  expect(await excerpt.textContent()).not.toMatch(/[\n\r\u2028\u2029]/u);
  const shown = (await excerpt.textContent())!, firstMatch = (await excerpt.locator("mark").first().textContent())!;
  const lead = Array.from(shown.slice(0, shown.indexOf(firstMatch)).replace(/^…/u, "")).length;
  expect(lead).toBeLessThanOrEqual(page.viewportSize()!.width <= 640 ? 16 : 40);
  await expect(results(page).first()).toContainText("<script>window.badSearch=true</script>");
  expect(await page.evaluate(() => (window as Window & {badSearch?: boolean}).badSearch)).toBeUndefined();
  await expect(results(page).first().locator("script")).toHaveCount(0);
  await expect(excerpt).toContainText("…");
  await panel(page).locator(".scroll-more").scrollIntoViewIfNeeded();
  await expect(results(page)).toHaveCount(25);
  await expect(results(page).last()).toContainText("confirmed 1");
  const calls = await (await request.get(`${mock}/test/search-calls`)).json();
  expect(calls).toEqual([{q: query, channel: null, before: 26, limit: 20}, {q: query, channel: null, before: 5, limit: 20}]);
});

test("390 px search rows use the 16-character phone lead", async ({page}) => {
  await page.setViewportSize({width:390,height:844});
  await open(page);await search(page);
  const excerpt=results(page).first().locator(".search-excerpt"),shown=(await excerpt.textContent())!,firstMatch=(await excerpt.locator("mark").first().textContent())!;
  const lead=Array.from(shown.slice(0,shown.indexOf(firstMatch)).replace(/^…/u,"")).length;
  expect(lead).toBeLessThanOrEqual(16);
});

test("scope and query changes start fresh and hide stale pagination immediately", async ({page, request}) => {
  await open(page);
  await search(page);
  await panel(page).locator(".scroll-more").scrollIntoViewIfNeeded();
  await expect(results(page)).toHaveCount(25);
  await page.clock.install();
  await page.clock.pauseAt(new Date(Date.now() + 1000));
  await panel(page).getByRole("radio", {name: /This channel/}).check();
  await expect(panel(page).locator(".search-results")).toHaveAttribute("data-stale", "true");
  await expect(panel(page).locator(".scroll-more")).toHaveCount(0);
  await page.clock.runFor(250);
  await expect(results(page)).toHaveCount(13);
  const scopeCalls = await (await request.get(`${mock}/test/search-calls`)).json();
  expect(scopeCalls.at(-1)).toMatchObject({q: query, channel: "chn_global", before: 26});
  await field(page).fill("absentword");
  await expect(panel(page).locator(".scroll-more")).toHaveCount(0);
  await page.clock.runFor(250);
  await expect(panel(page).getByRole("status")).toHaveText("No messages match.");
  const calls = await (await request.get(`${mock}/test/search-calls`)).json();
  expect(calls.at(-1)).toMatchObject({q: "absentword", channel: "chn_global", before: 26});
});

test("Enter does not leave a delayed search that resets already loaded older results", async ({page, request}) => {
  // 6924946: own the debounce timer before opening the search surface.
  await page.clock.install();
  await open(page);
  await page.clock.pauseAt(new Date(Date.now() + 1000));
  await search(page);
  await panel(page).locator(".scroll-more").scrollIntoViewIfNeeded();
  await expect(results(page)).toHaveCount(25);
  await page.clock.runFor(250);
  await expect(results(page)).toHaveCount(25);
  const calls = await (await request.get(`${mock}/test/search-calls`)).json();
  expect(calls).toHaveLength(2);
});

test("an old response during the debounce cannot publish old results", async ({page}) => {
  await page.clock.install();
  await open(page);
  await page.clock.pauseAt(new Date(Date.now() + 1000));
  let release!: () => void;
  let received!: () => void;
  const held = new Promise<void>(resolve => { release = resolve; });
  const requested = new Promise<void>(resolve => { received = resolve; });
  await page.route(messagesURL, async route => {
    const q = new URL(route.request().url()).searchParams.get("q");
    if (q !== query) return route.continue();
    const response = await route.fetch();
    received();
    await held;
    await route.fulfill({response});
  });
  try {
    await field(page).fill(query);
    await field(page).press("Enter");
    await requested;
    await field(page).fill("absentword");
    const answered = page.waitForResponse(response => new URL(response.url()).searchParams.get("q") === query);
    release();
    await answered;
    // The virtual clock is still paused before the next 250 ms search.
    await expect(results(page)).toHaveCount(0);
    await page.clock.runFor(250);
    await expect(panel(page).getByRole("status")).toHaveText("No messages match.");
  } finally { release(); }
});

test("choosing a cross-channel match opens and focuses its exact message, preserving the draft", async ({page}) => {
  const composer = page.getByRole("textbox", {name: "Message", exact: true});
  await composer.fill("Keep this draft");
  await open(page);
  await search(page);
  await results(page).filter({hasText: "confirmed 24 "}).click();
  await expect(panel(page)).toHaveCount(0);
  await expect(page.locator("#messages-heading")).toHaveText("# webui");
  await expect(page.locator('[data-message-id="msg_search_24"] article')).toBeFocused();
  await expect(page.locator('[data-message-id="msg_search_24"] article')).toHaveAttribute("data-highlight", "true");
  await expectComposerText(composer, "");
  await expect(page.getByRole("button", {name: "Send message", exact: true})).toBeDisabled();
  const channels = page.getByRole("button", {name: "Channels", exact: true});
  if (await channels.isVisible() && await channels.getAttribute("aria-expanded") !== "true") await channels.click();
  await page.locator(".channel-button").filter({hasText: "# global"}).click();
  await expectComposerText(composer, "Keep this draft");
});

test("a removed cross-channel result reports its absence and keeps the panel open", async ({page}) => {
  await open(page);
  await search(page);
  let intercepted = 0;
  await page.route(url => url.pathname.endsWith("/api/v1/messages/msg_search_24"), async route => {
    intercepted++;
    await route.fulfill({status: 404, json: {error: {code: "not_found"}}});
  });
  await results(page).filter({hasText: "confirmed 24 "}).click();
  await expect.poll(() => intercepted).toBeGreaterThan(0);
  await expect(panel(page).getByRole("alert")).toHaveText("This message isn't available.");
  await expect(panel(page)).toBeVisible();
  // Survives the background debounce after the channel switch, too.
  await page.waitForTimeout(500);
  await expect(panel(page).getByRole("alert")).toHaveText("This message isn't available.");
});

test("slash respects typing and Escape closes the non-modal dropdown with focus on the banner input", async ({page}) => {
  const composer = page.getByRole("textbox", {name: "Message", exact: true});
  await composer.focus();
  await page.keyboard.type("/");
  await expectComposerText(composer, "/");
  await expect(panel(page)).toHaveCount(0);
  await page.locator("#messages-heading").focus();
  await page.keyboard.press("/");
  await expect(field(page)).toBeFocused();
  await field(page).fill("/");
  await expect(field(page)).toHaveValue("/");
  await field(page).focus();
  await page.keyboard.press("Tab");
  if (page.viewportSize()!.width <= 640) {
    await expect(page.getByRole("button", {name:"Clear search",exact:true})).toBeFocused();
    await page.keyboard.press("Tab");
  }
  await expect(panel(page).getByRole("radio", {name: "All channels", exact: true})).toBeFocused();
  await page.keyboard.press("Escape");
  await expect(panel(page)).toHaveCount(0);
  await expect(page.viewportSize()!.width <= 640 ? page.getByRole("button",{name:"Search",exact:true}) : field(page)).toBeFocused();
});


test("search's byte limit is checked before trimming and sends no oversized request", async ({page, request}) => {
  await open(page);
  await field(page).fill("é".repeat(4097));
  await expect(field(page)).toHaveAttribute("aria-invalid", "true");
  await expect(panel(page).getByRole("status")).toHaveText("The search text is longer than 8 KB.");
  await field(page).press("Enter");
  await page.waitForTimeout(300);
  expect(await (await request.get(`${mock}/test/search-calls`)).json()).toEqual([]);
});

test("a missing excerpt is explicit rather than a silently truncated body", async ({page}) => {
  let intercepted = 0;
  await page.route(messagesURL, async route => {
    if (!new URL(route.request().url()).searchParams.has("q")) return route.continue();
    intercepted++;
    const response = await route.fetch();
    const document = await response.json();
    for (const message of document.messages) delete message.search_excerpt;
    await route.fulfill({response, json: document});
  });
  await open(page);
  await search(page);
  await expect.poll(() => intercepted).toBeGreaterThan(0);
  await expect(results(page).first()).toContainText("No excerpt for this result; open it to read the message.");
  await expect(results(page).first()).not.toContainText("irrelevant opening");
});

for (const colorScheme of ["light", "dark"] as const) {
  test(`search results are contained and accessible in ${colorScheme}`, async ({page}, testInfo) => {
    await page.emulateMedia({colorScheme});
    await open(page);
    await search(page);
    const box = (await panel(page).boundingBox())!;
    expect(box.x).toBeGreaterThanOrEqual(0);
    expect(box.x + box.width).toBeLessThanOrEqual(page.viewportSize()!.width);
    expect(await panel(page).evaluate(element => element.scrollWidth - element.clientWidth)).toBeLessThanOrEqual(1);

    expect((await new AxeBuilder({page}).options({resultTypes: ["violations"]}).withTags(["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa"]).analyze()).violations).toEqual([]);
  });
}
