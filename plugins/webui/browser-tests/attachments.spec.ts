import {expectComposerText} from "./composer-editor-helpers";
import {newestAttachments} from "./attachment-sort";
import {openSettings as openRoomSettings} from "./phone-controls";
import {replyReceipt} from "./receipt-fixture";
import {openPaired} from "./auth-helpers";
import AxeBuilder from "./axe";
import {expect, test, type Locator, type Page, type APIRequestContext} from "./csp-test";
import {openChannelDetails} from "./message-actions";
import {attachmentRowAction} from "./attachment-row-actions";

const mock = `http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}`;
const png = Buffer.from("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+j4R8AAAAASUVORK5CYII=", "base64");
const file = (name = "a.log", text = "log contents") => ({name, mimeType: "text/plain", buffer: Buffer.from(text)});
const picker = (page: Page) => page.getByLabel("Choose attachments", {exact: true});
async function load(page: Page) {
  await openPaired(page);
  await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
  await expect(page.getByRole("button", {name: "Attach files", exact: true})).toBeVisible();
}
async function settings(page: Page) {
  await openRoomSettings(page);
  const panel = page.getByRole("dialog", {name: "Settings", exact: true});
  await panel.getByRole("tab", {name: "Attachments", exact: true}).click();
  await expect(panel.getByRole("region", {name: "Room attachments"})).not.toHaveAttribute("aria-busy", "true");
  return panel;
}
async function send(page: Page) { await page.getByRole("button", {name: "Send message", exact: true}).click(); }
test.beforeEach(async ({request}) => { await request.post(`${mock}/test/reset`); await request.post(`${mock}/test/seed-demo`); });
test.afterAll(async ({request}) => { await request.post(`${mock}/test/reset`); });

test("picker sends an attachment-only message and text logs open in the viewer with download names", async ({page, request}) => {
  await load(page);
  await picker(page).setInputFiles(file("build.log"));
  await expect(page.locator(".attachment-chips")).toContainText("build.log");
  await send(page);
  const item = page.locator('[data-message-id="msg_upload_1"] .attachment-item');
  await expect(item).toContainText("build.log");
  await expect(page.locator(".attachment-chips")).toHaveCount(0);
  const opener = item.getByRole("button", {name: "build.log", exact: true});
  await opener.click();
  const log = page.getByRole("dialog", {name: "build.log", exact: true});
  await expect(log.locator("pre code")).toHaveText("log contents");
  await log.getByRole("button", {name: "Close", exact: true}).click();
  await expect(opener).toBeFocused();
  await expect(item.getByRole("link", {name: "Download build.log", exact: true})).toHaveAttribute("download", "build.log");
  const downloading = page.waitForEvent("download");
  await item.getByRole("link", {name: "Download build.log", exact: true}).click();
  expect((await downloading).suggestedFilename()).toBe("build.log");
  const attempts = await (await request.get(`${mock}/test/message-attempts`)).json();
  expect(attempts.admissions).toBe(1);
  expect(attempts.attempts[0].body.content.text).toBe("");
  expect(attempts.attempts[0].files[0]).toMatchObject({file_name: "build.log", size_bytes: 12});
});

test("paste creates a removable screenshot and opens the sent image only in a popup", async ({page}) => {
  await load(page);
  await page.getByRole("textbox", {name: "Message", exact: true}).evaluate((element, base64) => {
    const transfer = new DataTransfer();
    transfer.items.add(new File([Uint8Array.from(atob(base64), (value) => value.charCodeAt(0))], "image.png", {type: "image/png"}));
    element.dispatchEvent(new ClipboardEvent("paste", {clipboardData: transfer, bubbles: true, cancelable: true}));
  }, png.toString("base64"));
  await expect(page.locator(".attachment-chips")).toContainText("screenshot-");
  await expect(page.locator(".attachment-chips img")).toHaveCount(1);
  await send(page);
  const item = page.locator('[data-message-id="msg_upload_1"] .attachment-item');
  await expect(item.locator("img")).toHaveCount(0);
  await item.getByRole("button", {name: /^screenshot-/}).click();
  const dialog = page.getByRole("dialog", {name: /^screenshot-/});
  await expect(dialog.locator("img")).toBeVisible();
  await expect(dialog).toHaveCSS("touch-action", "none");
  await expect.poll(async () => dialog.locator("img").evaluate((image: HTMLImageElement) => image.naturalWidth)).toBeGreaterThan(0);
  await expect(dialog.getByRole("link", {name: /^Download screenshot-/})).toHaveAttribute("download", /screenshot-.*\.png/);
  await page.keyboard.press("Escape");
  await expect(dialog).toHaveCount(0);
  await expect(item.getByRole("button", {name: /^screenshot-/})).toBeFocused();
});

test("drop adds files, and draft removal leaves text and other files intact", async ({page}) => {
  await load(page);
  await page.getByRole("textbox", {name: "Message", exact: true}).fill("Keep this text");
  await page.locator(".composer").evaluate((element) => {
    const transfer = new DataTransfer();
    transfer.items.add(new File(["first"], "first.log", {type: "text/plain"}));
    transfer.items.add(new File(["second"], "second.log", {type: "text/plain"}));
    element.dispatchEvent(new DragEvent("drop", {dataTransfer: transfer, bubbles: true, cancelable: true}));
  });
  await page.getByRole("button", {name: "Remove draft attachment first.log", exact: true}).click();
  await expect(page.locator(".attachment-chips")).not.toContainText("first.log");
  await expect(page.locator(".attachment-chips")).toContainText("second.log");
  await expectComposerText(page.getByRole("textbox", {name: "Message", exact: true}), "Keep this text");
});

test("configured limits have brief errors and never silently truncate the file selection", async ({page, request}) => {
  await load(page);
  await request.post(`${mock}/test/attachments`, {data: {limits: {max_message_bytes: 16384, max_attachment_bytes: 3, max_message_attachments: 1}}});
  await page.reload();
  await picker(page).setInputFiles([file("first.log", "abcd"), file("second.log", "x")]);
  await expect(page.locator(".draft-attachments")).toContainText("first.log is over the 3 B limit.");
  await expect(page.locator(".draft-attachments")).toContainText("Choose at most 1 file.");
  await expect(page.locator(".attachment-chips li")).toHaveCount(2);
  await expect(page.getByRole("button", {name: "Send message", exact: true})).toBeDisabled();
  expect((await (await request.get(`${mock}/test/message-attempts`)).json()).admissions).toBe(0);
});

test("an uncertain multipart send replays the same files, order, message and key after lower limits", async ({page, request}) => {
  await load(page);
  await page.getByRole("textbox", {name: "Message", exact: true}).fill("One upload");
  await picker(page).setInputFiles([file("one.log", "abc"), file("two.log", "xyz")]);
  await request.post(`${mock}/test/lose-next-message-response`);
  await send(page);
  await expect(page.locator(".composer").getByRole("button", {name: "Retry", exact: true})).toBeVisible();
  await expect(picker(page)).toBeDisabled();
  await request.post(`${mock}/test/attachments`, {data: {limits: {max_message_bytes: 1, max_attachment_bytes: 1, max_message_attachments: 1}}});
  await page.locator(".composer").getByRole("button", {name: "Retry", exact: true}).click();
  await expectComposerText(page.getByRole("textbox", {name: "Message", exact: true}), "");
  const result = await (await request.get(`${mock}/test/message-attempts`)).json();
  expect(result.admissions).toBe(1);
  expect(result.attempts).toHaveLength(2);
  expect(result.attempts[1]).toEqual(result.attempts[0]);
});

test("a file over the old proxy JSON cap uploads with request progress", async ({page}) => {
  await load(page);
  await picker(page).setInputFiles({name: "large.bin", mimeType: "application/octet-stream", buffer: Buffer.alloc(9 * 1024 * 1024, 97)});
  let release!: () => void;
  const gate = new Promise<void>((resolve) => { release = resolve; });
  let intercepted = 0;
  await page.route(url => url.pathname.endsWith("/api/v1/messages"), async (route) => { if(route.request().method()!=="POST")return route.continue();intercepted++; const response = await route.fetch(); await gate; await route.fulfill({response}); });
  try {
    await send(page);
    await expect.poll(()=>intercepted).toBe(1);
    await expect(page.getByRole("progressbar", {name: "Upload progress"})).toBeVisible();
    release();
    await expect(page.locator('[data-message-id="msg_upload_1"] .attachment-item')).toContainText("9 MB");
  } finally { release(); }
});

test("an attachment-only draft stays with its own channel in this tab", async ({page}) => {
  await load(page);
  await picker(page).setInputFiles(file());
  await expect(page.locator(".attachment-chips")).toContainText("a.log");
  if (page.viewportSize()!.width < 600) await page.getByRole("button", {name: "Channels", exact: true}).click();
  await page.locator(".channel-button").filter({hasText: "# ops"}).click();
  await expect(page.locator("#messages-heading")).toHaveText("# ops");
  await expect(page.getByRole("button", {name: "Send message", exact: true})).toBeDisabled();
  await expect(page.locator(".attachment-chips")).toHaveCount(0);
  await expect(page.locator(".composer")).not.toContainText("started in");
  if (page.viewportSize()!.width < 600) await page.getByRole("button", {name: "Channels", exact: true}).click();
  await page.locator(".channel-button").filter({hasText: "# global"}).click();
  await expect(page.locator(".attachment-chips")).toContainText("a.log");
  await expect(page.getByRole("button", {name: "Send message", exact: true})).toBeEnabled();
});

const dash = "–";
const rowIDs = (list: Locator) => list.locator(".attachment-item").evaluateAll(items => items.map(item => item.getAttribute("data-attachment-id")));
const range = (list: Locator, first: number, last: number, total: number) => list.getByText(`${first}${dash}${last} of ${total}`, {exact: true});
async function expectRange(list: Locator, first: number, last: number, total: number) {
  const label = range(list, first, last, total);
  await expect(label).toHaveText(`${first}${dash}${last} of ${total}`);
  if (list.page().viewportSize()!.width <= 640) await expect(label).toBeHidden();
  else await expect(label).toBeVisible();
}
const next = (list: Locator) => list.getByRole("button", {name: "Next page", exact: true});
const previous = (list: Locator) => list.getByRole("button", {name: "Previous page", exact: true});
const ids = (from: number, to: number) => Array.from({length: to - from + 1}, (_, index) => `att_list_${String(from + index).padStart(3, "0")}`);

async function seedList(request: APIRequestContext, count = 55) {
  const entries = Array.from({length: count}, (_, index) => ({id: `att_list_${String(index).padStart(3, "0")}`, file_name: `log-${index}.log`, media_type: "text/plain",
    size_bytes: 1000 + count - index, sha256: "a".repeat(64), removed: false, message_id: index === count - 1 ? "msg_ops_files" : "msg_077",
    channel_id: index === count - 1 ? "chn_ops" : "chn_global", sender_member_id: "mem_codex", created_at: "2026-10-13T20:00:00Z", accepted_sequence: 100 + index,
    base64: Buffer.from("log").toString("base64")}));
  await request.post(`${mock}/test/attachments`, {data: {entries}});
  await request.post(`${mock}/test/append-message`, {data: {id: "msg_ops_files", accepted_sequence: 81, sender_member_id: "mem_codex", channel_id: "chn_ops",
    recipient_member_ids: ["human_self"], content: {format: "text/plain", text: "Files in operations"}, priority: "normal", reply_to_message_id: null,
    created_at: "2026-10-13T20:00:00Z", read_state: [replyReceipt("human_self")], attachments: [entries.at(-1)]}});
  return entries;
}

test("room file management pages, sorts, shows tracked totals, and jumps across channels", async ({page, request}) => {
  await seedList(request);
  await load(page);
  const panel = await settings(page);
  const list = panel.getByRole("region", {name: "Room attachments"});
  await expect(list.locator(".attachment-item")).toHaveCount(50);
  await expect(list.getByRole("heading", {name: "Attachments", exact: true})).toHaveCount(0);
  // the search/sort header stays flush with the scrolling body's edge.
  const body = panel.locator(".settings-body"), head = list.locator(".attachment-list-head");
  await body.evaluate(element => { element.scrollTop = 200; });
  await expect.poll(async () => Math.abs((await head.boundingBox())!.y - (await body.boundingBox())!.y)).toBeLessThanOrEqual(1);
  await expect(head).toHaveAttribute("data-stuck", "true");
  await body.evaluate(element => { element.scrollTop = 0; });
  await expect(list.locator(".attachment-item").first()).toContainText("log-0.log");
  await expect(list).toContainText("55 files");
  await expectRange(list, 1, 50, 55);
  await expect(list.locator(".scroll-more")).toHaveCount(0);
  await expect(previous(list)).toBeDisabled();
  const first = await rowIDs(list);
  await next(list).click();
  await expectRange(list, 51, 55, 55);
  expect(await rowIDs(list)).toEqual(ids(50, 54));
  await expect(next(list)).toBeDisabled();
  await previous(list).click();
  await expectRange(list, 1, 50, 55);
  expect(await rowIDs(list), "Previous returns the same rows").toEqual(first);
  await next(list).click();
  await expectRange(list, 51, 55, 55);
  // Changing the sort restarts at page 1.
  await newestAttachments(list);
  await expectRange(list, 1, 50, 55);
  await expect(list.locator(".attachment-item").first()).toContainText("log-54.log");
  await expect(list.locator(".attachment-item")).toHaveCount(50);
  const messageRow = list.locator('[data-attachment-id="att_list_054"]');
  const showMessage = await attachmentRowAction(messageRow, "log-54.log", "Go to message");
  // sticky header covers a row aligned at the scrollport's top.
  await showMessage.evaluate(element => element.scrollIntoView({block: "center"}));
  await showMessage.click();
  await expect(panel).toHaveCount(0);
  await expect(page.locator("#messages-heading")).toHaveText("# ops");
  await expect(page.locator('[data-message-id="msg_ops_files"] article')).toBeFocused();
});

test("channel management scopes rows and totals, and removal is confirmed without deleting its message", async ({page, request}) => {
  await seedList(request);
  await load(page);
  if (page.viewportSize()!.width < 600) await page.getByRole("button", {name: "Channels", exact: true}).click();
  await openChannelDetails(page, page.locator(".channels li[data-order-id]").filter({hasText: "# ops"}), "# ops");
  const panel = page.getByRole("dialog", {name: "# ops", exact: true});
  const list = panel.getByRole("region", {name: "Channel attachments"});
  await expect(list.locator(".attachment-item")).toHaveCount(1);
  await expect(list).toContainText("1 file");
  await expect(list.locator('[title="1001 bytes"]')).toBeVisible();
  await (await attachmentRowAction(list.locator('[data-attachment-id="att_list_054"]'), "log-54.log", "Delete")).click();
  const confirmation = page.getByRole("dialog", {name: "Remove log-54.log?", exact: true});
  await expect(confirmation).toContainText("cannot be recalled");
  await confirmation.getByRole("button", {name: "Remove permanently", exact: true}).click();
  await expect(list.locator(".attachment-item")).toHaveCount(0);
  await expect(list).toContainText("0 files");
  const message = await (await request.get(`${mock}/test/room/api/v1/messages/msg_ops_files`)).json();
  expect(message.content.text).toBe("Files in operations");
  expect(message.attachments[0].removed).toBe(true);
});

test("a missing image opens an honest unavailable state, not an inline broken image", async ({page}) => {
  await load(page);
  await picker(page).setInputFiles({name: "screen.png", mimeType: "image/png", buffer: png});
  await send(page);
  let intercepted = 0;
  await page.route(url => /\/api\/v1\/attachments\/[^/]+$/.test(url.pathname), route => {intercepted++;return route.fulfill({status:404,contentType:"application/json",body:JSON.stringify({error:{code:"attachment_file_missing"}})});});
  await page.locator('[data-message-id="msg_upload_1"] .attachment-item').getByRole("button", {name: "screen.png", exact: true}).click();
  await expect.poll(() => intercepted).toBe(1);
  await expect(page.getByRole("dialog", {name: "screen.png", exact: true})).toContainText("File unavailable.");
});

test("non-operators have no attachment management controls", async ({page, request}) => {
  const room = await (await request.get(`${mock}/test/snapshot`)).json();
  await request.post(`${mock}/test/snapshot`, {data: {...room, caller: {role: "agent", member_id: "mem_codex"}}});
  await load(page);
  await openRoomSettings(page);
  await expect(page.getByRole("tab", {name: "Attachments", exact: true})).toHaveCount(0);
  await expect(page.getByRole("button", {name: /^Remove attachment /})).toHaveCount(0);
});

test("live file refresh reads the open page again with the new file, without gaps or duplicates", async ({page, request}) => {
  const entries = await seedList(request, 105);
  await load(page);
  const panel = await settings(page);
  const list = panel.getByRole("region", {name: "Room attachments"});
  await expectRange(list, 1, 50, 105);
  expect(await rowIDs(list)).toEqual(ids(0, 49));
  const fresh = {...entries[0], id: "att_newest", file_name: "new.log", size_bytes: 9999};
  await request.post(`${mock}/test/attachments`, {data: {entries: [...entries, fresh]}});
  await request.post(`${mock}/test/append-message`, {data: {id: "msg_file_refresh", accepted_sequence: 82, sender_member_id: "mem_codex", channel_id: "chn_global",
    recipient_member_ids: ["human_self"], content: {format: "text/plain", text: "New file"}, priority: "normal", reply_to_message_id: null,
    created_at: "2026-10-13T20:00:00Z", read_state: [], attachments: [fresh]}});
  await expect(list.locator(".attachment-item").first()).toContainText("new.log");
  await expect(list).toContainText("106 files");
  await expectRange(list, 1, 50, 106);
  const pageOne = await rowIDs(list);
  expect(pageOne).toEqual([fresh.id, ...ids(0, 48)]);
  await next(list).click();
  await expectRange(list, 51, 100, 106);
  const pageTwo = await rowIDs(list);
  await next(list).click();
  await expectRange(list, 101, 106, 106);
  const all = [...pageOne, ...pageTwo, ...await rowIDs(list)];
  expect(all).toEqual([fresh.id, ...entries.map(entry => entry.id)]);
  expect(new Set(all).size).toBe(106);
  await expect(next(list)).toBeDisabled();
});

test("a stale file page cannot replace a different sort", async ({page, request}) => {
  await seedList(request);
  await load(page);
  const panel = await settings(page);
  const list = panel.getByRole("region", {name: "Room attachments"});
  let release!: () => void;
  const gate = new Promise<void>((resolve) => { release = resolve; });
  let captured!: () => void;
  const sent = new Promise<void>((resolve) => { captured = resolve; });
  await page.route(url => url.pathname.endsWith("/api/v1/attachments"), async (route) => {
    const url = new URL(route.request().url());
    if (url.searchParams.get("order") === "size" && url.searchParams.has("cursor")) { const response = await route.fetch(); captured(); await gate; await route.fulfill({response}); }
    else await route.continue();
  });
  try {
    await next(list).click();
    await sent;
    await newestAttachments(list);
    await expect(list.locator(".attachment-item").first()).toContainText("log-54.log");
    release();
    await expectRange(list, 1, 50, 55);
    await expect(list.locator(".attachment-item")).toHaveCount(50);
    await expect(list.locator(".attachment-item").first()).toContainText("log-54.log");
  } finally { release(); }
});

test("removing a file keeps paging coherent: the other rows stay and a page that empties steps back", async ({page, request}) => {
  const entries = await seedList(request, 101);
  await load(page);
  const panel = await settings(page);
  const list = panel.getByRole("region", {name: "Room attachments"});
  await expectRange(list, 1, 50, 101);
  await next(list).click();
  await expectRange(list, 51, 100, 101);
  await next(list).click();
  await expectRange(list, 101, 101, 101);
  // Removing the only row of the last page: the page comes back empty and the list steps back to the last page with rows.
  await (await attachmentRowAction(list.locator('[data-attachment-id="att_list_100"]'), "log-100.log", "Delete")).click();
  await page.getByRole("dialog", {name: "Remove log-100.log?", exact: true}).getByRole("button", {name: "Remove permanently", exact: true}).click();
  await expect(list).toContainText("100 files");
  await expectRange(list, 51, 100, 100);
  expect(await rowIDs(list)).toEqual(ids(50, 99));
  await expect(next(list)).toBeDisabled();
  await previous(list).click();
  await expectRange(list, 1, 50, 100);
  expect(await rowIDs(list)).toEqual(ids(0, 49));
  // Removing a row on page 1: the others stay, and the next page continues without a gap or a duplicate.
  await (await attachmentRowAction(list.locator('[data-attachment-id="att_list_000"]'), "log-0.log", "Delete")).click();
  await page.getByRole("dialog", {name: "Remove log-0.log?", exact: true}).getByRole("button", {name: "Remove permanently", exact: true}).click();
  await expect(list).toContainText("99 files");
  await expectRange(list, 1, 50, 99);
  const pageOne = await rowIDs(list);
  expect(pageOne).toEqual(ids(1, 50));
  await expect(list).not.toContainText("log-0.log");
  await next(list).click();
  await expectRange(list, 51, 99, 99);
  const all = [...pageOne, ...await rowIDs(list)];
  expect(all).toEqual(entries.slice(1, 100).map(entry => entry.id));
  expect(new Set(all).size).toBe(99);
});

test("byte totals above the JavaScript integer range retain their exact decimal tooltip", async ({page, request}) => {
  const entries = await seedList(request, 2);
  entries[0].size_bytes = 4503599627370496;
  entries[1].size_bytes = 4503599627370497;
  await request.post(`${mock}/test/attachments`, {data: {entries}});
  await load(page);
  const panel = await settings(page);
  await expect(panel.locator('[title="9007199254740993 bytes"]')).toHaveText("2 files · 8 PB");
});

for (const colorScheme of ["light", "dark"] as const) {
  test(`attachment controls fit and have no axe violations in ${colorScheme}`, async ({page, request}, testInfo) => {
    await seedList(request, 3);
    await page.emulateMedia({colorScheme});
    await load(page);
    const panel = await settings(page);
    expect(await panel.evaluate((element) => element.scrollWidth - element.clientWidth)).toBeLessThanOrEqual(1);
    expect((await new AxeBuilder({page}).options({resultTypes: ["violations"]}).withTags(["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa"]).analyze()).violations).toEqual([]);

  });
}
