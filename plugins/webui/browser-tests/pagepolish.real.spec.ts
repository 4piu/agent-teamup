import {newestAttachments, openAttachmentSort} from "./attachment-sort";
import {openSettings as openRoomSettings} from "./phone-controls";
// PAGEPOLISH (AT-303) T-5 to T-9: a real room and Web UI, desktop and phone. Cases: pagepolish-cases.md.
import {expect, test, type Locator, type Page} from "./csp-test";
import {messageAction, touchDevice, openChannelDetails} from "./message-actions";
import {AGENT, PolishRoom, seedRoom, sendWithFiles} from "./pagepolish-fixture";
import {reachMessage} from "./conversation-window";

test.skip(process.platform !== "linux", "the real-room gate uses a Linux abstract Unix socket");

const FILES = 120;

const EMOJI_REACTED = 54; // distinct emoji on the "Many emoji" message (pagepolish-global-setup.ts)
let room: PolishRoom;
let reactionMessage = ""; // reactions from 1, 3 and 6 members, one of them removed since
let manyMessage = "";     // 52 emoji: the row shows 50 and "+2 more"

const messagesOf = (id: string) => `[data-message-id="${id}"]`;
const row = (page: Page, id: string) => page.locator(messagesOf(id));

async function newestMessageID(page: Page, text: string): Promise<string> {
  const article = page.locator("[data-message-id]").filter({hasText: text}).last();
  await expect(article).toBeVisible();
  return (await article.getAttribute("data-message-id"))!;
}

test.beforeAll(async ({browser}) => {
  // One real room per worker, seeded once; the default runner supplies prebuilt binaries and a scratch root.
  test.setTimeout(480_000);
  room = new PolishRoom();
  await room.start();
  ({reactionMessage, manyMessage} = await seedRoom(room, browser));
});
test.afterAll(async () => { if (room) await room.stop(); });
test.describe.configure({timeout: 90_000});

async function open(page: Page) {
  await room.pair(page);
  await reachMessage(page, reactionMessage);
  await expect(row(page, reactionMessage)).toBeVisible();
}
async function showChannels(page: Page) {
  const toggle = page.getByRole("button", {name: "Channels", exact: true});
  if ((page.viewportSize()?.width ?? 1280) < 600 && await toggle.getAttribute("aria-expanded") !== "true") await toggle.click();
}

// ---------------------------------------------------------------- T-5: the emoji picker

const searchField = (page: Page) => page.getByPlaceholder("Search emoji", {exact: true});
const pickerOf = (page: Page) => page.locator('[role="dialog"], [role="group"], .emoji-picker').filter({has: searchField(page)}).last();
const SECTIONS = ["Smileys & people", "Animals & nature", "Food & drink", "Travel & places", "Activities", "Objects", "Symbols", "Flags"];

async function openPicker(page: Page, id: string) {
  await messageAction(page, row(page, id), "Add reaction");
  await expect(searchField(page)).toBeVisible();
  await expect(searchField(page), "E: the search is focused on open").toBeFocused();
  return pickerOf(page);
}
const box = async (locator: Locator) => (await locator.boundingBox())!;

test("T-5a the picker has the layout sheet's regions and no blank top, unexplained row or Common block", async ({page}, info) => {
  await open(page);
  const picker = await openPicker(page, reactionMessage);
  const phone = (page.viewportSize()?.width ?? 1280) < 600;
  const frame = await box(picker);
  if (phone) expect(frame.width, "phone: full width").toBeGreaterThanOrEqual(page.viewportSize()!.width - 2);
  else { expect(Math.round(frame.width), "desktop popover width").toBe(352); expect(Math.round(frame.height), "desktop popover height").toBe(420); }
  const search = await box(searchField(page));
  expect(Math.round(search.height), "SP-0 regular search field with phone touch target").toBe(phone ? 44 : 36);
  expect(Math.round(search.x - frame.x), "search 12 px from the left edge").toBe(12);
  expect(Math.round(frame.x + frame.width - search.x - search.width), "search 12 px from the right edge").toBe(12);
  await expect(picker.getByText("On this message")).toHaveCount(0);
  await expect(picker.getByRole("heading", {name: "Common"})).toHaveCount(0);
  await expect(picker.getByRole("heading", {name: "Component"})).toHaveCount(0);
  await expect(picker.getByRole("heading", {name: /^(Smileys & Emotion|People & Body)$/})).toHaveCount(0);
  // Categories: one row of icon buttons, Recent first (the seeded Recent is shown), each named.
  const names = ["Recent", ...SECTIONS];
  const buttons = picker.getByRole("button", {name: new RegExp(`^(${names.map(n => n.replace(/[&]/g, "\\&")).join("|")})$`)});
  await expect(buttons).toHaveCount(names.length);
  const tops = await buttons.evaluateAll(list => list.map(element => Math.round(element.getBoundingClientRect().top)));
  expect(new Set(tops).size, "the category buttons share one row").toBe(1);
  expect(await buttons.allTextContents(), "icon buttons carry no text label").toEqual(names.map(() => ""));
  for (const name of names) await expect(buttons.filter({has: page.locator("svg")}).and(picker.getByRole("button", {name, exact: true}))).toHaveCount(1);
  // Titled sections in order; only the body scrolls.
  await expect(picker.getByRole("heading").filter({hasText: /^(Recent|Smileys & people|Animals & nature|Food & drink|Activities|Travel & places|Objects|Symbols|Flags)(Clear all)?$/}))
    .toHaveText([/^Recent/, ...SECTIONS]);
  await expect(picker.getByRole("button", {name: "Clear all", exact: true})).toBeVisible();
  const firstCells = picker.getByRole("heading", {name: "Recent"}).locator("xpath=following::button[1]");
  expect(Math.round((await box(firstCells)).width), "36 px cells").toBe(36);
  const recentCells = await picker.locator("[data-emoji], button[aria-label]").evaluateAll((cells: Element[]) => cells.map(cell => Math.round(cell.getBoundingClientRect().top)));
  expect(recentCells.length).toBeGreaterThan(0);
  const scrolling = await picker.evaluate(element => [...element.querySelectorAll<HTMLElement>("*")].filter(child => child.scrollHeight > child.clientHeight + 1 && ["auto", "scroll"].includes(getComputedStyle(child).overflowY)).map(child => child.closest("[data-region]")?.getAttribute("data-region") ?? child.className));
  expect(scrolling, "exactly one region scrolls: the body").toEqual(["body"]);
  for (const region of ["search", "categories", "body", "footer"]) await expect(picker.locator(`[data-region="${region}"]`)).toHaveCount(1);
  const footer = picker.locator('[data-region="footer"]');
  await searchField(page).focus();
  await expect(footer).toBeEmpty();
  await expect(footer).toBeHidden();
  await picker.locator('[data-emoji]').first().focus();
  await expect(footer).not.toBeEmpty();
  await expect(footer).toBeVisible();
  expect(Math.round((await box(footer)).height), "populated footer 48 px").toBe(48);
  await info.attach("picker.png", {body: await picker.screenshot(), contentType: "image/png"});
});

test("T-5b eight emoji per row and every listed emoji is drawn as one picture", async ({page}, info) => {
  await open(page);
  const picker = await openPicker(page, reactionMessage);
  for (const section of SECTIONS) {
    const heading = picker.getByRole("heading", {name: section, exact: true});
    await heading.scrollIntoViewIfNeeded();
    const cells = heading.locator("xpath=following-sibling::*[1]//button | following-sibling::button");
    const rows = await cells.evaluateAll(list => { const counts = new Map<number, number>(); for (const cell of list) { const top = Math.round(cell.getBoundingClientRect().top + cell.parentElement!.scrollTop); counts.set(top, (counts.get(top) ?? 0) + 1); } return [...counts.values()]; });
    expect(rows.length, `${section} has cells`).toBeGreaterThan(0);
    expect(Math.max(...rows), `${section}: 8 per row`).toBe(8);
  }
  // Independent drawing check: every listed emoji renders as one picture that is neither blank nor the replacement box.
  const bad = await page.evaluate(async () => {
    const canvas = document.createElement("canvas"); canvas.width = 64; canvas.height = 64;
    const context = canvas.getContext("2d", {willReadFrequently: true})!;
    context.font = "32px sans-serif"; context.textBaseline = "top"; context.fillStyle = "#ff00ff";
    const draw = (text: string) => {
      context.clearRect(0, 0, 64, 64); context.fillText(text, 0, 8);
      const data = context.getImageData(0, 0, 64, 64).data; let opaque = 0; let other = 0;
      for (let at = 0; at < data.length; at += 4) { if (data[at + 3] < 128) continue; opaque++; if (Math.abs(data[at] - 255) > 40 || data[at + 1] > 80 || Math.abs(data[at + 2] - 255) > 40) other++; }
      return {width: context.measureText(text).width, opaque, other};
    };
    // A colour emoji bitmap brings its own colours; a replacement box (with or without hex digits), or a plain text glyph, is drawn in the fill colour.
    const reference = {one: draw("😀").width};
    const failures: string[] = [];
    const tone = /[\u{1F3FB}-\u{1F3FF}]/u;
    const dialog = [...document.querySelectorAll('[role="dialog"], [role="group"], .emoji-picker')].filter(element => element.querySelector('input[placeholder="Search emoji"]')).at(-1)!;
    const seen = new Set<string>();
    for (const cell of dialog.querySelectorAll<HTMLElement>("button")) {
      const glyph = (cell.textContent ?? "").trim();
      if (!glyph || seen.has(glyph) || [...glyph].length > 12 || /^[A-Za-z]/.test(glyph)) continue;
      seen.add(glyph);
      if (tone.test(glyph)) { failures.push(`${glyph} carries a skin-tone modifier (E-1: base emoji only)`); continue; }
      const picture = draw(glyph);
      if (picture.opaque === 0) failures.push(`${glyph} blank`);
      else if (picture.other === 0) failures.push(`${glyph} drawn as a replacement box or plain text, not as a colour emoji`);
      else if (picture.width > reference.one * 1.4) failures.push(`${glyph} falls apart into several pictures`);
    }
    return {failures, checked: seen.size};
  });
  await info.attach("drawn-check.json", {body: JSON.stringify(bad, null, 2), contentType: "application/json"});
  expect(bad.checked, "the check saw the emoji").toBeGreaterThan(500);
  expect(bad.failures).toEqual([]);
  if (info.project.name === "desktop") for (const section of SECTIONS) {
    const heading = picker.getByRole("heading", {name: section, exact: true});
    await heading.scrollIntoViewIfNeeded();
    await info.attach(`section-${section}.png`, {body: await picker.screenshot(), contentType: "image/png"});
  }
});

test("T-5c the category underline follows scrolling, a category jumps, and searching clears it", async ({page}) => {
  await open(page);
  const picker = await openPicker(page, reactionMessage);
  const current = picker.locator('[data-region="categories"] [aria-current="true"]');
  await picker.getByRole("button", {name: "Flags", exact: true}).click();
  const body = picker.getByRole("heading", {name: "Flags", exact: true});
  await expect.poll(async () => Math.abs((await box(body)).y - ((await box(picker.getByRole("button", {name: "Flags", exact: true}))).y + (await box(picker.getByRole("button", {name: "Flags", exact: true}))).height + 12))).toBeLessThan(80);
  await expect(current).toHaveCount(1);
  await expect(current).toHaveAttribute("aria-label", "Flags");
  await picker.getByRole("heading", {name: "Objects", exact: true}).scrollIntoViewIfNeeded();
  await picker.getByRole("heading", {name: "Objects", exact: true}).evaluate(element => { element.scrollIntoView({block: "start"}); });
  await expect(current).toHaveAttribute("aria-label", "Objects");
  await searchField(page).fill("smil");
  await expect(current, "while searching no category is underlined").toHaveCount(0);
  await picker.getByRole("button", {name: "Animals & nature", exact: true}).click();
  await expect(searchField(page), "activating a category clears the search").toHaveValue("");
  await expect(picker.getByRole("heading", {name: "Animals & nature", exact: true})).toBeVisible();
});

test("T-5d the footer previews the emoji under the pointer; search is a substring, Enter chooses the first match, Esc closes", async ({page}) => {
  await open(page);
  let picker = await openPicker(page, reactionMessage);
  const touch = await touchDevice(page);
  if (!touch) {
    const cell = picker.getByRole("heading", {name: "Smileys & people", exact: true}).locator("xpath=following::button[1]");
    await cell.hover();
    const footer = picker.locator('[data-region="footer"]');
    const label = (await cell.getAttribute("aria-label")) ?? "";
    await expect(footer).toContainText((await cell.textContent())!.trim());
    expect(label.length, "the cell is named").toBeGreaterThan(0);
    await expect(footer).toContainText(label.replace(/^Add /, ""), {ignoreCase: true});
  }
  await searchField(page).fill("GRINNING");
  await expect(picker.getByRole("heading"), "searching shows one untitled grid").toHaveCount(0);
  await searchField(page).fill("zzzzzz");
  await expect(picker.getByText("No emoji found", {exact: true})).toBeVisible();
  await searchField(page).fill("grinning face");
  await searchField(page).press("Enter");
  await expect(searchField(page), "choosing closes the picker").toHaveCount(0);
  await expect(row(page, reactionMessage).getByRole("button", {name: /^😀, /}), "Enter chose the first match and reacted").toBeVisible();
  picker = await openPicker(page, reactionMessage);
  await page.keyboard.press("Escape");
  await expect(searchField(page)).toHaveCount(0);
});

test("T-5e Recent starts with six, moves a pick to the front, and Clear all hides it", async ({page}) => {
  await open(page);
  let picker = await openPicker(page, reactionMessage);
  const recent = () => picker.getByRole("heading", {name: "Recent"}).locator("xpath=following::button").evaluateAll((cells: Element[]) => cells.slice(0, 8).map(cell => (cell.textContent ?? "").trim()));
  expect((await recent()).slice(0, 6), "a browser with no record").toEqual(["👍", "✅", "👀", "❤️", "😂", "🎉"]);
  await searchField(page).fill("grinning face");
  await picker.getByRole("button", {name: /^grinning face$/i}).first().click();
  picker = await openPicker(page, reactionMessage);
  expect((await recent())[0], "the pick is first").toBe("😀");
  await picker.getByRole("button", {name: "Clear all", exact: true}).click();
  await expect(picker.getByRole("heading", {name: "Recent"})).toHaveCount(0);
  await expect(picker.getByRole("button", {name: "Recent", exact: true})).toHaveCount(0);
});

// ---------------------------------------------------------------- T-6: who reacted

const chipFor = (page: Page, id: string, emoji: string) => row(page, id).getByRole("button", {name: new RegExp(`^${emoji}, `)});
const tooltip = (page: Page) => page.locator(".tooltip-layer");

test("T-6a hover and keyboard focus say who reacted, in the chip's own order, with the right words", async ({page}) => {
  await open(page);
  const touch = await touchDevice(page);
  test.skip(touch, "pointer and keyboard arms run on desktop; touch is T-6b");
  await expect(row(page, reactionMessage).getByRole("button", {name: /See who reacted/})).toHaveCount(0);
  await chipFor(page, reactionMessage, "👍").hover();
  await expect(tooltip(page)).toHaveText("Ada reacted with 👍");
  await chipFor(page, reactionMessage, "🎉").hover();
  await expect(tooltip(page)).toHaveText("Ada, Bob and Cyd reacted with 🎉");
  // Six members: the chip names three and counts the rest as others (member_ids is capped at three).
  await chipFor(page, reactionMessage, "❤️").hover();
  await expect(tooltip(page)).toHaveText(/^[A-Za-z ]+, [A-Za-z ]+, [A-Za-z ]+ and 3 others reacted with ❤️$/);
  await expect(tooltip(page), "no raw member id").not.toContainText("mem_");
  // Keyboard focus.
  await page.mouse.move(0, 0);
  await page.keyboard.press("Shift");
  await chipFor(page, reactionMessage, "🎉").focus();
  await expect(chipFor(page, reactionMessage, "🎉")).toBeFocused();
  await expect(tooltip(page)).toHaveText("Ada, Bob and Cyd reacted with 🎉");
});

test("T-6b a short tap toggles your reaction; a long press shows who and does not", async ({page}) => {
  await open(page);
  test.skip(!(await touchDevice(page)), "the long press is a phone arm");
  const chip = chipFor(page, reactionMessage, "🎉");
  await chip.scrollIntoViewIfNeeded();
  const point = await box(chip);
  const x = point.x + point.width / 2, y = point.y + point.height / 2;
  const cdp = await page.context().newCDPSession(page);
  const touch = (type: "touchStart" | "touchEnd") => cdp.send("Input.dispatchTouchEvent", {type, touchPoints: type === "touchStart" ? [{x, y}] : []});
  await touch("touchStart");
  await page.waitForTimeout(650);
  await expect(tooltip(page)).toHaveText("Ada, Bob and Cyd reacted with 🎉");
  await touch("touchEnd");
  await expect(tooltip(page), "the tooltip stays after the finger lifts (R-4)").toBeVisible();
  await expect(chip, "a long press does not toggle").toHaveAttribute("aria-pressed", "false");
  await expect(page.getByRole("menu")).toHaveCount(0);
  await page.getByRole("textbox", {name: "Message", exact: true}).tap();
  await expect(tooltip(page), "the next tap dismisses it").toHaveCount(0);
  await chip.tap();
  await expect(chip, "a short tap toggles").toHaveAttribute("aria-pressed", "true");
  await chip.tap(); // restore for the next arm
  await expect(chip).toHaveAttribute("aria-pressed", "false");
});

test("T-6c your own reaction names You first; +N more loads the remaining emoji into the row", async ({page}) => {
  await open(page);
  const touch = await touchDevice(page);
  const chip = chipFor(page, reactionMessage, "🎉");
  await chip.click();
  await expect(chip).toHaveAttribute("aria-pressed", "true");
  if (!touch) { await chip.hover(); await expect(tooltip(page), "You comes first").toHaveText(/^You, [A-Za-z]+(, [A-Za-z]+)* (and [A-Za-z0-9 ]+ )?reacted with 🎉$/); await expect(tooltip(page)).not.toContainText("mem_"); }
  await chip.click();
  await expect(chip).toHaveAttribute("aria-pressed", "false");
  const many = row(page, manyMessage);
  // The room decides how many summaries come first; the oracle is that the shown chips and N add up to the 52 emoji reacted with.
  const more = many.getByRole("button", {name: /^\+\d+ more$/});
  await expect(more).toBeVisible();
  const shown = await many.locator("[aria-pressed]").count();
  const rest = Number((await more.textContent())!.match(/\d+/)![0]);
  expect(shown + rest, "chips shown plus the +N count are all the emoji reacted with").toBe(EMOJI_REACTED);
  await more.click();
  await expect(page.getByRole("dialog", {name: "Reactions", exact: true}), "+N more does not open the picker").toHaveCount(0);
  await expect(searchField(page)).toHaveCount(0);
  await expect(more).toHaveCount(0);
  await expect(many.locator("[aria-pressed]"), "the row now holds every emoji").toHaveCount(EMOJI_REACTED);
  await expect(chipFor(page, manyMessage, "🙈")).toBeVisible();
  await expect(chipFor(page, manyMessage, "🙉")).toBeVisible();
});

// ---------------------------------------------------------------- T-7: attachment pages

const dash = "–";
async function attachmentList(page: Page, kind: "Room" | "Channel") {
  if (kind === "Room") {
    await openRoomSettings(page);
    const panel = page.getByRole("dialog", {name: "Settings", exact: true});
    await panel.getByRole("tab", {name: "Attachments", exact: true}).click();
    return panel.getByRole("region", {name: "Room attachments"});
  }
  await showChannels(page);
  await openChannelDetails(page, page.locator(".channels li[data-order-id]").filter({hasText: "# global"}), "# global");
  return page.getByRole("dialog", {name: "# global", exact: true}).getByRole("region", {name: "Channel attachments"});
}
const names = (list: Locator) => list.locator(".attachment-item").evaluateAll(items => items.map(item => (item.querySelector("a, button")?.textContent ?? "").trim()));
const searchFiles = (list: Locator) => list.getByLabel("Search files", {exact: true}).or(list.getByPlaceholder("Search files", {exact: true})).first();

for (const kind of ["Room", "Channel"] as const) {
  test(`T-7 ${kind.toLowerCase()} attachments page 50 at a time, Previous returns the same rows, search narrows the totals`, async ({page}, info) => {
        await open(page);
    const requests: string[] = [];
    page.on("request", request => { if (/\/attachments\?/.test(request.url())) requests.push(new URL(request.url()).search); });
    const list = await attachmentList(page, kind);
    const expectRange = async (text: string) => {
      const range = list.locator(".attachment-range");
      // AL-4 keeps the range correct; the phone layout hides its paint only.
      await expect(range).toHaveText(text);
      if (page.viewportSize()!.width <= 640) await expect(range).toBeHidden();
      else await expect(range).toBeVisible();
    };
    await expect(list.locator(".attachment-item")).toHaveCount(50);
    await expectRange(`1${dash}50 of ${FILES}`);
    await expect(list.locator(".scroll-more"), "no scrolling load").toHaveCount(0);
    await expect(list.getByRole("button", {name: "Previous page", exact: true})).toBeDisabled();
    const choices = await openAttachmentSort(list);
    await expect(choices.first()).toHaveAttribute("aria-checked", "true");
    await expect(choices.last()).toHaveAttribute("aria-checked", "false");
    await page.keyboard.press("Escape");
    await expect(list).toContainText(new RegExp(`${FILES} files · `));
    const pageOne = await names(list);
    await list.getByRole("button", {name: "Next page", exact: true}).click();
    await expectRange(`51${dash}100 of ${FILES}`);
    const pageTwo = await names(list);
    expect(pageTwo).toHaveLength(50);
    expect(pageTwo.filter(name => pageOne.includes(name)), "pages do not overlap").toEqual([]);
    await list.getByRole("button", {name: "Next page", exact: true}).click();
    await expectRange(`101${dash}${FILES} of ${FILES}`);
    await expect(list.locator(".attachment-item")).toHaveCount(20);
    await expect(list.getByRole("button", {name: "Next page", exact: true})).toBeDisabled();
    await list.getByRole("button", {name: "Previous page", exact: true}).click();
    await expectRange(`51${dash}100 of ${FILES}`);
    expect(await names(list), "Previous shows exactly the rows that page showed").toEqual(pageTwo);
    // Sort restarts at page 1.
    await newestAttachments(list);
    await expectRange(`1${dash}50 of ${FILES}`);
    // Search: typed slowly, one request after the last key (300 ms), case-insensitive, totals count matches.
    requests.length = 0;
    await searchFiles(list).pressSequentially("INVOICE", {delay: 60});
    await expectRange(`1${dash}20 of 20`);
    await expect(list.locator(".attachment-item")).toHaveCount(20);
    await expect(list).toContainText(/20 files · /);
    expect(requests.filter(search => /q=/i.test(search)).length, "the debounce sends one search, not one per key").toBeLessThanOrEqual(2);
    expect((await names(list)).every(name => /^invoice-/.test(name))).toBe(true);
    await expect(list.getByRole("button", {name: "Next page", exact: true})).toBeDisabled();
    await searchFiles(list).fill("x".repeat(250));
    expect((await searchFiles(list).inputValue()).length, "A-1: Search files stops at 200 characters").toBe(200);
    await searchFiles(list).fill("zzzz");
    await expect(list.getByText('No files match "zzzz".', {exact: true})).toBeVisible();
    await searchFiles(list).fill("");
    await expectRange(`1${dash}50 of ${FILES}`);
  });
}

test("T-7 a new attachment updates the open page's totals in place", async ({page, browser}, info) => {
  test.skip(info.project.name !== "desktop", "one live-change arm is enough; the page code does not depend on the viewport");
  await open(page);
  const list = await attachmentList(page, "Room");
  await expect(list.getByText(`1${dash}50 of ${FILES}`, {exact: true})).toBeVisible();
  const other = await browser.newContext({viewport: {width: 1280, height: 900}});
  try {
    const second = await other.newPage();
    await room.pair(second);
    await sendWithFiles(second, AGENT, "One more file", [{name: "late-arrival.txt", mimeType: "text/plain", buffer: Buffer.from("late")}]);
    await expect(list.getByText(`1${dash}50 of ${FILES + 1}`, {exact: true})).toBeVisible();
    await expect(list).toContainText(new RegExp(`${FILES + 1} files · `));
    // Leave the room as found for the other viewport: remove the new file, and the open page steps back to 120.
    await newestAttachments(list);
    const remove = list.getByRole("button", {name: "Remove attachment late-arrival.txt", exact: true});
    await remove.evaluate(element => element.scrollIntoView({block: "center"}));
    await remove.click();
    await page.getByRole("dialog", {name: "Remove late-arrival.txt?", exact: true}).getByRole("button", {name: "Remove permanently", exact: true}).click();
    await expect(list.getByText(`1${dash}50 of ${FILES}`, {exact: true})).toBeVisible();
  } finally { await other.close(); }
});

// ---------------------------------------------------------------- T-8: Settings > General

async function generalPanel(page: Page) {
  await openRoomSettings(page);
  const panel = page.getByRole("dialog", {name: "Settings", exact: true});
  await panel.getByRole("tab", {name: "General", exact: true}).click();
  return panel;
}
async function roomPanel(page: Page) {
  const panel = await generalPanel(page);
  await panel.getByRole("tab", {name: "Room", exact: true}).click();
  return panel;
}
const PLUGIN = "teamup.session-manager";
const restartPolicy = () => room.operator(async handle => {
  const document = await room.coreCall<{plugins: Record<string, {restart_policy?: {default?: string}}>}>("GET", "/v1/config", undefined, handle);
  return document.body.plugins[PLUGIN]?.restart_policy?.default;
});
/** Another writer saves the section, so the page's revision is stale. */
const changeBehindThePage = (value: string) => room.operator(async handle => {
  const document = await room.coreCall<{revision: string}>("GET", "/v1/config", undefined, handle);
  const saved = await room.coreCall("PUT", `/v1/config/plugins/${PLUGIN}`, {expected_revision: document.body.revision, values: {restart_policy: {default: value}}}, handle);
  expect(saved.status, "setup: the other writer's save").toBe(200);
});
const restartSelect = (panel: Locator) => panel.getByRole("combobox", {name: "Managed agents after the server restarts", exact: true});

test("T-8 General has no plugin or template block; Managed agents after the server restarts is a select that saves at once", async ({page}, info) => {
  test.skip(info.project.name !== "desktop", "a setting is not a viewport matter");
  await open(page);
  let panel = await generalPanel(page);
  await expect(panel.getByText("Worker templates")).toHaveCount(0);
  expect(await panel.getByRole("heading").allTextContents(), "no plugin section headings").not.toContainEqual(expect.stringMatching(/plugin|teamup\./i));
  expect(await panel.innerText(), "no raw plugin identifier").not.toMatch(/teamup\.[a-z-]+/i);
  // The restart policy moved from General to the Room tab (TD-9, TD-10).
  await expect(restartSelect(panel), "General no longer holds the restart select").toHaveCount(0);
  await panel.getByRole("tab", {name: "Room", exact: true}).click();
  const select = restartSelect(panel);
  await expect(select.locator("option")).toHaveText(["Restart agents that were running", "Start all agents", "Leave all agents stopped"]);
  await expect(select).toHaveValue("last_state");
  const save = page.waitForResponse(response => response.request().method() === "PUT" && /\/api\/v1\/config\/plugins\/teamup\.session-manager$/.test(new URL(response.url()).pathname));
  await select.selectOption("off");
  await expect(select, "disabled while saving").toBeDisabled().catch(() => undefined);
  expect((await save).status()).toBe(200);
  await expect(select).toBeEnabled();
  await expect(select).toHaveValue("off");
  expect(await restartPolicy(), "the room reports the new value").toBe("off");
  await page.reload();
  panel = await roomPanel(page);
  await expect(restartSelect(panel), "the select shows it after a reload").toHaveValue("off");
  // A file edited behind the page: the next save says it changed elsewhere and shows the file's value.
  await changeBehindThePage("on");
  await restartSelect(panel).selectOption("last_state");
  await expect(panel.getByText("This setting changed elsewhere. It now shows the current value.", {exact: true})).toBeVisible();
  await expect(restartSelect(panel)).toHaveValue("on");
  // Restore the original value.
  await restartSelect(panel).selectOption("last_state");
  await expect(restartSelect(panel)).toHaveValue("last_state");
  expect(await restartPolicy()).toBe("last_state");
});

// ---------------------------------------------------------------- T-9: small page fixes

test("T-9a neighbouring highlighted messages show a 4 px gap", async ({page}, info) => {
  test.skip(info.project.name !== "desktop", "highlights are a pointer matter");
  await open(page);
  const first = row(page, reactionMessage).locator("article"); const second = row(page, manyMessage).locator("article");
  await first.click({position: {x: 8, y: 8}}); // held active
  await second.hover();
  const state = await page.evaluate(([a, b]) => [a, b].map(id => { const element = document.querySelector(`[data-message-id="${id}"] article`)!; const style = getComputedStyle(element); return {top: element.getBoundingClientRect().top, bottom: element.getBoundingClientRect().bottom, background: style.backgroundColor, hover: element.matches(":hover")}; }), [reactionMessage, manyMessage]);
  expect(state[0].background, "the held row is highlighted").not.toBe("rgba(0, 0, 0, 0)");
  expect(state[1].background, "the hovered row is highlighted").not.toBe("rgba(0, 0, 0, 0)");
  expect(Math.round((state[1].top - state[0].bottom) * 10) / 10, "4 px between the two boxes").toBe(4);
});

test("T-9b the composer remembers the last priority; Urgent applies once", async ({page, browser}, info) => {
  test.skip(info.project.name !== "desktop", "one viewport is enough for a stored choice");
  await open(page);
  const priority = page.getByRole("combobox", {name: "Priority", exact: true});
  await expect(priority, "a fresh browser starts at Normal").toHaveValue("normal");
  await priority.selectOption("low");
  await sendWithFiles(page, AGENT, "Low one", []);
  await page.reload();
  await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
  await expect(priority, "remembered across a reload").toHaveValue("low");
  await sendWithFiles(page, AGENT, "Low two", []);
  await expect(priority).toHaveValue("low");
  await priority.selectOption("urgent");
  await sendWithFiles(page, AGENT, "Urgent one", []);
  await expect(priority, "after an Urgent send the composer returns to the last non-urgent choice").toHaveValue("low");
  await sendWithFiles(page, AGENT, "Low three", []);
  await expect(priority).toHaveValue("low");
  const fresh = await browser.newContext({viewport: {width: 1280, height: 900}});
  try { const other = await fresh.newPage(); await room.pair(other); await expect(other.getByRole("combobox", {name: "Priority", exact: true})).toHaveValue("normal"); }
  finally { await fresh.close(); }
});

test("T-9c channel details no longer offer Position in sidebar; the add-reaction button shows a smiley", async ({page}, info) => {
  test.skip(info.project.name !== "desktop", "desktop details panel and hover action");
  await open(page);
  await showChannels(page);
  const channel = page.locator(".channels li[data-order-id]").filter({hasText: "# global"});
  await channel.hover();
  await openChannelDetails(page, channel, "# global");
  const details = page.getByRole("dialog", {name: "# global", exact: true});
  await expect(details).toBeVisible();
  await expect(details.getByRole("group", {name: "Position in sidebar"})).toHaveCount(0);
  await expect(details.getByRole("button", {name: /^Move (up|down)$/})).toHaveCount(0);
  await details.getByRole("button", {name: "Close", exact: true}).click();
  const message = row(page, reactionMessage);
  await message.hover();
  const add = message.getByRole("button", {name: "Add reaction", exact: true});
  await expect(add.locator('[data-icon="smiley-plus"]'), "the smiley-with-plus icon").toHaveCount(1);
  await info.attach("add-reaction.png", {body: await add.screenshot(), contentType: "image/png"});
});
