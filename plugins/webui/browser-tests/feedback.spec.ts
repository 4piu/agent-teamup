import {setChoiceByHit} from "./choice-hit";
import {compactPhone, openPhoneSearch} from "./phone-controls";
import {openSettings as openRoomSettings} from "./phone-controls";
import {readMessageEnd} from "./seen-helpers";
import {openPaired} from "./auth-helpers";
import AxeBuilder from "@axe-core/playwright";
import {expect, test, type Page} from "./csp-test";
import {receiptList, receiptsTrigger} from "./message-actions";
import {dismissedReceiptMember, p5Receipt, unseenDemoMessage} from "./p5-receipt-fixture";
import {attachmentRowAction} from "./attachment-row-actions";
import {reachMessage} from "./conversation-window";

const mock = `http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}`;
const composer = (page: Page) => page.getByRole("textbox", {name: "Message", exact: true});
const search = (page: Page) => page.getByRole("combobox", {name: "Search messages", exact: true});
async function settings(page: Page) {
  await openRoomSettings(page);
  return page.getByRole("dialog", {name: "Settings", exact: true});
}
test.beforeEach(async ({page, request}) => {
  await request.post(`${mock}/test/reset`);
  await request.post(`${mock}/test/seed-demo`);
  await openPaired(page);
  await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
});

test("the attachment button sits below-left of the input with no idle helper row", async ({page}) => {
  const button = page.getByRole("button", {name: "Attach files", exact: true});
  const input = (await composer(page).boundingBox())!;
  const attach = (await button.boundingBox())!;
  if (compactPhone(page)) {
    const box=(await page.locator(".composer-box").boundingBox())!;
    expect(attach.x).toBeLessThan(input.x); expect(attach.y+attach.height/2).toBeGreaterThanOrEqual(box.y);
    expect(attach.y+attach.height/2).toBeLessThanOrEqual(box.y+box.height);
  } else { expect(attach.y).toBeGreaterThanOrEqual(input.y+input.height); expect(attach.x).toBeLessThanOrEqual(input.x+2); }
  await expect(page.locator(".draft-attachments")).toHaveCount(0);
  await expect(page.getByText(/Paste screenshots or drop files here/)).toHaveCount(0);
});

test("your profile is at the sidebar bottom, not in the roster", async ({page}) => {
  await expect(page.locator(".self-profile")).toContainText("Owner");
  await expect(page.locator("#roster-panel .person").filter({hasText: "Owner"})).toHaveCount(0);
  if (test.info().project.name === "phone") await page.getByRole("button", {name: "Channels", exact: true}).click();
  const profile = (await page.locator(".self-profile").boundingBox())!;
  const sidebar = (await page.locator("#channel-panel").boundingBox())!;
  expect(sidebar.y + sidebar.height - (profile.y + profile.height)).toBeLessThan(20);
  if (test.info().project.name === "phone") {
    const channel = page.locator(".channel-button").filter({hasText: "# global"});
    await expect.poll(() => channel.evaluate((element) => { const box = element.getBoundingClientRect(); return element.contains(document.elementFromPoint(box.x + box.width / 2, box.y + box.height / 2)); })).toBe(true);
  }
});

test("send-key choice persists and the other Enter combination inserts a line", async ({page, request}) => {
  const panel = await settings(page);
  await setChoiceByHit(panel.getByRole("radio", {name: "Enter", exact: true}));
  await panel.getByRole("button", {name: "Close", exact: true}).click();
  await page.reload();
  await composer(page).fill("beforeafter");
  await composer(page).press("Home");
  await composer(page).press("ArrowRight");
  await composer(page).press("Control+Enter");
  await expect(composer(page)).toHaveValue("b\neforeafter");
  await composer(page).press("Shift+Enter");
  await expect(composer(page)).toHaveValue("b\n\neforeafter");
  expect((await (await request.get(`${mock}/test/message-attempts`)).json()).admissions).toBe(0);
  await expect(page.getByRole("button", {name: "Send message", exact: true})).toBeEnabled();
  await composer(page).press("Enter");
  await expect(composer(page)).toHaveValue("");
  expect((await (await request.get(`${mock}/test/message-attempts`)).json()).admissions).toBe(1);
});

test("IME Enter never sends with either preference", async ({page, request}) => {
  for (const choice of ["Enter", "Ctrl+Enter / ⌘+Enter"]) {
    const panel = await settings(page);
    await setChoiceByHit(panel.getByRole("radio", {name: choice, exact: true}));
    await panel.getByRole("button", {name: "Close", exact: true}).click();
    await composer(page).fill("composing");
    await composer(page).dispatchEvent("keydown", {key: "Enter", code: "Enter", ctrlKey: true, isComposing: true});
    await composer(page).dispatchEvent("keydown", {key: "Enter", code: "Enter", isComposing: true});
    await expect(composer(page)).toHaveValue("composing");
  }
  expect((await (await request.get(`${mock}/test/message-attempts`)).json()).admissions).toBe(0);
});

test("hide-own receipts preserves other readers, Removed warnings and presentation Seen", async ({page, request}) => {
  const at = "2026-10-13T22:00:00Z";
  // P5 R-22/R-28/R-35: presenting an unseen receipt writes Seen.
  await unseenDemoMessage(request);
  await request.post(`${mock}/test/append-message`, {data: {id: "msg_own_receipts", accepted_sequence: 82, sender_member_id: "mem_codex",
    channel_id: "chn_global", recipient_member_ids: ["human_self", "mem_claude"], content: {format: "text/plain", text: "Receipt filtering"},
    priority: "normal", created_at: at, read_state: [p5Receipt("human_self", at), p5Receipt("mem_claude", at)]}});
  await readMessageEnd(page, page.locator('#message-scroller li[data-message-id="msg_079"]'));
  const row = await reachMessage(page, "msg_own_receipts");
  // A fresh profile defaults to hiding this browser's own receipt.
  await expect(receiptsTrigger(row)).toHaveAttribute("aria-label", "Seen by Claude 98d7fe32; show who");
  const others = await receiptList(page, row);
  await expect(others.locator("li")).toHaveCount(1);
  await expect(others.locator("li").filter({hasText: "Owner"})).toHaveCount(0);
  await page.keyboard.press("Escape");
  const panel = await settings(page);
  await expect(panel.getByRole("checkbox", {name: "Hide my receipts", exact: true})).toBeChecked();
  await setChoiceByHit(panel.getByRole("checkbox", {name: "Hide my receipts", exact: true}), false);
  await panel.getByRole("button", {name: "Close", exact: true}).click();
  // A stored false remains false across reloads, so this browser's receipt is shown.
  await page.reload();
  const reloadedRow = await reachMessage(page, "msg_own_receipts");
  await expect(receiptsTrigger(reloadedRow)).toHaveAttribute("aria-label", "Seen by 2; show who");
  const everyone = await receiptList(page, reloadedRow);
  await expect(everyone.locator("li")).toHaveCount(2);
  await expect(everyone.locator("li").filter({hasText: "Owner"})).toHaveCount(1);
  await page.keyboard.press("Escape");
  await expect.poll(async () => (await (await request.get(`${mock}/test/mailbox-calls`)).json())
    .some((call: {path: string; ids?: string[]}) => call.path.endsWith("/inbox:seen") && call.ids?.includes("msg_079"))).toBe(true);
  await dismissedReceiptMember(page, request, "human_self");
  await request.post(`${mock}/test/update-read-state`, {data: {id: "msg_own_receipts", read_state: [
    p5Receipt("human_self", at), p5Receipt("mem_claude", at)]}});
  await expect(reloadedRow.locator(".read-closed")).toHaveText("⚠ Owner: Removed");
});



test("the image overlay owns page touch, fills the screen, zooms and pans, resets, and returns focus", async ({page}, info) => {
  const buffer = await page.screenshot();
  await page.getByLabel("Choose attachments", {exact: true}).setInputFiles({name: "screen.png", mimeType: "image/png", buffer});
  await page.getByRole("button", {name: "Send message", exact: true}).click();
  const image = page.locator('[data-message-id="msg_upload_1"]').getByRole("button", {name: "screen.png", exact: true});
  await image.click();
  const viewer = page.getByRole("dialog", {name: "screen.png", exact: true});
  const rectangle = (await viewer.boundingBox())!;
  expect(rectangle.width).toBe(page.viewportSize()!.width);
  expect(rectangle.height).toBe(page.viewportSize()!.height);
  // ST-10: the overlay behind the full-screen viewer blurs the busy room.
  await expect(page.locator('[data-slot="dialog-overlay"]').last()).toHaveCSS("backdrop-filter", "blur(8px)");
  await viewer.getByRole("button", {name: "Zoom in", exact: true}).click();
  await expect(viewer.getByLabel("Image zoom", {exact: true})).toHaveText("125%");
  const canvas = viewer.getByRole("group", {name: /^Image view:/});
  await expect(viewer).toHaveCSS("touch-action", "none");
  await expect(canvas).toHaveCSS("touch-action", "none");
  await canvas.focus();
  await page.keyboard.press("ArrowRight");
  await expect(viewer.locator("img")).toHaveAttribute("style", /translate\(40px, 0px\)/);
  const box = (await canvas.boundingBox())!;
  await page.mouse.move(box.x + box.width / 2, box.y + box.height / 2);
  await page.mouse.down(); await page.mouse.move(box.x + box.width / 2 + 30, box.y + box.height / 2 + 20); await page.mouse.up();
  await expect(viewer.locator("img")).toHaveAttribute("style", /translate\(70px, 20px\)/);
  await viewer.getByRole("button", {name: "Fit to screen", exact: true}).click();
  await expect(viewer.locator("img")).toHaveAttribute("style", /translate\(0px, 0px\) scale\(1\)/);
  await expect(viewer.getByRole("link", {name: "Download screen.png", exact: true})).toHaveAttribute("download", "screen.png");
  expect((await new AxeBuilder({page}).options({resultTypes: ["violations"]}).withTags(["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa"]).analyze()).violations).toEqual([]);

  await page.keyboard.press("Escape");
  await expect(viewer).toHaveCount(0);
  await expect(image).toBeFocused();
});

test("banner search is global by default, opens a dropdown and dismisses outside without losing the draft", async ({page}, info) => {
  await composer(page).fill("keep this draft");
  const header = (await page.locator(".topbar").boundingBox())!;
  await openPhoneSearch(page);
  const box = (await search(page).boundingBox())!;
  expect(box.y).toBeGreaterThanOrEqual(header.y);
  expect(box.y + box.height).toBeLessThanOrEqual(header.y + header.height);
  if (info.project.name === "desktop") expect(Math.abs(box.x + box.width / 2 - (header.x + header.width / 2))).toBeLessThan(2);
  await openPhoneSearch(page);
  await search(page).fill("Status");
  await search(page).press("Enter");
  const dropdown = page.getByRole("dialog", {name: "Search messages", exact: true});
  await expect(dropdown).toBeVisible();
  await expect(dropdown.locator('.search-results[data-stale="false"]')).toHaveCount(1);
  await expect(dropdown.getByRole("radio", {name: "All channels", exact: true})).toBeChecked();
  expect(await dropdown.evaluate((element) => element.scrollHeight > element.clientHeight)).toBe(true);
  if (compactPhone(page)) await page.getByRole("button",{name:"Close search",exact:true}).click(); else await composer(page).click();
  await expect(dropdown).toHaveCount(0);
  await expect(composer(page)).toHaveValue("keep this draft");
  await openPhoneSearch(page);
  await search(page).click();
  await expect(dropdown).toBeVisible();
  await search(page).press("Escape");
  await expect(dropdown).toHaveCount(0);
  await expect(compactPhone(page) ? page.getByRole("button",{name:"Search",exact:true}) : search(page)).toBeFocused();
});

for (const colorScheme of ["light", "dark"] as const) test(`new controls fit and are accessible in ${colorScheme}`, async ({page}, info) => {
  await page.emulateMedia({colorScheme});
  await openPhoneSearch(page);
  await search(page).fill("Status");
  await search(page).press("Enter");
  await expect(page.getByRole("dialog", {name: "Search messages", exact: true})).toBeVisible();
  expect(await page.evaluate(() => document.documentElement.scrollWidth - innerWidth)).toBeLessThanOrEqual(1);
  expect((await new AxeBuilder({page}).options({resultTypes: ["violations"]}).withTags(["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa"]).analyze()).violations).toEqual([]);

});

test("task walkthrough captures default, empty, long file rows and an oversize error", async ({page, request}, info) => {
  await page.screenshot({path: info.outputPath("walkthrough-default.png")});
  await openPhoneSearch(page);
  await search(page).fill("no such message exists"); await search(page).press("Enter");
  await expect(page.getByText("No messages match.", {exact: true})).toBeVisible();
  await page.screenshot({path: info.outputPath("walkthrough-empty.png")}); await search(page).press("Escape");
  const longName = "production-server-very-long-diagnostic-log-".repeat(3) + ".log";
  const entries = Array.from({length: 12}, (_, index) => ({id: `att_walk_${index}`, file_name: index === 0 ? longName : `server-${index}.log`, media_type: "text/plain", size_bytes: 1000 + index,
    sha256: "a".repeat(64), removed: false, message_id: "msg_077", channel_id: "chn_global", sender_member_id: "mem_codex", created_at: "2026-10-13T20:00:00Z", accepted_sequence: 300 + index, base64: "bG9n"}));
  await request.post(`${mock}/test/attachments`, {data: {entries}});
  const panel = await settings(page); await panel.getByRole("tab", {name: "Attachments", exact: true}).click();
  await expect(panel.locator(".attachment-item")).toHaveCount(12);
  const item = panel.locator(".attachment-item").filter({hasText: longName});
  expect(await item.evaluate((element) => element.scrollWidth <= element.clientWidth + 1)).toBe(true);
  await expect(await attachmentRowAction(item, longName, "Download")).toBeVisible();
  await expect(item.locator("time")).toHaveCount(1);
  expect(await item.locator(".attachment-details").evaluate((element) => getComputedStyle(element).display)).toBe("flex");
  await page.screenshot({path: info.outputPath("walkthrough-files.png")});
  await item.scrollIntoViewIfNeeded(); await page.screenshot({path: info.outputPath("walkthrough-files-long.png")});
  await panel.getByRole("button", {name: "Close", exact: true}).click();
  await request.post(`${mock}/test/attachments`, {data: {limits: {max_message_bytes: 16384, max_attachment_bytes: 4, max_message_attachments: 10}}});
  await page.reload(); await expect(page.getByRole("button", {name: "Attach files", exact: true})).toBeVisible();
  await expect(page.getByRole("button", {name: "Attach files", exact: true})).toHaveAttribute("data-tooltip", /4 B each/);
  await page.getByLabel("Choose attachments").setInputFiles({name: "too-large.log", mimeType: "text/plain", buffer: Buffer.from("12345")});
  await expect(page.getByRole("alert").filter({hasText: "too-large.log is over the 4 B limit."})).toBeVisible();
  await page.screenshot({path: info.outputPath("walkthrough-error.png")});
});

test("review fixes keep search, phone banner, settings and profile compact", async ({page, request}, info) => {
  if (info.project.name === "phone") {
    // IBF M-011 / P7 R-8 (5cc6c88): the title-overflow arm needs a configured name.
    const response = await request.post(`${mock}/test/project-config`, {data: {
      display_name: "Teamup"
    }});
    expect(response.ok()).toBe(true);
    await page.reload();
    await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
  }
  await openPhoneSearch(page);
  await search(page).fill("paragraph"); await search(page).press("Enter");
  const dropdown = page.getByRole("dialog", {name: "Search messages", exact: true});
  const excerpt = dropdown.locator(".search-excerpt").first(); await expect(excerpt).toBeVisible();
  await expect(excerpt).not.toContainText("**Plan");
  expect(await excerpt.locator("mark").allTextContents()).toEqual(expect.arrayContaining(["paragraph"]));
  expect((await excerpt.locator("mark").allTextContents()).every((text) => text === "paragraph")).toBe(true);
  expect(await excerpt.locator("mark").first().evaluate((element) => {
    const style = getComputedStyle(element);
    return {outline: style.outlineStyle, weight: style.fontWeight, ring: style.boxShadow, fill: style.backgroundColor};
  })).toMatchObject({outline:"none",weight:"600",ring:expect.not.stringMatching(/^none$/),fill:expect.not.stringMatching(/^rgba\(0, 0, 0, 0\)$/)});
  await expect(dropdown.getByRole("heading")).toHaveCount(0); await expect(dropdown.getByRole("button", {name: "Close search", exact: true})).toHaveCount(0);
  expect(await excerpt.evaluate((element) => element.clientHeight <= Number.parseFloat(getComputedStyle(element).lineHeight) * 3 + 1)).toBe(true);
  await page.screenshot({path: info.outputPath("walkthrough-search-long.png")}); await search(page).press("Escape");
  if (info.project.name === "phone") {
    const title = page.locator(".project-name h1");
    expect(await title.evaluate((element) => element.scrollWidth <= element.clientWidth)).toBe(true);
    await expect(page.getByRole("button", {name: "Message sound", exact: true})).not.toBeVisible();
    await expect(page.getByRole("button", {name: "More", exact: true})).toBeVisible();
    const row = page.locator(".message-row:not([data-continued=true])").last();
    const name = (await row.locator(".sender").boundingBox())!, actions = (await row.locator(".actions-anchor").boundingBox())!;
    expect(Math.abs(name.y + name.height / 2 - actions.y - actions.height / 2)).toBeLessThan(3);
    await page.getByRole("button", {name: "Channels", exact: true}).click();
  }
  const own = page.getByRole("button", {name: "Your status", exact: true}); await own.click();
  const choices = page.getByRole("dialog", {name: "Choose your status", exact: true});
  await expect(choices.getByRole("button")).toHaveText(["Available", "Busy", "Away"]);
  await expect(choices.getByRole("combobox", {name: "Away after idle", exact: true})).toBeVisible();
  const sidebar = (await page.locator("#channel-panel").boundingBox())!, menu = (await choices.boundingBox())!;
  expect(menu.x).toBeGreaterThanOrEqual(sidebar.x); expect(menu.x + menu.width).toBeLessThanOrEqual(sidebar.x + sidebar.width);
  await page.screenshot({path: info.outputPath("walkthrough-profile-menu.png")}); await page.keyboard.press("Escape");
  if (info.project.name === "phone") await page.getByRole("button", {name: "Close", exact: true}).click();
  const panel = await settings(page); await expect(panel.getByRole("tab", {name: "General", exact: true})).toHaveAttribute("aria-selected", "true");
  await setChoiceByHit(panel.getByRole("checkbox", {name: "Show receipts", exact: true}), false);
  await expect(panel.getByRole("checkbox", {name: "Hide my receipts", exact: true})).toBeDisabled();
  // R-8 / AT220-01: General has no room-name row; the Room tab owns it.
  await expect(panel.getByRole("group", {name: "Room name", exact: true})).toHaveCount(0);
  await expect(panel.locator(".project-name-value")).toHaveCount(0);
  await expect(panel.getByText("Change it with: teamup config set display_name <name>", {exact: true})).toHaveCount(0);
  await page.screenshot({path: info.outputPath("walkthrough-general-settings.png")});
  await panel.getByRole("tab", {name: "General", exact: true}).focus(); await page.keyboard.press("ArrowLeft");
  const diagnostics = panel.getByRole("tab", {name: "Diagnostics", exact: true});
  await expect(diagnostics).toBeFocused();
  await expect.poll(async () => { const box = (await diagnostics.boundingBox())!; return box.x + box.width; }).toBeLessThanOrEqual(page.viewportSize()!.width);
});
