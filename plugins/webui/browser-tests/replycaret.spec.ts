import {openPaired, expectPageConnected} from "./auth-helpers";
import {expect, test, type Page} from "./csp-test";
import {messageAction} from "./message-actions";

// REPLYCARET (AT-329): RC-1 Cancel reply restores addressing only where it was
// set (A-1 to A-3); RC-2 the caret's line stays inside the text box (A-4).
const mock = `http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}`;
const target = "msg_077";
const input = (page: Page) => page.getByRole("textbox", {name: "Message", exact: true});
const chips = (page: Page) => page.locator(".recipient-chips");
const cancel = (page: Page) => page.getByRole("button", {name: "Cancel reply", exact: true});
const lastMessage = async (request: import("@playwright/test").APIRequestContext) => (await (await request.get(`${mock}/test/last-message`)).json());
async function channel(page: Page, name: string) {
  if (page.viewportSize()!.width < 600) await page.getByRole("button", {name: "Channels", exact: true}).click();
  await page.locator(".channel-button").filter({hasText: `# ${name}`}).click();
  await expect(page.locator("#messages-heading")).toHaveText(`# ${name}`);
  if (page.viewportSize()!.width < 600) {
    await expect.poll(() => page.locator("#channel-panel").evaluate(element => element.getBoundingClientRect().right)).toBeLessThanOrEqual(0);
  }
}
async function pressReply(page: Page) {
  await messageAction(page, page.locator(`[data-message-id="${target}"]`), "Reply");
  await expect(input(page)).toBeFocused();
  await expect(page.locator(".composer-reply")).toBeVisible();
}
/** The ids the room admits when a message in `chn` is addressed to Everyone: its people plus the channel's agents (none in the demo's # webui). */
/** The Everyone audience of # webui as the page builds it: the channel's members without the sender (the caller), as in every channel. */
async function webuiAudience(request: import("@playwright/test").APIRequestContext) {
  const snapshot = await (await request.get(`${mock}/test/snapshot`)).json();
  const cohort = new Set<string>(snapshot.cohorts.find((c: {channel_id: string}) => c.channel_id === "chn_webui")?.member_ids ?? []);
  return snapshot.members.filter((m: {kind: string; status?: string; id: string}) => m.id !== snapshot.caller.member_id && (m.kind !== "agent" || cohort.has(m.id))).map((m: {id: string}) => m.id) as string[];
}

test.beforeEach(async ({page, request}) => {
  await request.post(`${mock}/test/reset`);
  await request.post(`${mock}/test/seed-demo`);
  await openPaired(page);
  await expectPageConnected(page);
});
test.afterAll(async ({request}) => { await request.post(`${mock}/test/reset`); });

test("A-1 (RC-1, AT-412): a reply stays with its own channel; another channel starts with its default recipients and no reply", async ({page, request}) => {
  await pressReply(page);
  await channel(page, "webui");
  await expect(page.locator(".composer-reply")).toHaveCount(0);
  // AT-358 RO-1: #webui has only Reviewer besides the caller.
  await expect(chips(page).locator("li > span")).toHaveText(["Reviewer"]);
  await expect(chips(page)).not.toContainText("Codex");
  await expect(page.locator(".draft-retarget")).toHaveCount(0);
  await input(page).fill("Sent from the other channel");
  await expect(page.getByRole("button", {name: "Send message", exact: true})).toBeEnabled();
  await page.getByRole("button", {name: "Send message", exact: true}).click();
  await expect.poll(async () => (await lastMessage(request))?.content?.text).toBe("Sent from the other channel");
  const sent = await lastMessage(request);
  expect(sent.channel_id).toBe("chn_webui");
  expect(sent.reply_to_message_id).toBeNull();
  expect([...sent.recipient_member_ids].sort()).toEqual((await webuiAudience(request)).sort());
  expect(sent.recipient_member_ids).not.toContain("mem_codex");
  await channel(page, "global");
  await expect(page.locator(".composer-reply")).toBeVisible();
});

test("A-2 (RC-1, AT-412): typed text and the reply return with their channel; Cancel reply there keeps the text", async ({page}) => {
  const beforeReply = await chips(page).innerText();
  await pressReply(page);
  await input(page).fill("Text typed before switching");
  const replying = await chips(page).innerText();
  await channel(page, "webui");
  await expect(input(page)).toHaveValue("");
  await expect(page.locator(".draft-retarget")).toHaveCount(0);
  await channel(page, "global");
  await expect(input(page)).toHaveValue("Text typed before switching");
  await expect(page.locator(".composer-reply")).toBeVisible();
  await expect(chips(page)).toHaveText(replying);
  await cancel(page).click();
  await expect(page.locator(".composer-reply")).toHaveCount(0);
  await expect(input(page)).toHaveValue("Text typed before switching");
  await expect(chips(page)).toHaveText(beforeReply);
  await expect(page.getByRole("button", {name: "Send message", exact: true})).toBeEnabled();
});

test("A-3 (RC-1): Reply and Cancel reply in the same channel restore the recipients from before Reply", async ({page}) => {
  const before = await chips(page).innerText();
  await pressReply(page);
  await expect(chips(page)).not.toHaveText(before);
  await cancel(page).click();
  await expect(page.locator(".composer-reply")).toHaveCount(0);
  await expect(input(page)).toBeFocused();
  await expect(chips(page)).toHaveText(before);
  await expect(page.getByRole("button", {name: "Remove Everyone in # global", exact: true})).toBeVisible();
});

/** Where the caret's line sits relative to the text box's client rectangle (padding box), measured from selectionStart with a mirror of the box. */
async function caretLine(page: Page) {
  return input(page).evaluate((box) => {
    const area = box as HTMLTextAreaElement;
    const style = getComputedStyle(area);
    const mirror = document.createElement("div");
    for (const name of ["boxSizing", "fontFamily", "fontSize", "fontWeight", "fontStyle", "letterSpacing", "lineHeight", "textTransform", "wordSpacing", "textIndent", "whiteSpace", "overflowWrap", "wordBreak", "tabSize", "paddingTop", "paddingRight", "paddingBottom", "paddingLeft"] as const) mirror.style[name] = style[name];
    mirror.style.position = "absolute"; mirror.style.visibility = "hidden"; mirror.style.top = "0"; mirror.style.left = "-9999px";
    mirror.style.width = `${area.clientWidth}px`; mirror.style.whiteSpace = "pre-wrap"; mirror.style.overflowWrap = "break-word";
    mirror.append(document.createTextNode(area.value.slice(0, area.selectionStart)));
    const marker = document.createElement("span"); marker.textContent = "​"; mirror.append(marker);
    document.body.append(mirror);
    const lineHeight = parseFloat(style.lineHeight) || marker.getBoundingClientRect().height;
    // Line boxes stack exactly, so the line's bottom is the mirror's content bottom (the marker's own rectangle is the font's content area, half the leading off).
    const bottom = mirror.scrollHeight - (parseFloat(style.paddingBottom) || 0) - area.scrollTop, top = bottom - lineHeight;
    mirror.remove();
    return {top, bottom, padTop: parseFloat(style.paddingTop) || 0, padBottom: parseFloat(style.paddingBottom) || 0, client: area.clientHeight, scrollable: area.scrollHeight > area.clientHeight + 1, maxed: area.getBoundingClientRect().height};
  });
}
async function expectCaretInside(page: Page, step: string) {
  const line = await caretLine(page);
  // The mirror's top counts the top padding, so the line with its padding above fits when top - padTop >= 0; below, bottom + padBottom <= client.
  expect(line.top - line.padTop, `${step}: caret line and its top padding ${JSON.stringify(line)}`).toBeGreaterThanOrEqual(-1);
  expect(line.bottom + line.padBottom, `${step}: caret line and its bottom padding ${JSON.stringify(line)}`).toBeLessThanOrEqual(line.client + 1);
}

test("A-4 (RC-2): the caret's line stays inside the text box after typing, Enter, arrows and a paste", async ({page}) => {
  const area = input(page);
  await area.click();
  for (let i = 1; i <= 25; i++) await page.keyboard.type(`Line ${i}\n`);
  await page.keyboard.type("Line 26");
  expect((await caretLine(page)).scrollable, "the box has reached its maximum height and scrolls").toBe(true);
  await expectCaretInside(page, "typing until the box scrolls");
  for (let i = 27; i <= 36; i++) {
    await page.keyboard.press("Enter");
    await expectCaretInside(page, `Enter before line ${i}`);
    await page.keyboard.type(`Line ${i}`);
    await expectCaretInside(page, `typing line ${i}`);
  }
  for (let i = 0; i < 35; i++) { await page.keyboard.press("ArrowUp"); await expectCaretInside(page, `ArrowUp ${i + 1}`); }
  await page.keyboard.press("ArrowUp");
  await expect.poll(() => area.evaluate(e => (e as HTMLTextAreaElement).selectionStart)).toBe(0);
  for (let i = 0; i < 35; i++) { await page.keyboard.press("ArrowDown"); await expectCaretInside(page, `ArrowDown ${i + 1}`); }
  await page.keyboard.press("Control+End");
  await expectCaretInside(page, "End of the text");
  for (let i = 0; i < 18; i++) await page.keyboard.press("ArrowUp");
  await expectCaretInside(page, "middle of the text");
  await page.keyboard.insertText(Array.from({length: 30}, (_, i) => `Pasted ${i + 1}`).join("\n"));
  await expect(area).toHaveValue(/Pasted 30/);
  await expectCaretInside(page, "after pasting 30 lines in the middle");
});
