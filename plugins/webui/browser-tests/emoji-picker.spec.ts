import {openPaired} from "./auth-helpers";
import AxeBuilder from "@axe-core/playwright";
import {expect, test, type Page} from "@playwright/test";
import {messageAction, touchDevice} from "./message-actions";

// AT-61: the reaction picker by category, as an anchored, non-modal popover that closes like any popup.
const mock = `http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}`;
const count = 30;
const id = (index: number) => `msg_p${String(index).padStart(2, "0")}`;
const message = (index: number) => ({id: id(index), accepted_sequence: index, sender_member_id: "human_peer", channel_id: "chn_global", recipient_member_ids: ["human_self"],
  content: {format: "text/plain", text: `Probe message ${index}`}, priority: "normal", reply_to_message_id: null, created_at: `2026-10-15T00:${String(index).padStart(2, "0")}:00Z`,
  read_state: [{member_id: "human_self", state: "acknowledged", acknowledged_at: "2026-10-15T01:00:00Z"}], attachments: [],
  reactions: index === count ? {sequence: 1, items: [{emoji: "👍", count: 1, reacted_by_caller: false, member_ids: ["human_peer"], more_members: 0}], more_emoji: 1, next_cursor: "more"}
    : {sequence: 1, items: [], more_emoji: 0, next_cursor: null},
  all_reactions: index === count ? [{emoji: "👍", count: 1, reacted_by_caller: false, member_ids: ["human_peer"], more_members: 0}, {emoji: "🎉", count: 1, reacted_by_caller: false, member_ids: ["human_peer"], more_members: 0}] : [],
  reactor_pages: {}, question_batch: null});
const history = Array.from({length: count}, (_, index) => message(index + 1));
const tags = ["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa"];

test.beforeEach(async ({request, page}) => {
  await request.post(`${mock}/test/reset`);
  await request.post(`${mock}/test/reactions-seed`, {data: {history}});
  await openPaired(page);
  await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
});
test.afterAll(async ({request}) => { await request.post(`${mock}/test/reset`); });

const row = (page: Page, index: number) => page.locator(`[data-message-id="${id(index)}"]`);
// A CSS locator, so it still resolves if the page behind a picker were hidden from the accessibility tree.
// On touch the picker is opened from the message's overflow sheet and anchored to the overflow button.
const addButton = (page: Page, index: number) => page.locator(`[data-message-id="${id(index)}"] :is(button[aria-label="Add reaction"], .actions-anchor > button[aria-label="Message actions"])`);
const picker = (page: Page) => page.getByRole("dialog", {name: "Reactions", exact: true});
const common = (page: Page) => picker(page).getByRole("group", {name: "Common", exact: true});
async function open(page: Page, index = 1) {
  await row(page, index).scrollIntoViewIfNeeded();
  if (await touchDevice(page)) await messageAction(page, row(page, index), "Add reaction");
  else { await row(page, index).hover(); await addButton(page, index).click(); }
  await expect(picker(page)).toBeVisible();
  await expect(picker(page).getByRole("searchbox", {name: "Find an emoji"})).toBeFocused();
  return picker(page);
}

/** The × sits at the popup's top-right, and × / search / category bar all lie inside the viewport. */
async function expectGeometry(page: Page, label: string) {
  const view = page.viewportSize()!, dialog = picker(page);
  const box = (await dialog.boundingBox())!;
  expect(box.x, `${label}: left`).toBeGreaterThanOrEqual(-0.5); expect(box.y, `${label}: top`).toBeGreaterThanOrEqual(-0.5);
  expect(box.x + box.width, `${label}: right`).toBeLessThanOrEqual(view.width + 0.5); expect(box.y + box.height, `${label}: bottom`).toBeLessThanOrEqual(view.height + 0.5);
  const close = (await dialog.getByRole("button", {name: "Close", exact: true}).boundingBox())!;
  expect(close.x + close.width, `${label}: × right edge`).toBeGreaterThan(box.x + box.width - 48);
  expect(close.y, `${label}: × top edge`).toBeLessThan(box.y + 48);
  const search = (await dialog.getByRole("searchbox", {name: "Find an emoji"}).boundingBox())!;
  const bar = (await dialog.getByRole("group", {name: "Emoji categories"}).boundingBox())!;
  for (const [name, part] of [["×", close], ["search", search], ["category bar", bar]] as const) {
    expect(part.y, `${label}: ${name} top`).toBeGreaterThanOrEqual(box.y - 0.5); expect(part.y + part.height, `${label}: ${name} bottom`).toBeLessThanOrEqual(box.y + box.height + 0.5);
    expect(part.y, `${label}: ${name} in viewport`).toBeGreaterThanOrEqual(0); expect(part.y + part.height, `${label}: ${name} in viewport`).toBeLessThanOrEqual(view.height + 0.5);
    expect(part.height, `${label}: ${name} not collapsed`).toBeGreaterThan(16);
  }
  // Order down the popup: ×, search, category bar, then the scrolling grid.
  expect(search.y).toBeGreaterThanOrEqual(close.y); expect(bar.y).toBeGreaterThan(search.y);
  expect((await dialog.locator(".emoji-scroller").boundingBox())!.y).toBeGreaterThan(bar.y);
}

test("the picker lists Common then Unicode's groups, in full, with no paging", async ({page}) => {
  const dialog = await open(page);
  await expect(dialog.getByRole("heading", {level: 3})).toHaveText(["Common", "Smileys & Emotion", "People & Body", "Animals & Nature", "Food & Drink", "Travel & Places", "Activities", "Objects", "Symbols", "Flags"]);
  expect(await common(page).locator("button").evaluateAll((buttons) => buttons.map((button) => button.textContent))).toEqual(["👍", "✅", "👀", "❤️", "😂", "🎉"]);
  await expect(dialog.getByRole("button", {name: "Show more emoji"})).toHaveCount(0);
  expect(await dialog.locator(".emoji-section button").count()).toBe(3963 + 6);
  await expect(dialog.getByRole("heading", {name: /Recent|Component/})).toHaveCount(0);
});

test("the picker is non-modal: the page behind is neither hidden from assistive technology nor scroll-locked", async ({page}) => {
  await open(page);
  const state = await page.evaluate(() => {
    const hidden = [...document.querySelectorAll("[aria-hidden='true'], [inert]")].filter((element) => element.querySelector("button, a, input, textarea, select, [tabindex]") && !element.closest("[data-base-ui-focus-guard]"));
    return {hiddenWithControls: hidden.map((element) => element.tagName + "#" + element.id), bodyOverflow: getComputedStyle(document.body).overflow, htmlOverflow: getComputedStyle(document.documentElement).overflow,
      inertPage: document.querySelector("#root")?.hasAttribute("inert") ?? false, scrollerOverflow: getComputedStyle(document.querySelector("#message-scroller")!).overflowY};
  });
  expect(state.hiddenWithControls).toEqual([]);
  expect(state.inertPage).toBe(false);
  expect(state.bodyOverflow).not.toBe("hidden"); expect(state.htmlOverflow).not.toBe("hidden");
  expect(["auto", "scroll"]).toContain(state.scrollerOverflow);
  await expect(page.getByRole("textbox", {name: "Message"}).first()).toBeVisible();
});

test("a category button scrolls to its section and the section in view is marked", async ({page}) => {
  const dialog = await open(page);
  const bar = dialog.getByRole("group", {name: "Emoji categories"});
  await expect(bar.getByRole("button", {name: "Common"})).toHaveAttribute("aria-current", "true");
  await bar.getByRole("button", {name: "Flags"}).click();
  await expect(bar.getByRole("button", {name: "Flags"})).toHaveAttribute("aria-current", "true");
  await expect(bar.locator('[aria-current="true"]')).toHaveCount(1);
  const [scroller, top] = await Promise.all([dialog.locator(".emoji-scroller").boundingBox(), dialog.getByRole("group", {name: "Flags", exact: true}).boundingBox()]);
  expect(Math.abs(top!.y - scroller!.y)).toBeLessThan(40);
  await dialog.locator(".emoji-scroller").evaluate((element) => { element.scrollTop = 0; });
  await expect(bar.getByRole("button", {name: "Common"})).toHaveAttribute("aria-current", "true");
});

test("search gives one flat list, says when nothing matches, and clearing restores the sections", async ({page}) => {
  const dialog = await open(page);
  const search = dialog.getByRole("searchbox", {name: "Find an emoji"});
  await search.fill("thumbs up");
  await expect(dialog.getByRole("list", {name: "Search results"})).toBeVisible();
  await expect(dialog.getByRole("heading", {level: 3})).toHaveCount(0);
  await search.fill("zzzzqqqq");
  await expect(dialog.getByText("No emoji found")).toBeVisible();
  await search.fill("");
  await expect(dialog.getByRole("heading", {level: 3}).first()).toHaveText("Common");
});

test("the picker closes with ×, Escape, an outside pointer or a choice, and not by a click inside; focus returns to Add reaction", async ({page, request}) => {
  let dialog = await open(page);
  await dialog.getByRole("searchbox", {name: "Find an emoji"}).click();
  await dialog.getByRole("heading", {name: "Common"}).click();
  await expect(dialog).toBeVisible();
  await dialog.getByRole("button", {name: "Close", exact: true}).click();
  await expect(dialog).toHaveCount(0);
  await expect(addButton(page, 1)).toBeFocused();
  dialog = await open(page); await page.keyboard.press("Escape");
  await expect(dialog).toHaveCount(0); await expect(addButton(page, 1)).toBeFocused();
  dialog = await open(page);
  const outside = (await page.locator("#main-content").boundingBox())!;
  await page.mouse.click(outside.x + 4, outside.y + outside.height - 4);
  await expect(dialog).toHaveCount(0); await expect(addButton(page, 1)).toBeFocused();
  dialog = await open(page);
  await common(page).getByRole("button", {name: "thumbs up; add reaction", exact: true}).click();
  await expect(dialog).toHaveCount(0);
  // The choice was sent as one reaction write for that message.
  await expect.poll(async () => ((await (await request.get(`${mock}/test/reaction-calls`)).json()).calls as Array<{method: string}>).filter((call) => call.method === "POST").length).toBe(1);
});

test("the picker is anchored to its button, flips to stay in view, and keeps ×, search and the category bar inside the viewport", async ({page}) => {
  await open(page, 1);
  await expectGeometry(page, "top");
  const anchor = (await addButton(page, 1).boundingBox())!, box = (await picker(page).boundingBox())!;
  expect(box.y >= anchor.y + anchor.height - 4 || box.y + box.height <= anchor.y + 4).toBe(true);
  await page.keyboard.press("Escape");
  await expect(picker(page)).toHaveCount(0);
  await open(page, count - 1);
  await expectGeometry(page, "bottom");
});

for (const colorScheme of ["light", "dark"] as const) {
  test(`the picker has no axe violations and its views are captured in ${colorScheme}`, async ({page}, info) => {
    await page.emulateMedia({colorScheme});
    const shot = async (name: string) => { await page.waitForTimeout(250); await page.screenshot({path: info.outputPath(`at61-${name}-${colorScheme}-${info.project.name}.png`)}); };
    let dialog = await open(page, 1);
    await expectGeometry(page, "top");
    expect((await new AxeBuilder({page}).withTags(tags).analyze()).violations).toEqual([]);
    await shot("top");
    await dialog.getByRole("group", {name: "Emoji categories"}).getByRole("button", {name: "Flags"}).click();
    await shot("category-jump");
    await dialog.getByRole("searchbox", {name: "Find an emoji"}).fill("cat");
    await shot("search");
    await page.keyboard.press("Escape");
    dialog = await open(page, count - 1);
    await expectGeometry(page, "bottom");
    await shot("bottom");
    await page.keyboard.press("Escape");
  });
}

test("in an archived channel the picker, opened from +N more, shows the read-only note and no grid", async ({page, request}, info) => {
  const snapshot = await (await request.get(`${mock}/test/snapshot`)).json();
  snapshot.channels[0] = {...snapshot.channels[0], status: "archived", archived_at: "2026-10-15T01:00:00Z"};
  snapshot.through_sequence++;
  await request.post(`${mock}/test/snapshot`, {data: snapshot});
  if (!await touchDevice(page)) await expect(addButton(page, count)).toHaveCount(0);
  await row(page, count).scrollIntoViewIfNeeded();
  await row(page, count).getByRole("button", {name: /^\+1 more$/}).click();
  const dialog = picker(page);
  await expect(dialog).toBeVisible();
  await expect(dialog.getByText("This channel is archived. Reactions are read-only.")).toBeVisible();
  await expect(dialog.locator(".emoji-section")).toHaveCount(0);
  await expect(dialog.getByRole("searchbox")).toHaveCount(0);
  for (const colorScheme of ["light", "dark"] as const) {
    await page.emulateMedia({colorScheme}); await page.waitForTimeout(250);
    await page.screenshot({path: info.outputPath(`at61-archived-${colorScheme}-${info.project.name}.png`)});
  }
  await dialog.getByRole("button", {name: "Close", exact: true}).click();
  await expect(dialog).toHaveCount(0);
});

test("fifty opens and closes return the DOM and listeners to the pre-open baseline, and the open picker's cost is recorded", async ({page, browserName}, info) => {
  test.skip(browserName !== "chromium" || info.project.name !== "desktop", "Chromium exposes the DOM/listener counters");
  test.setTimeout(240_000);
  const cdp = await page.context().newCDPSession(page);
  // Chromium keeps the last removed subtree alive until focus moves to something else, so each reading is taken with
  // focus in the composer and the pointer away from the messages.
  const settle = async () => { await page.getByRole("textbox", {name: "Message"}).first().focus(); await page.mouse.move(1, 1); await page.waitForTimeout(400); };
  const measure = async () => {
    await settle();
    for (let i = 0; i < 3; i++) await cdp.send("HeapProfiler.collectGarbage");
    const counted = await cdp.send("Memory.getDOMCounters");
    return {nodes: counted.nodes, listeners: counted.jsEventListeners, heap: (await cdp.send("Runtime.getHeapUsage")).usedSize, elements: await page.evaluate(() => document.getElementsByTagName("*").length)};
  };
  const cycle = async () => { const dialog = await open(page); await page.keyboard.press("Escape"); await expect(dialog).toHaveCount(0); };
  // The first message is scrolled into view before the baseline, so the page (a jump-to-latest control, say) is in the state every cycle leaves it in.
  await row(page, 1).scrollIntoViewIfNeeded();
  const baseline = await measure();
  for (let i = 0; i < 50; i++) await cycle();
  const after = await measure();
  // b3758db I arm: retain raw counters even when the unchanged zero oracle fails.
  for (let i = 0; i < 3; i++) await cdp.send("HeapProfiler.collectGarbage");
  await page.waitForTimeout(1000);
  const afterGCAndOneSecond = await measure();
  await info.attach("picker-retention-counts.json", {body: JSON.stringify({baseline, after, afterGCAndOneSecond,
    delta: {nodes: after.nodes - baseline.nodes, listeners: after.listeners - baseline.listeners, elements: after.elements - baseline.elements},
    settledDelta: {nodes: afterGCAndOneSecond.nodes - baseline.nodes, listeners: afterGCAndOneSecond.listeners - baseline.listeners, elements: afterGCAndOneSecond.elements - baseline.elements}}, null, 2), contentType: "application/json"});
  expect({nodes: Math.max(0, after.nodes - baseline.nodes), listeners: Math.max(0, after.listeners - baseline.listeners), elements: Math.max(0, after.elements - baseline.elements)}).toEqual({nodes: 0, listeners: 0, elements: 0});
  // The cost while open, for the handoff: live elements, DOM nodes and listeners the counters see, and the JS heap.
  await open(page); await page.waitForTimeout(250);
  for (let i = 0; i < 3; i++) await cdp.send("HeapProfiler.collectGarbage");
  const counted = await cdp.send("Memory.getDOMCounters"), heap = (await cdp.send("Runtime.getHeapUsage")).usedSize;
  const cost = {openElements: await page.evaluate(() => document.getElementsByTagName("*").length) - baseline.elements, openDomNodes: counted.nodes - baseline.nodes,
    openListeners: counted.jsEventListeners - baseline.listeners, openHeapBytes: heap - baseline.heap};
  // Every one of the 3,963 buttons is rendered (a list item and a button each), so the open picker is heavy by design.
  expect(cost.openElements).toBeGreaterThan(2 * 3963);
  info.annotations.push({type: "picker-cost", description: JSON.stringify(cost)});
  console.log("PICKER_COST", JSON.stringify(cost));
});
