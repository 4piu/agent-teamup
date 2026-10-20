import {openPaired} from "./auth-helpers";
import AxeBuilder from "@axe-core/playwright";
import {expect, test, type Page, type Request} from "@playwright/test";
import {clearDefaultRecipients} from "./composer-helpers";
import {togglePreference} from "./preference-controls";
import {channelEditControl, openChannelDetails, receiptList, receiptsTrigger} from "./message-actions";

// Owner round 4: one channel form, usable sizing and feedback, real avatars,
// viewport-safe tooltips and notification controls. Check rendered geometry
// and successful image decoding, not merely the existence of CSS/classes.
const mock = "http://127.0.0.1:4179";
const tags = ["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa"];
async function loadDemo(page: Page) {
  await openPaired(page);
  await expect(page.getByRole("status").filter({hasText: "Connected"})).toBeVisible();
  await expect(page.locator("#message-scroller li[data-message-id]").first()).toBeVisible();
}
async function channels(page: Page) {
  const toggle = page.getByRole("button", {name: "Channels", exact: true});
  if (page.viewportSize()!.width < 600 && await toggle.getAttribute("aria-expanded") !== "true") await toggle.click();
}
async function members(page: Page) {
  const toggle = page.getByRole("button", {name: "Members", exact: true});
  if (page.viewportSize()!.width < 600 && await toggle.getAttribute("aria-expanded") !== "true") await toggle.click();
}
async function settings(page: Page) {
  await channels(page);
  await page.locator(".channel-button").filter({hasText: "# webui"}).click();
  await page.getByRole("button", {name: "Edit channel", exact: true}).click();
  return page.getByRole("dialog", {name: "# webui", exact: true});
}
async function editCodex(page: Page) {
  await members(page);
  const member = page.locator("#roster-panel .person").filter({hasText: "Codex 01a0b89d"});
  await member.getByRole("button", {name: "Actions for Codex 01a0b89d", exact: true}).click();
  await page.getByRole("menuitem", {name: "Edit details", exact: true}).click();
  return page.getByRole("dialog", {name: "Edit Codex 01a0b89d", exact: true});
}
function pictureWrites(page: Page) {
  const writes: Array<{expected_seed: string | null; member_id: string; seed: string | null}> = [];
  page.on("request", (request: Request) => {
    if (new URL(request.url()).pathname.endsWith("/avatars") && request.method() === "PUT") writes.push(request.postDataJSON());
  });
  return writes;
}
function channelWrites(page: Page) {
  const writes: Array<{method: string; path: string; body: unknown}> = [];
  page.on("request", (request: Request) => {
    const path = new URL(request.url()).pathname.replace(/^\/test-launch\/c\/[^/]+/, "");
    if (path.startsWith("/api/v1/channels") && request.method() !== "GET") {
      writes.push({method: request.method(), path, body: request.postDataJSON()});
    }
  });
  return writes;
}
test.beforeEach(async ({request}) => {
  await request.post(`${mock}/test/reset`);
  await request.post(`${mock}/test/seed-demo`);
});
test.afterAll(async ({request}) => { await request.post(`${mock}/test/reset`); });

test("one Save sends only the changed channel parts", async ({page}) => {
  await loadDemo(page);
  const dialog = await settings(page);
  const writes = channelWrites(page);
  const save = dialog.getByRole("button", {name: "Save", exact: true});
  // Unchanged Channel details has no Save and no Cancel; they appear once a saved value differs.
  await expect(save).toHaveCount(0);
  await expect(dialog.getByRole("button", {name: "Cancel", exact: true})).toHaveCount(0);
  await dialog.getByRole("textbox", {name: "Description", exact: true}).fill("Updated description");
  await expect(save).toBeEnabled();
  await save.click();
  await expect(dialog.getByRole("status")).toHaveText("Saved.");
  expect(writes.splice(0)).toEqual([{method: "PATCH", path: "/api/v1/channels/chn_webui", body: {
    expected_revision: 1, name: "webui", description: "Updated description"
  }}]);
  await dialog.getByRole("textbox", {name: "Instruction", exact: true}).fill("Review the browser tests.");
  await save.click();
  await expect(save).toHaveCount(0);
  expect(writes.splice(0)).toEqual([{method: "PUT", path: "/api/v1/channels/chn_webui/instructions", body: {
    expected_revision: 0, text: "Review the browser tests."
  }}]);
  await dialog.getByRole("checkbox", {name: "Codex 01a0b89d"}).check();
  await save.click();
  await expect(save).toHaveCount(0);
  expect(writes).toEqual([{method: "PUT", path: "/api/v1/channels/chn_webui/cohort", body: {
    expected_revision: 2, member_ids: ["mem_codex"]
  }}]);
});

test("one Save sequences metadata, instruction and cohort with the new revision", async ({page}) => {
  await loadDemo(page);
  const dialog = await settings(page);
  const writes = channelWrites(page);
  await dialog.getByRole("textbox", {name: "Description", exact: true}).fill("All three parts");
  await dialog.getByRole("textbox", {name: "Instruction", exact: true}).fill("Keep the evidence.");
  await dialog.getByRole("checkbox", {name: "Codex 01a0b89d"}).check();
  await dialog.getByRole("button", {name: "Save", exact: true}).click();
  await expect(dialog.getByRole("status")).toHaveText("Saved.");
  expect(writes).toEqual([
    {method: "PATCH", path: "/api/v1/channels/chn_webui", body: {expected_revision: 1, name: "webui", description: "All three parts"}},
    {method: "PUT", path: "/api/v1/channels/chn_webui/instructions", body: {expected_revision: 0, text: "Keep the evidence."}},
    {method: "PUT", path: "/api/v1/channels/chn_webui/cohort", body: {expected_revision: 2, member_ids: ["mem_codex"]}}
  ]);
});

test("Instruction shows who last updated it, and emptying it saves a clear", async ({page, request}) => {
  const snapshot = await (await request.get(`${mock}/test/snapshot`)).json();
  const instruction = snapshot.instructions.find((item: {channel_id: string}) => item.channel_id === "chn_global");
  await loadDemo(page);
  await expect(page.locator(".instruction-summary")).toHaveCount(0);
  await expect(page.getByText(/\d+ loaded/)).toHaveCount(0);
  await page.getByRole("button", {name: "Edit channel", exact: true}).click();
  const dialog = page.getByRole("dialog", {name: "# global", exact: true});
  const note = dialog.locator(".field-note").filter({hasText: "Last updated by Owner"});
  await expect(note).toContainText("Last updated by Owner");
  // The time is in the one app format (UI-1 §4): its machine-readable value is the stored one, and its title is the full date.
  const when = note.locator("time");
  await expect(when).toHaveAttribute("datetime", new Date(instruction.updated_at).toISOString());
  const fullDate = await page.evaluate((date) => new Intl.DateTimeFormat(undefined, {dateStyle: "full", timeStyle: "short"}).format(new Date(date)), instruction.updated_at);
  await expect(when).toHaveAttribute("title", fullDate);
  const writes = channelWrites(page);
  await dialog.getByRole("textbox", {name: "Instruction", exact: true}).fill("");
  await dialog.getByRole("button", {name: "Save", exact: true}).click();
  await expect(dialog.getByRole("button", {name: "Save", exact: true})).toHaveCount(0);
  expect(writes).toEqual([{method: "PUT", path: "/api/v1/channels/chn_global/instructions", body: {expected_revision: 1, text: ""}}]);
});

test("a channel row's hover pencil opens its dialog and returns focus", async ({page}) => {
  await loadDemo(page);
  await channels(page);
  const row = page.locator("#channel-panel li").filter({has: page.locator(".channel-button").filter({hasText: "# webui"})});
  await row.hover();
  const pencil = await channelEditControl(page, row, "# webui");
  await expect(pencil).toBeVisible();
  await openChannelDetails(page, row, "# webui");
  const dialog = page.getByRole("dialog", {name: "# webui", exact: true});
  await expect(dialog).toBeVisible();
  await page.keyboard.press("Escape");
  await expect(dialog).toHaveCount(0);
  // A phone closes the drawer when opening the dialog; its button is the
  // surviving opener. Desktop returns to the row pencil itself.
  await expect(page.viewportSize()!.width < 600 ? page.getByRole("button", {name: "Channels", exact: true}) : pencil).toBeFocused();
});

for (const failInstruction of [false, true]) {
  test(`creating a channel ${failInstruction ? "names the created channel if its instruction fails" : "then saves its initial instruction"}`, async ({page, request}) => {
    await loadDemo(page);
    await channels(page);
    await page.getByRole("button", {name: "New channel", exact: true}).click();
    const dialog = page.getByRole("dialog", {name: "New channel", exact: true});
    await expect(dialog.getByRole("heading", {level: 2})).toHaveText("New channel");
    await expect(dialog.getByRole("heading", {level: 3})).toHaveCount(0);
    await dialog.getByRole("textbox", {name: "Name", exact: true}).fill("design");
    await dialog.getByRole("textbox", {name: "Description", exact: true}).fill("Design reviews");
    await dialog.getByRole("textbox", {name: "Instruction", exact: true}).fill("Include screenshots.");
    const writes = channelWrites(page);
    if (failInstruction) await page.route("**/api/v1/channels/*/instructions", (route) => route.fulfill({status: 503,
      contentType: "application/json", body: JSON.stringify({error: {code: "unavailable", message: "Instruction store unavailable"}})}));
    await dialog.getByRole("button", {name: "Create", exact: true}).click();
    if (failInstruction) await expect(dialog.getByRole("alert")).toContainText("# design was created, but its instruction was not saved");
    else await expect(dialog.getByRole("textbox", {name: "Name", exact: true})).toHaveValue("");
    const snapshot = await (await request.get(`${mock}/test/snapshot`)).json();
    const created = snapshot.channels.filter((item: {name: string}) => item.name === "design");
    expect(created).toHaveLength(1);
    expect(writes).toEqual([
      {method: "POST", path: "/api/v1/channels", body: {name: "design", description: "Design reviews"}},
      {method: "PUT", path: `/api/v1/channels/${created[0].id}/instructions`, body: {expected_revision: 0, text: "Include screenshots."}}
    ]);
    expect(snapshot.instructions.some((item: {channel_id: string; text: string}) => item.channel_id === created[0].id && item.text === "Include screenshots.")).toBe(!failInstruction);
  });
}

test("the composer grows to 40% of the viewport and preserves a manual resize", async ({page}, testInfo) => {
  await loadDemo(page);
  const input = page.getByRole("textbox", {name: "Message", exact: true});
  const height = async () => (await input.boundingBox())!.height;
  const manualResize = async () => {
    const box = (await input.boundingBox())!;
    await page.mouse.move(box.x + box.width - 3, box.y + box.height - 3);
    await page.mouse.down();
    await page.mouse.move(box.x + box.width - 3, box.y + box.height + 80, {steps: 8});
    await page.mouse.up();
    await expect.poll(height).toBeGreaterThan(box.height + 40);
    // Paint the manual size and deliver ResizeObserver before typing.
    await input.evaluate(() => new Promise<void>((resolve) => requestAnimationFrame(() => requestAnimationFrame(() => resolve()))));
    return height();
  };
  // The composer is mounted after bootstrap: resizing before the very first
  // keystroke also needs an observer, not only resizing an existing draft.
  if (testInfo.project.name === "desktop") {
    const resized = await manualResize();
    await input.fill("First text in a manually sized composer");
    expect(Math.abs(await height() - resized)).toBeLessThanOrEqual(2);
    await input.fill("");
  }
  const original = await height();
  await input.fill("one\ntwo\nthree\nfour");
  await expect.poll(height).toBeGreaterThan(original + 20);
  await input.fill(Array(100).fill("A long draft line").join("\n"));
  await expect.poll(height).toBeLessThanOrEqual(Math.round(page.viewportSize()!.height * .4) + 2);
  expect(await height()).toBeGreaterThan(page.viewportSize()!.height * .35);
  expect(await input.evaluate((element) => element.scrollHeight > element.clientHeight)).toBe(true);
  await input.fill("");
  await expect.poll(height).toBeLessThanOrEqual(original + 2);
  // Native desktop textarea resize handles are not exposed by the touch
  // browser. The phone still exercises every automatic growth assertion.
  if (testInfo.project.name === "desktop") {
    await input.fill("Manually sized draft");
    const resized = await manualResize();
    await input.press("End");
    await input.pressSequentially(" more words");
    expect(Math.abs(await height() - resized)).toBeLessThanOrEqual(2);
  }
});

test("the missing-recipient balloon sits below the picker without moving the composer", async ({page, request}) => {
  await loadDemo(page);
  await clearDefaultRecipients(page);
  const input = page.getByRole("textbox", {name: "Message", exact: true});
  await input.fill("Choose a recipient first");
  const before = await input.boundingBox();
  const picker = page.getByRole("button", {name: "Add recipient", exact: true});
  const pickerBefore = await picker.boundingBox();
  await page.keyboard.press("Control+Enter");
  const balloon = page.locator("#recipient-error.error-balloon");
  await expect(balloon).toHaveAttribute("role", "alert");
  await expect(balloon).toHaveText("Choose who this message is for.");
  // The deliberate shake is a transform, not layout movement. Compare the
  // settled geometry once its animation has finished.
  await page.locator(".recipients-field").evaluate(async (element) => { await Promise.all(element.getAnimations().map((animation) => animation.finished)); });
  const box = (await balloon.boundingBox())!;
  const pick = (await picker.boundingBox())!;
  expect(box.y).toBeGreaterThanOrEqual(pick.y + pick.height);
  expect(box.x).toBeLessThan(pick.x + pick.width);
  expect(box.x + box.width).toBeGreaterThan(pick.x);
  expect(box.x + box.width).toBeLessThanOrEqual(page.viewportSize()!.width);
  expect(await input.boundingBox()).toEqual(before);
  expect(await picker.boundingBox()).toEqual(pickerBefore);
  expect(await (await request.get(`${mock}/test/last-message`)).json()).toBeNull();
});

test("the last member's menu tooltip is one layer inside the window and above chat", async ({page}) => {
  await loadDemo(page);
  await members(page);
  const row = page.locator("#roster-panel .person").last();
  // The menu's items carry their own visible labels now; the tooltip belongs to the "⋯" button that opens it.
  const action = row.getByRole("button", {name: /^Actions for/});
  // Keyboard focus works on both pointer and touch layouts. A focus that scrolls the pane hides the tooltip, so the row starts in view.
  await row.scrollIntoViewIfNeeded();
  // A drawer still sliding in or a scroll still running would hide the tooltip when it ends.
  await page.evaluate(async () => { await Promise.all(document.getAnimations().map((animation) => animation.finished.catch(() => undefined))); });
  const tooltip = page.locator(".tooltip-layer");
  // The roster loads each worker's details while the pane opens, which can replace the focused control once; the walk is repeated until it holds.
  await expect(async () => {
    await action.focus();
    await page.keyboard.press("Shift+Tab");
    await page.keyboard.press("Tab");
    await expect(tooltip).toHaveCount(1, {timeout: 1000});
  }).toPass({timeout: 8000});
  await expect(tooltip).toHaveText(await action.getAttribute("aria-label") ?? "");
  await expect(tooltip).toBeVisible();
  const box = (await tooltip.boundingBox())!;
  expect(box.x).toBeGreaterThanOrEqual(0);
  expect(box.y).toBeGreaterThanOrEqual(0);
  expect(box.x + box.width).toBeLessThanOrEqual(page.viewportSize()!.width);
  expect(box.y + box.height).toBeLessThanOrEqual(page.viewportSize()!.height);
  expect(await tooltip.evaluate((element) => getComputedStyle(element).position)).toBe("fixed");
  // The actual layer is outside the scrolling member pane and has a higher
  // stacking level than both the chat and the phone drawer.
  expect(await tooltip.evaluate((element) => element.closest("#roster-panel, .conversation"))).toBeNull();
  const z = await tooltip.evaluate((element) => Number(getComputedStyle(element).zIndex));
  for (const selector of [".conversation", "#roster-panel"]) {
    const other = await page.locator(selector).evaluate((element) => Number.parseInt(getComputedStyle(element).zIndex) || 0);
    expect(z).toBeGreaterThan(other);
  }
});

test("member avatars decode successfully and appear only on the first continued message", async ({page, request}) => {
  await loadDemo(page);
  await members(page);
  const memberAvatar = page.locator("#roster-panel .person").filter({hasText: "Codex 01a0b89d"}).locator("img.member-avatar");
  await expect.poll(() => memberAvatar.evaluate((image) => (image as HTMLImageElement).complete && (image as HTMLImageElement).naturalWidth > 0)).toBe(true);
  const source = await memberAvatar.getAttribute("src");
  expect(source).toMatch(/^data:image\/svg\+xml/);
  if (page.viewportSize()!.width < 600) await page.locator("#roster-panel").getByRole("button", {name: "Close"}).click();
  for (const [index, id] of ["msg_avatar_first", "msg_avatar_next"].entries()) {
    await request.post(`${mock}/test/append-message`, {data: {id, accepted_sequence: 201 + index, sender_member_id: "mem_codex", channel_id: "chn_global",
      recipient_member_ids: ["human_self"], content: {format: "text/markdown", text: `Avatar continuation ${index}`}, priority: "normal",
      reply_to_message_id: null, created_at: `2026-10-13T14:00:0${index}Z`, read_state: [{member_id: "human_self", state: "unread"}]}});
  }
  const first = page.locator('[data-message-id="msg_avatar_first"]');
  const next = page.locator('[data-message-id="msg_avatar_next"]');
  await expect(first.locator("article")).toHaveAttribute("data-continued", "false");
  await expect(first.locator(".message-avatar img.member-avatar")).toHaveAttribute("src", source!);
  await expect.poll(() => first.locator(".message-avatar img.member-avatar").evaluate((image) => (image as HTMLImageElement).naturalWidth)).toBeGreaterThan(0);
  await expect(next.locator("article")).toHaveAttribute("data-continued", "true");
  await expect(next.locator(".message-avatar img.member-avatar")).toHaveCount(0);
});

test("read and seen receipts show the reader's picture", async ({page, request}) => {
  await loadDemo(page);
  // The next room sequence, so the refreshed history page includes it.
  const {through_sequence} = await (await request.get(`${mock}/test/snapshot`)).json();
  await request.post(`${mock}/test/append-message`, {data: {id: "msg_receipts", accepted_sequence: through_sequence + 1, sender_member_id: "human_self", channel_id: "chn_global",
    recipient_member_ids: ["mem_codex", "mem_claude"], content: {format: "text/markdown", text: "Receipt pictures"}, priority: "normal",
    reply_to_message_id: null, created_at: "2026-10-13T14:10:00Z", read_state: [
      {member_id: "mem_codex", state: "acknowledged", acknowledged_at: "2026-10-13T14:10:05Z"},
      {member_id: "mem_claude", state: "unread", seen_at: "2026-10-13T14:10:03Z"}]}});
  const row = page.locator('[data-message-id="msg_receipts"]');
  await expect(receiptsTrigger(row)).toBeVisible();
  if (page.viewportSize()!.width < 600) await members(page);
  const own = await page.locator("#roster-panel .person").filter({hasText: "Codex 01a0b89d"}).locator("img.member-avatar").getAttribute("src");
  if (page.viewportSize()!.width < 600) {
    await page.keyboard.press("Escape");
    await expect.poll(() => page.locator("#roster-panel").evaluate((element) => Math.round(element.getBoundingClientRect().left - window.innerWidth))).toBeGreaterThanOrEqual(0);
  }
  // The one line stacks the readers' pictures; the list names each with the same picture.
  await expect(receiptsTrigger(row).locator("img.member-avatar")).toHaveCount(2);
  const list = await receiptList(page, row);
  const read = list.locator("li").filter({hasText: "Codex 01a0b89d"});
  await expect(read.locator("img.member-avatar")).toHaveAttribute("src", own!);
  await expect.poll(() => read.locator("img").evaluate((image) => (image as HTMLImageElement).naturalWidth)).toBeGreaterThan(0);
  await expect(list.locator("li").filter({hasText: "Claude 98d7fe32"}).locator("img.member-avatar")).toHaveCount(1);
  await expect(list.locator("li").filter({hasText: "Claude 98d7fe32"})).toContainText("Seen");
  await page.keyboard.press("Escape");
  // No initials badges are left.
  await expect(row.locator(".read-state")).not.toContainText(/[A-Z]{2}/);
});

test("Picture 3 saves only the picture and updates members and messages across reload", async ({page, request}) => {
  await loadDemo(page);
  const dialog = await editCodex(page);
  const writes = pictureWrites(page);
  const picture = dialog.getByRole("radio", {name: "Picture 3", exact: true});
  const source = await picture.evaluate((input) => input.closest("label")!.querySelector("img")!.src);
  await picture.check();
  await dialog.getByRole("button", {name: "Save", exact: true}).click();
  await expect(dialog).toHaveCount(0);
  expect(writes).toEqual([{expected_seed: null, member_id: "mem_codex", seed: expect.any(String)}]);
  // Picture-only changes must not PATCH the core member document.
  expect(await (await request.get(`${mock}/test/last-member-mutation`)).json()).toBeNull();
  await expect(page.locator("#roster-panel .person").filter({hasText: "Codex 01a0b89d"}).locator("img.member-avatar")).toHaveAttribute("src", source);
  if (page.viewportSize()!.width < 600) await page.locator("#roster-panel").getByRole("button", {name: "Close", exact: true}).click();
  await expect(page.locator('[data-message-id="msg_077"] .message-avatar img.member-avatar')).toHaveAttribute("src", source);
  await page.reload();
  await expect(page.getByRole("status").filter({hasText: "Connected"})).toBeVisible();
  const avatar = page.locator('[data-message-id="msg_077"] .message-avatar img.member-avatar');
  await expect(avatar).toHaveAttribute("src", source);
  await expect.poll(() => avatar.evaluate((image) => (image as HTMLImageElement).naturalWidth)).toBeGreaterThan(0);
});

test("editing only member metadata leaves its saved picture untouched", async ({page, request}) => {
  const saved = {revision: 1, members: {mem_codex: {seed: "kept-picture"}}};
  await request.post(`${mock}/test/avatars`, {data: saved});
  await loadDemo(page);
  const dialog = await editCodex(page);
  await expect(dialog.getByRole("radio", {name: "Current picture", exact: true})).toBeChecked();
  const writes = pictureWrites(page);
  await dialog.getByRole("textbox", {name: "Name", exact: true}).fill("Codex reviewer");
  await dialog.getByRole("button", {name: "Save", exact: true}).click();
  await expect(dialog).toHaveCount(0);
  expect(await (await request.get(`${mock}/test/last-member-mutation`)).json()).toMatchObject({method: "PATCH",
    body: {display_name: "Codex reviewer", expected_revision: 1}});
  expect(writes).toEqual([]);
  expect(await (await request.get(`${mock}/test/room/avatars`)).json()).toEqual(saved);
});

test("a stale picture save shows the conflict and keeps the selected draft", async ({page, request}) => {
  await loadDemo(page);
  const dialog = await editCodex(page);
  const picture = dialog.getByRole("radio", {name: "Picture 3", exact: true});
  const chosen = await picture.evaluate((input) => input.closest("label")!.querySelector("img")!.src);
  await picture.check();
  const writes = pictureWrites(page);
  await request.post(`${mock}/test/avatars`, {data: {revision: 1, members: {mem_codex: {seed: "changed-elsewhere"}}}});
  await dialog.getByRole("button", {name: "Save", exact: true}).click();
  await expect(dialog.getByRole("alert")).toHaveText("This picture was changed elsewhere. Review the current picture and choose again.");
  // A newly arrived Current picture may reorder the options; identify the
  // retained draft by its image, not by its old numeric label.
  await expect.poll(() => dialog.locator(".picture-field input:checked").evaluate((input, source) =>
    input.closest("label")!.querySelector("img")!.src === source, chosen)).toBe(true);
  expect(writes).toEqual([{expected_seed: null, member_id: "mem_codex", seed: expect.any(String)}]);
  expect(await (await request.get(`${mock}/test/room/avatars`)).json()).toEqual({revision: 1, members: {mem_codex: {seed: "changed-elsewhere"}}});
});

test("Default picture sends null and restores the member-ID avatar", async ({page, request}) => {
  await loadDemo(page);
  const defaultSource = await page.locator('[data-message-id="msg_077"] .message-avatar img.member-avatar').getAttribute("src");
  await request.post(`${mock}/test/avatars`, {data: {revision: 1, members: {mem_codex: {seed: "chosen-picture"}}}});
  const refresh = page.waitForResponse((response) => response.url().endsWith("/avatars") && response.request().method() === "GET");
  await page.evaluate(() => window.dispatchEvent(new Event("focus")));
  await refresh;
  await expect(page.locator('[data-message-id="msg_077"] .message-avatar img.member-avatar')).not.toHaveAttribute("src", defaultSource!);
  const dialog = await editCodex(page);
  const writes = pictureWrites(page);
  await dialog.getByRole("radio", {name: "Default picture", exact: true}).check();
  await dialog.getByRole("button", {name: "Save", exact: true}).click();
  await expect(dialog).toHaveCount(0);
  expect(writes).toEqual([{expected_seed: "chosen-picture", member_id: "mem_codex", seed: null}]);
  await expect(page.locator('[data-message-id="msg_077"] .message-avatar img.member-avatar')).toHaveAttribute("src", defaultSource!);
  expect(await (await request.get(`${mock}/test/room/avatars`)).json()).toEqual({revision: 2, members: {}});
});

test("an unchanged Edit details save does not undo a picture refreshed from another tab", async ({page, request}) => {
  await loadDemo(page);
  const dialog = await editCodex(page);
  const writes = pictureWrites(page);
  const avatar = page.locator('[data-message-id="msg_077"] .message-avatar img.member-avatar');
  const original = await avatar.getAttribute("src");
  const changed = {revision: 1, members: {mem_codex: {seed: "another-tab"}}};
  await request.post(`${mock}/test/avatars`, {data: changed});
  const refresh = page.waitForResponse((response) => response.url().endsWith("/avatars") && response.request().method() === "GET");
  await page.evaluate(() => window.dispatchEvent(new Event("focus")));
  await refresh;
  await expect(avatar).not.toHaveAttribute("src", original!);
  await dialog.getByRole("button", {name: "Save", exact: true}).click();
  await expect(dialog).toHaveCount(0);
  expect(writes).toEqual([]);
  expect(await (await request.get(`${mock}/test/room/avatars`)).json()).toEqual(changed);
});

test("a dirty picture draft cannot silently overwrite a focus-refreshed choice", async ({page, request}) => {
  await loadDemo(page);
  const dialog = await editCodex(page);
  await dialog.getByRole("radio", {name: "Picture 3", exact: true}).check();
  const writes = pictureWrites(page);
  const avatar = page.locator('[data-message-id="msg_077"] .message-avatar img.member-avatar');
  const original = await avatar.getAttribute("src");
  const changed = {revision: 1, members: {mem_codex: {seed: "another-tab"}}};
  await request.post(`${mock}/test/avatars`, {data: changed});
  const refresh = page.waitForResponse((response) => response.url().endsWith("/avatars") && response.request().method() === "GET");
  await page.evaluate(() => window.dispatchEvent(new Event("focus")));
  await refresh;
  await expect(avatar).not.toHaveAttribute("src", original!);
  const save = dialog.getByRole("button", {name: "Save", exact: true});
  await expect(dialog).toContainText("Someone changed this picture while you were editing. Your choice is kept.");
  await expect(save).toBeDisabled();
  expect(writes).toEqual([]);
  expect(await (await request.get(`${mock}/test/room/avatars`)).json()).toEqual(changed);
  await dialog.getByRole("button", {name: "Keep my choice over the current picture", exact: true}).click();
  await expect(save).toBeEnabled();
  await save.click();
  await expect(dialog).toHaveCount(0);
  expect(writes).toEqual([{expected_seed: "another-tab", member_id: "mem_codex", seed: expect.any(String)}]);
  expect(await (await request.get(`${mock}/test/room/avatars`)).json()).toEqual({revision: 2,
    members: {mem_codex: {seed: writes[0].seed}}});
});

test("an old picture GET cannot roll back a successful newer save", async ({page}) => {
  await loadDemo(page);
  const dialog = await editCodex(page);
  const picture = dialog.getByRole("radio", {name: "Picture 3", exact: true});
  const source = await picture.evaluate((input) => input.closest("label")!.querySelector("img")!.src);
  let release!: () => void;
  const waiting = new Promise<void>((resolve) => { release = resolve; });
  await page.route("**/c/*/avatars", async (route) => {
    if (route.request().method() !== "GET") return route.continue();
    await waiting;
    await route.fulfill({contentType: "application/json", body: JSON.stringify({revision: 0, members: {}})});
  });
  try {
    const started = page.waitForRequest((request) => request.url().endsWith("/avatars") && request.method() === "GET");
    await page.evaluate(() => window.dispatchEvent(new Event("focus")));
    await started;
    await picture.check();
    await dialog.getByRole("button", {name: "Save", exact: true}).click();
    await expect(dialog).toHaveCount(0);
    const avatar = page.locator('[data-message-id="msg_077"] .message-avatar img.member-avatar');
    await expect(avatar).toHaveAttribute("src", source);
    const finished = page.waitForResponse((response) => response.url().endsWith("/avatars") && response.request().method() === "GET");
    release();
    await (await finished).finished();
    // Cross two paint frames, so the delivered response has been applied.
    await page.evaluate(() => new Promise<void>((resolve) => requestAnimationFrame(() => requestAnimationFrame(() => resolve()))));
    await expect.poll(async () => await avatar.getAttribute("src") === source).toBe(true);
  } finally { release(); }
});

test("Add agent has its full form on the first frame and does not jump when apps load", async ({page}) => {
  await loadDemo(page);
  let release!: () => void;
  const waiting = new Promise<void>((resolve) => { release = resolve; });
  // Hold the actual app catalog read. The service catalog may already be
  // warm from Members, but these app choices have not been requested yet.
  await page.route("**/api/v1/services/*/commands", async (route) => {
    if (route.request().postDataJSON().operation_id === "worker.spawn-options") await waiting;
    await route.continue();
  });
  await page.evaluate(() => {
    const show = HTMLDialogElement.prototype.showModal;
    HTMLDialogElement.prototype.showModal = function () {
      show.call(this);
      (window as unknown as {firstAgentFrame: {height: number; hasForm: boolean}}).firstAgentFrame = {
        height: this.getBoundingClientRect().height, hasForm: Boolean(this.querySelector("form"))
      };
    };
  });
  try {
    await members(page);
    await page.getByRole("button", {name: "Add agent", exact: true}).click();
    const dialog = page.getByRole("dialog", {name: "Add agent", exact: true});
    await expect(dialog.getByRole("combobox", {name: "App", exact: true})).toContainText("Loading the apps…");
    const first = await page.evaluate(() => (window as unknown as {firstAgentFrame: {height: number; hasForm: boolean}}).firstAgentFrame);
    expect(first.hasForm).toBe(true);
    const loadingHeight = (await dialog.boundingBox())!.height;
    expect(Math.abs(loadingHeight - first.height)).toBeLessThanOrEqual(2);
    release();
    await expect(dialog.getByRole("combobox", {name: "App", exact: true})).toContainText("Claude Code");
    expect(Math.abs((await dialog.boundingBox())!.height - first.height)).toBeLessThanOrEqual(2);
  } finally { release(); }
});

test("enabling notifications shows a test notification and remembers the sound toggle", async ({page}) => {
  await page.addInitScript(() => {
    const shown: Array<{title: string; tag?: string}> = [];
    (window as unknown as {shown: typeof shown}).shown = shown;
    class FakeNotification {
      static permission: NotificationPermission = "default";
      static async requestPermission() { FakeNotification.permission = "granted"; return "granted" as const; }
      onclick: (() => void) | null = null;
      constructor(title: string, options?: NotificationOptions) { shown.push({title, tag: options?.tag}); }
      close() {}
    }
    Object.defineProperty(window, "Notification", {value: FakeNotification});
  });
  await loadDemo(page);
  const bell = page.getByRole("button", {name: "Notifications", exact: true, includeHidden: true});
  const sound = page.getByRole("button", {name: "Message sound", exact: true, includeHidden: true});
  await expect(sound).toHaveAttribute("aria-pressed", "true");
  await togglePreference(page, "notifications");
  await expect(bell).toHaveAttribute("aria-pressed", "true");
  await expect.poll(() => page.evaluate(() => (window as unknown as {shown: Array<{title: string; tag?: string}>}).shown))
    .toEqual([{title: "Teamup notifications are on", tag: 'teamup.webui.v1:["prj_browser_test","/test-launch/","human_self","teamup-test"]'}]);
  await expect(sound).toHaveAttribute("aria-pressed", "true");
  await togglePreference(page, "sound");
  await expect(sound).toHaveAttribute("aria-pressed", "false");
  expect(await page.evaluate(() => localStorage.getItem('teamup.webui.v1:["prj_browser_test","/test-launch/","notification-sound"]'))).toBe("false");
  await page.reload();
  // Permission is intentionally re-granted by the stub on each document.
  await togglePreference(page, "notifications");
  await expect(sound).toHaveAttribute("aria-pressed", "false");
  await togglePreference(page, "sound");
  await expect(sound).toHaveAttribute("aria-pressed", "true");
  expect(await page.evaluate(() => localStorage.getItem('teamup.webui.v1:["prj_browser_test","/test-launch/","notification-sound"]'))).toBe("true");
  await togglePreference(page, "notifications");
  await expect(sound).toHaveAttribute("aria-pressed", "true");
});

for (const colorScheme of ["light", "dark"] as const) {
  test(`round 4 has no axe violations in the ${colorScheme} theme`, async ({page}) => {
    await page.emulateMedia({colorScheme});
    await loadDemo(page);
    await clearDefaultRecipients(page);
    await page.getByRole("textbox", {name: "Message", exact: true}).fill("Needs a recipient");
    await page.keyboard.press("Control+Enter");
    await expect(page.locator("#recipient-error.error-balloon")).toBeVisible();
    expect((await new AxeBuilder({page}).withTags(tags).analyze()).violations).toEqual([]);
    await page.getByRole("button", {name: "Edit channel", exact: true}).click();
    expect((await new AxeBuilder({page}).withTags(tags).analyze()).violations).toEqual([]);
    await page.keyboard.press("Escape");
    await members(page);
    await page.getByRole("button", {name: "Add agent", exact: true}).click();
    await expect(page.getByRole("dialog", {name: "Add agent", exact: true}).getByRole("combobox", {name: "App", exact: true})).toContainText("Claude Code");
    expect((await new AxeBuilder({page}).withTags(tags).analyze()).violations).toEqual([]);
    await page.getByRole("dialog", {name: "Add agent", exact: true}).getByRole("button", {name: "Cancel", exact: true}).click();
    const details = await editCodex(page);
    await expect(details.getByRole("group", {name: "Picture", exact: true})).toBeVisible();
    expect((await new AxeBuilder({page}).withTags(tags).analyze()).violations).toEqual([]);
  });
}
