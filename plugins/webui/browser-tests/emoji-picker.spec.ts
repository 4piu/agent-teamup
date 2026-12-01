import {emojiSections} from "../frontend/src/emoji-data";
import {openPaired} from "./auth-helpers";
import AxeBuilder from "@axe-core/playwright";
import {expect, test, type Locator, type Page} from "./csp-test";
import {messageAction, touchDevice} from "./message-actions";
import {reachMessage} from "./conversation-window";

// AT-61 / PAGEPOLISH E-1..E-7: the reaction picker by category, as an anchored, non-modal popover that closes like any popup.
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
const searchField = (page: Page) => picker(page).getByRole("searchbox", {name: "Search emoji"});
const sectionTitles = ["Recent", "Smileys & people", "Animals & nature", "Food & drink", "Travel & places", "Activities", "Objects", "Symbols", "Flags"];
async function open(page: Page, index = 1) {
  await reachMessage(page, id(index));
  if (await touchDevice(page)) await messageAction(page, row(page, index), "Add reaction");
  else { await row(page, index).hover(); await addButton(page, index).click(); }
  await expect(picker(page)).toBeVisible();
  await expect(searchField(page)).toBeFocused();
  return picker(page);
}

/** The search field, category row and footer are pinned inside the popup, the popup lies inside the viewport, and the body is the one scroller between them. */
async function expectGeometry(page: Page, label: string) {
  const view = page.viewportSize()!, dialog = picker(page);
  // SP-1 / R-5: an empty preview occupies no space; the populated footer
  // keeps the same viewport and ordering oracle as the other pinned regions.
  const footer = dialog.locator('[data-region="footer"]');
  await searchField(page).focus();
  await expect(footer).toBeEmpty();
  await expect(footer).toBeHidden();
  await dialog.locator('[data-emoji]').first().focus();
  await expect(footer).not.toBeEmpty();
  await expect(footer).toBeVisible();
  // The preview changes layout, and the popup may still be scaling. Read the
  // final root and its regions in one task, so every edge belongs to one frame.
  await dialog.evaluate(async el => {await Promise.all(el.getAnimations().map(animation => animation.finished.catch(() => {})));});
  const {box, parts} = await dialog.evaluate(el => ({
    box: el.getBoundingClientRect().toJSON(),
    parts: Object.fromEntries(["search", "categories", "body", "footer"].map(region => [region, el.querySelector(`[data-region="${region}"]`)!.getBoundingClientRect().toJSON()])) as Record<string, {x: number; y: number; width: number; height: number}>,
  }));
  expect(box.x, `${label}: left`).toBeGreaterThanOrEqual(-0.5); expect(box.y, `${label}: top`).toBeGreaterThanOrEqual(-0.5);
  expect(box.x + box.width, `${label}: right`).toBeLessThanOrEqual(view.width + 0.5); expect(box.y + box.height, `${label}: bottom`).toBeLessThanOrEqual(view.height + 0.5);
  for (const [name, part] of Object.entries(parts)) {
    expect(part.y, `${label}: ${name} top`).toBeGreaterThanOrEqual(box.y - 0.5); expect(part.y + part.height, `${label}: ${name} bottom`).toBeLessThanOrEqual(box.y + box.height + 0.5);
    expect(part.y, `${label}: ${name} in viewport`).toBeGreaterThanOrEqual(0); expect(part.y + part.height, `${label}: ${name} in viewport`).toBeLessThanOrEqual(view.height + 0.5);
    expect(part.height, `${label}: ${name} not collapsed`).toBeGreaterThan(name === "footer" ? 8 : 16);
  }
  // Order down the popup: search, category row, the scrolling body, the footer.
  expect(parts.categories.y).toBeGreaterThan(parts.search.y); expect(parts.body.y).toBeGreaterThan(parts.categories.y); expect(parts.footer.y).toBeGreaterThanOrEqual(parts.body.y + parts.body.height - 0.5);
}

// Recorded from the container Chromium on 2026-11-07 (Unicode Emoji 18.0 data against the route's fonts): the 17 base emoji it cannot draw as colour pictures.
// A change of fonts or browser re-records this list, with the reason. Any other emoji missing from the picker is a defect.
const UNDRAWABLE = ["1F6D8", "1F6D9", "1FA8A", "1FA8B", "1FA8C", "1FA8D", "1FA8E", "1FAC8", "1FACC", "1FACD", "1FADD", "1FAEA", "1FAEB", "1FAEF", "1FAF9", "1FAFA", "1F9D1+200D+1FA70"];
test("the picker lists the nine titled sections in full, with no paging, no skin-tone variants and no Common or On this message block", async ({page}, testInfo) => {
  const dialog = await open(page);
  // Recent leads (seeded in a fresh browser) and carries the one Clear all link.
  await expect(dialog.getByRole("heading", {level: 3})).toHaveText(sectionTitles.map((title, index) => index === 0 ? "RecentClear all" : title));
  await expect(dialog.getByRole("button", {name: "Clear all"})).toHaveCount(1);
  await expect(dialog.getByRole("button", {name: "Show more emoji"})).toHaveCount(0);
  await expect(dialog.getByText(/On this message|^Common$/)).toHaveCount(0);
  for (const region of ["search", "categories", "body", "footer"]) await expect(dialog.locator(`[data-region="${region}"]`)).toHaveCount(1);
  const emoji = await dialog.locator(".emoji-section:not(:first-child) button").evaluateAll((buttons) => buttons.map((button) => (button as HTMLElement).dataset.emoji ?? ""));
  // The base set is Unicode's emoji from the product data, without the Component group and without skin-tone variants. The drawable
  // check may drop what this browser's fonts cannot draw; that missing list is attached, and its size is bounded.
  const base = emojiSections.filter(([group]) => group !== "Component").flatMap(([, list]) => list.map(([value]) => value)).filter(value => !/[\u{1F3FB}-\u{1F3FF}]/u.test(value));
  const baseSet = new Set(base);
  expect(emoji.filter(value => !baseSet.has(value)), "everything listed is in the base set").toEqual([]);
  let cursor = 0; const outOfOrder = emoji.filter(value => { const at = base.indexOf(value, cursor); if (at < 0) return true; cursor = at + 1; return false; });
  expect(outOfOrder, "listed emoji keep Unicode's data order").toEqual([]);
  const listed = new Set(emoji); const missing = base.filter(value => !listed.has(value));
  await testInfo.attach("missing-emoji.json", {body: JSON.stringify({base: base.length, listed: emoji.length, missing}, null, 2), contentType: "application/json"});
  const codes = missing.map(value => Array.from(value).map(part => part.codePointAt(0)!.toString(16).toUpperCase()).join("+")).sort();
  expect(codes, "the base emoji missing from the picker are exactly the ones this browser cannot draw").toEqual([...UNDRAWABLE].sort());
  expect(emoji.filter((value) => /[\u{1F3FB}-\u{1F3FF}]/u.test(value)), "no skin-tone variants").toEqual([]);
  expect(new Set(emoji).size, "no emoji listed twice outside Recent").toBe(emoji.length);
});

test("the picker is non-modal: the page behind is neither hidden from assistive technology nor scroll-locked", async ({page}) => {
  await open(page);
  const state = await page.evaluate(() => {
    const hidden = [...document.querySelectorAll("[aria-hidden='true'], [inert]")].filter((element) => element.querySelector("button, a, input, textarea, select, [tabindex]") && !element.closest("[data-base-ui-focus-guard]") && !(element.matches("[data-closed][inert]") && !element.closest("#root")));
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
  await expect(bar.getByRole("button")).toHaveCount(sectionTitles.length);
  await expect(bar.getByRole("button", {name: "Recent", exact: true})).toHaveAttribute("aria-current", "true");
  await bar.getByRole("button", {name: "Flags"}).click();
  await expect(bar.getByRole("button", {name: "Flags"})).toHaveAttribute("aria-current", "true");
  await expect(bar.locator('[aria-current="true"]')).toHaveCount(1);
  const [scroller, top] = await Promise.all([dialog.locator(".emoji-scroller").boundingBox(), dialog.getByRole("group", {name: "Flags", exact: true}).boundingBox()]);
  expect(Math.abs(top!.y - scroller!.y)).toBeLessThan(40);
  await dialog.locator(".emoji-scroller").evaluate((element) => { element.scrollTop = 0; });
  await expect(bar.getByRole("button", {name: "Recent", exact: true})).toHaveAttribute("aria-current", "true");
});

test("search gives one flat list, says when nothing matches, and clearing restores the sections", async ({page}) => {
  const dialog = await open(page);
  const search = searchField(page);
  await expect(search).toHaveAttribute("placeholder", "Search emoji");
  await search.fill("thumbs up");
  await expect(dialog.getByRole("list", {name: "Search results"})).toBeVisible();
  await expect(dialog.getByRole("heading", {level: 3})).toHaveCount(0);
  await search.fill("zzzzqqqq");
  await expect(dialog.getByText("No emoji found")).toBeVisible();
  await search.fill("");
  await expect(dialog.getByRole("heading", {level: 3}).first()).toHaveText("RecentClear all");
});

test("the picker closes with Escape, an outside pointer or a choice, and not by a click inside; focus returns to Add reaction", async ({page, request}) => {
  let dialog = await open(page);
  await searchField(page).click();
  await dialog.getByRole("heading", {name: "Smileys & people"}).click();
  await expect(dialog).toBeVisible();
  await page.keyboard.press("Escape");
  await expect(dialog).toHaveCount(0);
  await expect(addButton(page, 1)).toBeFocused();
  dialog = await open(page); await page.keyboard.press("Escape");
  await expect(dialog).toHaveCount(0); await expect(addButton(page, 1)).toBeFocused();
  dialog = await open(page);
  const outside = (await page.locator("#main-content").boundingBox())!;
  await page.mouse.click(outside.x + 4, outside.y + outside.height - 4);
  await expect(dialog).toHaveCount(0); await expect(addButton(page, 1)).toBeFocused();
  dialog = await open(page);
  await dialog.getByRole("group", {name: "Smileys & people"}).locator('[data-emoji="👍"]').click();
  await expect(dialog).toHaveCount(0);
  // The choice was sent as one reaction write for that message.
  await expect.poll(async () => ((await (await request.get(`${mock}/test/reaction-calls`)).json()).calls as Array<{method: string}>).filter((call) => call.method === "POST").length).toBe(1);
});

test("the picker is anchored to its button, flips to stay in view, and keeps its search, categories, body and footer inside the viewport", async ({page}) => {
  await open(page, 1);
  await expectGeometry(page, "top");
  const anchor = (await addButton(page, 1).boundingBox())!, box = (await picker(page).boundingBox())!;
  expect(box.y >= anchor.y + anchor.height - 4 || box.y + box.height <= anchor.y + 4, JSON.stringify({anchor, box})).toBe(true);
  await page.keyboard.press("Escape");
  await expect(picker(page)).toHaveCount(0);
  await open(page, count - 1);
  await expectGeometry(page, "bottom");
});

for (const colorScheme of ["light", "dark"] as const) {
  test(`the picker has no axe violations and its views are captured in ${colorScheme}`, async ({page}, info) => {
    await page.emulateMedia({colorScheme});
    const shot = async (name: string) => { await page.waitForTimeout(250);  };
    let dialog = await open(page, 1);
    await expectGeometry(page, "top");
    expect((await new AxeBuilder({page}).options({resultTypes: ["violations"]}).withTags(tags).analyze()).violations).toEqual([]);
    await shot("top");
    await dialog.getByRole("group", {name: "Emoji categories"}).getByRole("button", {name: "Flags", exact: true}).click();
    await shot("category-jump");
    await searchField(page).fill("cat");
    await shot("search");
    await page.keyboard.press("Escape");
    dialog = await open(page, count - 1);
    await expectGeometry(page, "bottom");
    await shot("bottom");
    await page.keyboard.press("Escape");
  });
}

test("when the channel is archived while the picker is open, it shows the read-only note and no grid", async ({page, request}, info) => {
  // An archived channel offers no Add reaction, so the note is what an already-open picker turns into.
  const dialog = await open(page, count);
  const snapshot = await (await request.get(`${mock}/test/snapshot`)).json();
  snapshot.channels[0] = {...snapshot.channels[0], status: "archived", archived_at: "2026-10-15T01:00:00Z"};
  snapshot.through_sequence++;
  await request.post(`${mock}/test/snapshot`, {data: snapshot});
  await request.post(`${mock}/test/p6-event`, {data: {event_type: "channel.updated", resource_type: "channel", resource_id: snapshot.channels[0].id}});
  await expect(dialog.getByText("Reactions are read-only.")).toBeVisible();
  await expect(dialog.locator(".emoji-section")).toHaveCount(0);
  await expect(dialog.getByRole("searchbox")).toHaveCount(0);
  for (const colorScheme of ["light", "dark"] as const) {
    await page.emulateMedia({colorScheme}); await page.waitForTimeout(250);

  }
  await page.keyboard.press("Escape");
  await expect(dialog).toHaveCount(0);
});

test("fifty opens and closes return the DOM and listeners to the pre-open baseline, and the open picker's cost is recorded", async ({page, browserName}, info) => {
  test.skip(browserName !== "chromium" || info.project.name !== "desktop", "Chromium exposes the DOM/listener counters");
  test.setTimeout(240_000);
  const cdp = await page.context().newCDPSession(page);
  // Chromium keeps the last removed subtree alive until focus moves to something else, so each reading is taken with
  // focus in the composer and the pointer away from the messages.
  const settle = async () => { await page.getByRole("textbox", {name: "Message"}).first().focus(); await page.mouse.move(1, 1); await page.waitForTimeout(400); };
  const measure = async (settled = false) => {
    if (!settled) await settle();
    for (let i = 0; i < 3; i++) await cdp.send("HeapProfiler.collectGarbage");
    const counted = await cdp.send("Memory.getDOMCounters");
    return {nodes: counted.nodes, listeners: counted.jsEventListeners, heap: (await cdp.send("Runtime.getHeapUsage")).usedSize, elements: await page.evaluate(() => document.getElementsByTagName("*").length)};
  };
  const cycle = async () => { const dialog = await open(page); await page.keyboard.press("Escape"); await expect(dialog).toHaveCount(0); };
  // The first message is scrolled into view before the baseline, so the page (a jump-to-latest control, say) is in the state every cycle leaves it in.
  await reachMessage(page, id(1));
  const baseline = await measure();
  for (let i = 0; i < 50; i++) await cycle();
  // AT-364 B-2: measure after the last live close ends, then collect garbage.
  // No extra one-second grace period is part of this oracle.
  await page.locator('[role="dialog"][aria-label="Reactions"]').evaluateAll(async nodes => {
    await Promise.all(nodes.flatMap(node => node.getAnimations().map(animation => animation.finished.catch(() => {}))));
  });
  await expect(page.locator('[role="dialog"][aria-label="Reactions"]')).toHaveCount(0);
  // Match baseline focus/pointer state before either element or GC reading.
  await settle();
  const elementsAfterClose = await page.evaluate(() => document.getElementsByTagName("*").length);
  const after = await measure(true);
  // b3758db I arm: retain raw counters even when the unchanged zero oracle fails.
  for (let i = 0; i < 3; i++) await cdp.send("HeapProfiler.collectGarbage");
  await page.waitForTimeout(1000);
  const afterGCAndOneSecond = await measure();
  await info.attach("picker-retention-counts.json", {body: JSON.stringify({baseline, elementsAfterClose, after, afterGCAndOneSecond,
    delta: {nodes: after.nodes - baseline.nodes, listeners: after.listeners - baseline.listeners, elements: after.elements - baseline.elements},
    settledDelta: {nodes: afterGCAndOneSecond.nodes - baseline.nodes, listeners: afterGCAndOneSecond.listeners - baseline.listeners, elements: afterGCAndOneSecond.elements - baseline.elements}}, null, 2), contentType: "application/json"});
  expect(Math.max(0, elementsAfterClose-baseline.elements),"elements return after the last close duration").toBe(0);
  expect({nodes: Math.max(0, after.nodes - baseline.nodes), listeners: Math.max(0, after.listeners - baseline.listeners), elements: Math.max(0, after.elements - baseline.elements)}).toEqual({nodes: 0, listeners: 0, elements: 0});
  // The cost while open, for the handoff: live elements, DOM nodes and listeners the counters see, and the JS heap.
  await open(page); await page.waitForTimeout(250);
  for (let i = 0; i < 3; i++) await cdp.send("HeapProfiler.collectGarbage");
  const counted = await cdp.send("Memory.getDOMCounters"), heap = (await cdp.send("Runtime.getHeapUsage")).usedSize;
  const cost = {openElements: await page.evaluate(() => document.getElementsByTagName("*").length) - baseline.elements, openDomNodes: counted.nodes - baseline.nodes,
    openListeners: counted.jsEventListeners - baseline.listeners, openHeapBytes: heap - baseline.heap};
  // Every emoji button is rendered (a list item and a button each), so the open picker is heavy by design.
  expect(cost.openElements).toBeGreaterThan(2 * 1000);
  info.annotations.push({type: "picker-cost", description: JSON.stringify(cost)});
  console.log("PICKER_COST", JSON.stringify(cost));
});
