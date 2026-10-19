import {openPaired} from "./auth-helpers";
import {expect, test, type Page} from "@playwright/test";

// AT-61: the reaction picker by category, as an anchored popover that closes like any popup.
const mock = "http://127.0.0.1:4179";
const history = [{id: "msg_picker", accepted_sequence: 1, sender_member_id: "human_peer", channel_id: "chn_global", recipient_member_ids: ["human_self"],
  content: {format: "text/plain", text: "Pick an emoji for me"}, priority: "normal", reply_to_message_id: null, created_at: "2026-10-15T00:00:00Z",
  read_state: [{member_id: "human_self", state: "acknowledged", acknowledged_at: "2026-10-15T00:01:00Z"}], attachments: [],
  reactions: {sequence: 1, items: [], more_emoji: 0, next_cursor: null}, all_reactions: [], reactor_pages: {}, question_batch: null}];

test.beforeEach(async ({request, page}) => {
  await request.post(`${mock}/test/reset`);
  await request.post(`${mock}/test/reactions-seed`, {data: {history}});
  await openPaired(page);
  await expect(page.getByRole("status").filter({hasText: "Connected"})).toBeVisible();
});
test.afterAll(async ({request}) => { await request.post(`${mock}/test/reset`); });

const message = (page: Page) => page.locator('[data-message-id="msg_picker"]');
const add = (page: Page) => message(page).getByRole("button", {name: "Add reaction", exact: true});
const picker = (page: Page) => page.getByRole("dialog", {name: "Reactions", exact: true});
async function open(page: Page) { await add(page).click(); await expect(picker(page)).toBeVisible(); return picker(page); }

test("the picker lists Common then Unicode's groups, in full, with no paging", async ({page}) => {
  const dialog = await open(page);
  await expect(dialog.getByRole("searchbox", {name: "Find an emoji"})).toBeFocused();
  await expect(dialog.getByRole("heading", {level: 3})).toHaveText(["Common", "Smileys & Emotion", "People & Body", "Animals & Nature", "Food & Drink", "Travel & Places", "Activities", "Objects", "Symbols", "Flags"]);
  expect(await dialog.locator(".emoji-section").first().locator("button").evaluateAll((buttons) => buttons.map((button) => button.textContent))).toEqual(["👍", "✅", "👀", "❤️", "😂", "🎉"]);
  await expect(dialog.getByRole("button", {name: "Show more emoji"})).toHaveCount(0);
  expect(await dialog.locator(".emoji-section button").count()).toBe(3963 + 6);
  await expect(dialog.getByRole("heading", {name: /Recent|Component/})).toHaveCount(0);
});

test("a category button scrolls to its section and the section in view is marked", async ({page}) => {
  const dialog = await open(page);
  const bar = dialog.getByRole("group", {name: "Emoji categories"});
  await expect(bar.getByRole("button", {name: "Common"})).toHaveAttribute("aria-current", "true");
  await bar.getByRole("button", {name: "Flags"}).click();
  await expect(bar.getByRole("button", {name: "Flags"})).toHaveAttribute("aria-current", "true");
  await expect(bar.locator('[aria-current="true"]')).toHaveCount(1);
  const section = dialog.getByRole("group", {name: "Flags"});
  const [scroller, top] = await Promise.all([dialog.locator(".emoji-scroller").boundingBox(), section.boundingBox()]);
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

test("the picker closes with ×, Escape, an outside click or a choice, and not by a click inside; focus returns to Add reaction", async ({page}) => {
  let dialog = await open(page);
  await dialog.getByRole("searchbox", {name: "Find an emoji"}).click();
  await dialog.getByRole("heading", {name: "Common"}).click();
  await expect(dialog).toBeVisible();
  await dialog.getByRole("button", {name: "Close", exact: true}).click();
  await expect(dialog).toHaveCount(0);
  await expect(add(page)).toBeFocused();
  dialog = await open(page); await page.keyboard.press("Escape");
  await expect(dialog).toHaveCount(0); await expect(add(page)).toBeFocused();
  dialog = await open(page); await page.mouse.click(5, 5);
  await expect(dialog).toHaveCount(0); await expect(add(page)).toBeFocused();
  dialog = await open(page);
  await dialog.getByRole("button", {name: "thumbs up; add reaction", exact: true}).click();
  await expect(dialog).toHaveCount(0);
  await expect(message(page).getByRole("button", {name: /^👍, /})).toBeVisible();
});

test("the picker is anchored to its button and stays inside the viewport", async ({page}) => {
  const dialog = await open(page);
  const box = (await dialog.boundingBox())!, view = page.viewportSize()!;
  expect(box.x).toBeGreaterThanOrEqual(0); expect(box.y).toBeGreaterThanOrEqual(0);
  expect(box.x + box.width).toBeLessThanOrEqual(view.width); expect(box.y + box.height).toBeLessThanOrEqual(view.height);
  const anchor = (await add(page).boundingBox())!;
  expect(Math.abs(box.y - (anchor.y + anchor.height))).toBeLessThan(box.height + 16);
});

test("ten opens and closes return the DOM and listeners to the baseline, and the open picker's cost is recorded", async ({page, browserName}, info) => {
  test.skip(browserName !== "chromium" || info.project.name !== "desktop", "Chromium exposes the DOM/listener counters");
  const cdp = await page.context().newCDPSession(page);
  const counters = async () => { await cdp.send("HeapProfiler.collectGarbage"); await cdp.send("HeapProfiler.collectGarbage"); return cdp.send("Memory.getDOMCounters"); };
  const cycle = async () => { const dialog = await open(page); await page.keyboard.press("Escape"); await expect(dialog).toHaveCount(0); };
  await cycle(); await cycle();
  await page.waitForTimeout(250);
  const before = await counters();
  for (let i = 0; i < 10; i++) await cycle();
  await page.waitForTimeout(250);
  const after = await counters();
  expect({nodes: Math.max(0, after.nodes - before.nodes), listeners: Math.max(0, after.jsEventListeners - before.jsEventListeners)}).toEqual({nodes: 0, listeners: 0});
  // The cost while open, for the handoff: DOM nodes and JS heap.
  const heap = async () => { await cdp.send("HeapProfiler.collectGarbage"); return (await cdp.send("Runtime.getHeapUsage")).usedSize; };
  const closedHeap = await heap(), closedNodes = (await counters()).nodes;
  await open(page); await page.waitForTimeout(250);
  const openNodes = (await counters()).nodes, openHeap = await heap();
  info.annotations.push({type: "picker-cost", description: JSON.stringify({openDomNodes: openNodes - closedNodes, openHeapBytes: openHeap - closedHeap})});
  console.log("PICKER_COST", JSON.stringify({openDomNodes: openNodes - closedNodes, openHeapBytes: openHeap - closedHeap}));
});
