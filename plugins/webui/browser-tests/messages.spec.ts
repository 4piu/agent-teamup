import {expectComposerText} from "./composer-editor-helpers";
import {replyReceipt} from "./receipt-fixture";
import {openPaired} from "./auth-helpers";
import AxeBuilder from "./axe";
import {expect, test, type Page} from "./csp-test";
import {actionControl} from "./message-actions";
import {demoRoom} from "./demo-room.mjs";

// Compact message rows, formatting,
// folding, the per-message actions disclosure and composer keys.
const mock = `http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}`;

async function loadDemo(page: Page) {
  await openPaired(page);
  await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
  await expect(page.locator("#message-scroller li[data-message-id]").first()).toBeVisible();
}
const row = (page: Page, id: string) => page.locator(`#message-scroller li[data-message-id="${id}"]`);

async function loadFormattingMessage(page: Page) {
  const {history, inbox} = demoRoom();
  // The formatting cases need this message and its reply parent. Paging and
  // virtual placement have their own cases with a full history.
  await expect(await page.request.post(`${mock}/test/mailbox`, {data: {
    history: history.filter(message => message.id === "msg_054" || message.id === "msg_055"),
    inbox: {...inbox, messages: [], unseen_total: 0, unseen_urgent: 0},
  }})).toBeOK();
  await loadDemo(page);
  return row(page, "msg_055");
}

test.beforeEach(async ({request}) => {
  await request.post(`${mock}/test/reset`);
  await request.post(`${mock}/test/seed-demo`);
});
test.afterAll(async ({request}) => { await request.post(`${mock}/test/reset`); });

// The focused fold control stays inside the visible message pane.
async function expectInPane(page: Page, locator: ReturnType<Page["locator"]>) {
  const pane = (await page.locator("#message-scroller").boundingBox())!;
  const box = (await locator.boundingBox())!;
  expect(box.y).toBeGreaterThanOrEqual(pane.y - 1);
  expect(box.y + box.height).toBeLessThanOrEqual(pane.y + pane.height + 1);
}

for (const activation of ["pointer", "keyboard"] as const) {
  test(`a long message folds, keeps its full text, and expands in place (${activation})`, async ({page}) => {
    const message = await loadFormattingMessage(page);
    await message.evaluate((element) => element.scrollIntoView({block: "start"}));
    const body = message.locator(".message-content");
    const toggle = message.getByRole("button", {name: "Show more"});
    await expect(toggle).toHaveAttribute("aria-expanded", "false");
    await expect(toggle).toHaveAttribute("aria-controls", (await body.getAttribute("id"))!);
    // The folded body is clamped but its whole text is still in the document.
    const folded = (await body.boundingBox())!.height;
    expect(await body.evaluate((element) => element.textContent)).toContain("Please reply with ACCEPT or CHANGES.");
    // The control sits below the folded text: bring it into view first, as
    // a reader would, then measure.
    await toggle.scrollIntoViewIfNeeded();
    const headerTop = (await message.locator("header").boundingBox())!.y;
    if (activation === "pointer") await toggle.click();
    else { await toggle.focus(); await page.keyboard.press("Enter"); }
    const expanded = message.getByRole("button", {name: "Show less"});
    await expect(expanded).toHaveAttribute("aria-expanded", "true");
    // The text continues where the reader was: nothing scrolls, and focus
    // moves to the message, which is in view.
    await expect(message.locator("article")).toBeFocused();
    expect((await body.boundingBox())!.height).toBeGreaterThan(folded * 1.5);
    expect(Math.abs((await message.locator("header").boundingBox())!.y - headerTop)).toBeLessThan(2);
    if (activation === "pointer") await expanded.click();
    else { await expanded.focus(); await page.keyboard.press("Enter"); }
    const collapsed = message.getByRole("button", {name: "Show more"});
    await expect(collapsed).toBeFocused();
    await expectInPane(page, collapsed);
  });
}

test("tabbing to a link below the fold expands the message and shows the link", async ({page, request}) => {
  const text = Array.from({length: 35}, (_, i) => `Paragraph ${i + 1}.`).join("\n\n") + "\n\n[link at end](https://example.com)";
  const {inbox} = demoRoom();
  await expect(await request.post(`${mock}/test/mailbox`, {data: {
    history: [],
    inbox: {...inbox, messages: [], unseen_total: 0, unseen_urgent: 0},
  }})).toBeOK();
  await request.post(`${mock}/test/append-message`, {data: {id: "msg_folded_link", accepted_sequence: 81, sender_member_id: "mem_codex", channel_id: "chn_global",
    recipient_member_ids: ["human_self"], content: {format: "text/markdown", text}, priority: "normal", reply_to_message_id: null,
    created_at: "2026-10-12T10:40:00Z", read_state: [replyReceipt("human_self")]}});
  await loadDemo(page);
  const message = row(page, "msg_folded_link");
  await message.evaluate((element) => element.scrollIntoView({block: "start"}));
  await expect(message.locator(".message-content")).toHaveAttribute("data-folded", "true");
  await (await actionControl(page, message, "Copy text")).focus();
  await page.keyboard.press("Tab");
  const link = message.getByRole("link", {name: /link at end/});
  await expect(link).toBeFocused();
  await expect(message.locator(".message-content")).toHaveAttribute("data-folded", "false");
  await expect(message.getByRole("button", {name: "Show less"})).toHaveAttribute("aria-expanded", "true");
  await expect.poll(async () => {
    const pane = (await page.locator("#message-scroller").boundingBox())!;
    const box = (await link.boundingBox())!;
    return box.y >= pane.y - 1 && box.y + box.height <= pane.y + pane.height + 1;
  }).toBe(true);
});

test("markdown is rendered for markdown messages", async ({page}) => {
  const message = await loadFormattingMessage(page);
  await expect(message.locator(".markdown strong").first()).toHaveText("Plan v2 ready for review.");
  await expect(message.locator(".markdown li code").first()).toHaveText("code_1()");
  await expect(message.locator(".markdown pre code")).toContainText("func example() error {");
});

test("message actions are direct, ordered controls and Copy message copies the full text", async ({page, context}, testInfo) => {
  test.skip(testInfo.project.name !== "desktop", "clipboard permission is granted on the desktop project");
  await context.grantPermissions(["clipboard-read", "clipboard-write"]);
  const message = await loadFormattingMessage(page);
  await message.evaluate((element) => element.scrollIntoView({block: "start"}));
  const labels = await message.locator(".actions-anchor > button").evaluateAll((buttons) => buttons.map((button) => button.getAttribute("aria-label")));
  expect(labels).toEqual(["Add reaction", "Bookmark", "Reply", "Reply all", "Copy message"]);
  await expect(message.getByRole("button", {name: "Message actions"})).toHaveCount(0);
  await message.getByRole("button", {name: "Copy message"}).click();
  await expect(message.locator(".actions-anchor").getByRole("status").filter({hasText: "Message copied."})).toHaveText("Message copied.");
  const copied = await page.evaluate(() => navigator.clipboard.readText());
  expect(copied.endsWith("Please reply with ACCEPT or CHANGES.")).toBe(true);
  await message.getByRole("button", {name: "Reply", exact: true}).click();
  await expect(page.locator("#composer-text")).toBeFocused();
});

test("message code snippets expose an enabled Copy and keyboard-scrollable code group", async ({page}) => {
  await loadDemo(page);
  const snippets = page.locator("#message-scroller .code-snippet");
  for (const snippet of await snippets.all()) {
    const copy = snippet.getByRole("button", {name: "Copy code", exact: true});
    await expect(copy).toHaveCount(1); await expect(copy).toBeEnabled();
    expect(await copy.evaluate(element => element.tabIndex)).toBe(0);
    const code = snippet.getByRole("group", {name: "Code block", exact: true});
    await expect(code).toHaveCount(1); await expect(code).toHaveAttribute("tabindex", "0");
    expect(await code.evaluate(element => element.tagName)).toBe("PRE");
  }
});

test("only urgent messages carry an urgent badge", async ({page}) => {
  await loadDemo(page);
  await expect(row(page, "msg_068").getByText("Urgent", {exact: true})).toBeVisible();
  await expect(page.locator("#message-scroller").getByText("Normal", {exact: true})).toHaveCount(0);
});

test("Ctrl+Enter sends; plain Enter and IME composition do not", async ({page, request}) => {
  await loadDemo(page);
  const text = page.locator("#composer-text");
  await text.fill("Line one");
  await text.press("Enter");
  await text.pressSequentially("Line two");
  await expectComposerText(text, "Line one\nLine two");
  await text.evaluate((element) => element.dispatchEvent(new KeyboardEvent("keydown", {key: "Enter", ctrlKey: true, isComposing: true, bubbles: true})));
  await page.waitForTimeout(200);
  expect(await (await request.get(`${mock}/test/last-message`)).json()).toBeNull();
  await text.press("Control+Enter");
  await expect.poll(async () => (await (await request.get(`${mock}/test/last-message`)).json())?.content?.text).toBe("Line one\nLine two");
});

for (const key of ["Control+Enter", "Send button"] as const) {
  test(`after sending with the keyboard (${key}) focus is back in the text box`, async ({page, request}) => {
    await loadDemo(page);
    const text = page.locator("#composer-text");
    await text.fill("Focus stays in the composer");
    if (key === "Control+Enter") await text.press("Control+Enter");
    else { await page.getByRole("button", {name: "Send message"}).focus(); await page.keyboard.press("Enter"); }
    await expect.poll(async () => (await (await request.get(`${mock}/test/last-message`)).json())?.content?.text).toBe("Focus stays in the composer");
    await expectComposerText(text, "");
    await expect(text).toBeFocused();
  });
}

test("on touch screens the message actions are one 44 px overflow button whose sheet lists them with icons leading", async ({page}, testInfo) => {
  test.skip(testInfo.project.name !== "phone", "touch project only");
  await loadDemo(page);
  const message = row(page, "msg_079");
  await expect(message.locator(".actions-anchor > button")).toHaveCount(1);
  const trigger = message.getByRole("button", {name: "Message actions", exact: true});
  const box = (await trigger.boundingBox())!;
  expect(box.width).toBeGreaterThanOrEqual(44); expect(box.height).toBeGreaterThanOrEqual(44);
  await trigger.click();
  const sheet = page.getByRole("dialog", {name: "Message actions", exact: true});
  await expect(sheet).toBeVisible();
  const items = sheet.getByRole("button");
  await expect(items).toHaveText(["Reply", "Reply all", "Add reaction", "Bookmark", "Copy text"]);
  // Each item leads with its icon, and there is no "Who has seen it" item.
  for (const item of await items.all()) expect(await item.evaluate((element) => element.firstElementChild?.tagName.toLowerCase())).toBe("svg");
  await expect(sheet.getByText(/seen it/i)).toHaveCount(0);
  await page.keyboard.press("Escape");
  await expect(sheet).toHaveCount(0);
  await expect(trigger).toBeFocused();
});

for (const colorScheme of ["light", "dark"] as const) {
test(`expanded messages and direct actions have no axe violations in the ${colorScheme} theme`, async ({page}) => {
    await page.emulateMedia({colorScheme});
    const message = await loadFormattingMessage(page);
    await message.evaluate((element) => element.scrollIntoView({block: "start"}));
    await message.getByRole("button", {name: "Show more"}).click();
    await (await actionControl(page, message, "Copy text")).focus();
    const results = await new AxeBuilder({page}).options({resultTypes: ["violations"]}).withTags(["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa"]).analyze();
    expect(results.violations).toEqual([]);
  });
}
