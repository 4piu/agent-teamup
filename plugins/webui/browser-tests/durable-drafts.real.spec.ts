import {expectComposerText} from "./composer-editor-helpers";
import {randomUUID} from "node:crypto";
import AxeBuilder from "./axe";
import type {Page} from "@playwright/test";
import {test, expect, openRoom, navigation} from "./shell-and-storage-fixture";
import type {RealBrowserRoom} from "./room-connection-real-fixture";
import {messageAction} from "./message-actions";
import {clearDefaultRecipients, chooseRecipient} from "./composer-helpers";
import {openSettings} from "./phone-controls";

// to on a real room (tester-owned). The screenshot case
// saves two notices for the design review; it asserts the notices'
// text, never pixels.
const text = (page: Page) => page.getByRole("textbox", {name: "Message", exact: true});
const priority = (page: Page) => page.getByRole("combobox", {name: "Priority", exact: true});
const picker = (page: Page) => page.getByLabel("Choose attachments", {exact: true});
const file = (name: string, body = "log contents") => ({name, mimeType: "text/plain", buffer: Buffer.from(body)});
const pills = (page: Page) => page.locator(".recipient-chips li");
const status = (page: Page, match: string) => page.getByRole("status").filter({hasText: match});

async function operator(room: RealBrowserRoom) {
  const r = await room.coreCall<any>("POST", "/v1/sessions/operator", {connector_protocol: 1, attach_human: true});
  expect(r.status).toBe(201);
  return r.body.session_handle as string;
}
async function channelNamed(room: RealBrowserRoom, h: string, name: string, member?: string) {
  const r = await room.coreCall<any>("POST", "/v1/channels", {name}, h, {"Idempotency-Key": randomUUID()});
  expect(r.status, JSON.stringify(r.body)).toBe(201);
  if (member) expect((await room.coreCall("PUT", `/v1/channels/${r.body.id}/cohort`, {expected_revision: r.body.revision, member_ids: [member]}, h)).status).toBe(200);
  return r.body.id as string;
}
/** Address the open channel's draft to the fixture peer, so Send is possible. */
async function addressTo(page: Page, member: string) {
  await clearDefaultRecipients(page);
  await chooseRecipient(page, member);
}
async function select(page: Page, name: string) {
  await navigation(page);
  await page.locator(".channel-button").filter({hasText: `# ${name}`}).click();
  await expect(page.locator("#messages-heading")).toHaveText(`# ${name}`);
}
/** The stored drafts of this browser: key -> parsed value. */
const stored = (page: Page) => page.evaluate(() => {
  const out: Record<string, unknown> = {};
  for (let i = 0; i < localStorage.length; i++) {
    const key = localStorage.key(i)!;
    if (key.includes('"draft"')) out[key] = JSON.parse(localStorage.getItem(key)!);
  }
  return out;
});
async function sendOwn(page: Page, body: string) {
  await text(page).fill(body);
  const answer = page.waitForResponse(r => r.request().method() === "POST" && new URL(r.url()).pathname.endsWith("/api/v1/messages"));
  await page.getByRole("button", {name: "Send message", exact: true}).click();
  return (await (await answer).json()).message.id as string;
}

async function saveFileLimit(page: Page, megabytes: number) {
  await openSettings(page);
  const panel = page.getByRole("dialog", {name: "Settings", exact: true});
  await panel.getByRole("tab", {name: "Room", exact: true}).click();
  const row = panel.locator('[data-config-key="max_attachment_bytes"]');
  await expect(row.getByRole("combobox", {name: "Unit for Max file size", exact: true})).toHaveValue("MB");
  await row.getByRole("spinbutton", {name: "Max file size", exact: true}).fill(String(megabytes));
  const saved = page.waitForResponse(response => response.request().method() === "PUT" && new URL(response.url()).pathname.endsWith("/api/v1/config/settings"));
  await row.getByRole("button", {name: "Save", exact: true}).click();
  expect((await saved).status(), "the real Settings save is admitted").toBe(200);
  await expect(row.getByText("Saved", {exact: true})).toBeVisible();
  await panel.getByRole("button", {name: "Close", exact: true}).click();
}

test("a saved file-size limit rechecks the chosen file without a reload", async ({page, room, agent}) => {
  const h = await operator(room);
  const config = await room.coreCall<{revision: string}>("GET", "/v1/config", undefined, h);
  expect(config.status, "setup: the real room exposes its current settings").toBe(200);
  const seeded = await room.coreCall("PUT", "/v1/config/settings", {expected_revision: config.body.revision, values: {max_attachment_bytes: 1024 * 1024}}, h);
  expect(seeded.status, "setup: the real room starts the page at a 1 MB file limit").toBe(200);
  await channelNamed(room, h, "limits", agent.id);
  await openRoom(page, room);
  await select(page, "limits");
  await addressTo(page, agent.id);
  await text(page).fill("The chosen file follows the room limit");
  await picker(page).setInputFiles(file("too-large.log", Buffer.alloc(1024 * 1024 + 1, 1)));

  const error = page.getByRole("alert").filter({hasText: "too-large.log is over the 1 MB limit."});
  const send = page.getByRole("button", {name: "Send message", exact: true});
  await expect(error).toBeVisible();
  await expect(send).toBeDisabled();
  await page.evaluate(() => { (window as typeof window & {__draftReopenPage?: string}).__draftReopenPage = "same-page"; });

  await saveFileLimit(page, 2);
  await expect(error, "the higher saved limit rechecks the chosen file within one second").toHaveCount(0, {timeout: 1000});
  await expect(send).toBeEnabled();
  expect(await page.evaluate(() => (window as typeof window & {__draftReopenPage?: string}).__draftReopenPage), "the page was not reloaded").toBe("same-page");

  await saveFileLimit(page, 1);
  await expect(error, "lowering the saved limit rechecks the chosen file").toBeVisible({timeout: 1000});
  await expect(send).toBeDisabled();
});

test("each channel keeps its own draft in this tab", async ({page, room, agent}) => {
  const h = await operator(room);
  await channelNamed(room, h, "alpha", agent.id); await channelNamed(room, h, "beta", agent.id);
  await openRoom(page, room);
  await select(page, "alpha");
  await addressTo(page, agent.id);
  const anchor = await sendOwn(page, "anchor in alpha");
  await text(page).fill("alpha draft text");
  await priority(page).selectOption("low");
  await messageAction(page, page.locator(`#message-scroller li[data-message-id="${anchor}"]`), "Reply");
  await expect(page.getByRole("button", {name: "Cancel reply", exact: true})).toBeVisible();
  const alphaPills = await pills(page).allTextContents();
  await select(page, "beta");
  await expectComposerText(text(page), "");
  await expect(page.getByRole("button", {name: "Cancel reply", exact: true})).toHaveCount(0);
  await text(page).fill("beta draft text");
  await priority(page).selectOption("urgent");
  await select(page, "alpha");
  await expectComposerText(text(page), "alpha draft text");
  await expect(priority(page)).toHaveValue("low");
  await expect(page.getByRole("button", {name: "Cancel reply", exact: true})).toBeVisible();
  expect(await pills(page).allTextContents()).toEqual(alphaPills);
  await select(page, "beta");
  await expectComposerText(text(page), "beta draft text");
  await expect(priority(page)).toHaveValue("urgent");
  await expect(page.getByText(/This draft was started in #/)).toHaveCount(0);
});

test("a draft survives a reload with its recipients, priority and reply target", async ({page, room, agent}) => {
  const h = await operator(room);
  await channelNamed(room, h, "alpha", agent.id);
  await openRoom(page, room);
  await select(page, "alpha");
  await addressTo(page, agent.id);
  const anchor = await sendOwn(page, "anchor to reply to");
  await text(page).fill("kept across a reload");
  await priority(page).selectOption("low");
  await messageAction(page, page.locator(`#message-scroller li[data-message-id="${anchor}"]`), "Reply");
  await expect(page.getByRole("button", {name: "Cancel reply", exact: true})).toBeVisible();
  const recipients = await pills(page).allTextContents();
  // Reload only once the stored draft carries the reply target (rule 2: written as it changes).
  await expect.poll(async () => JSON.stringify(Object.values(await stored(page)))).toContain(`"reply_to":"${anchor}"`);
  await page.reload();
  await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
  await select(page, "alpha");
  await expectComposerText(text(page), "kept across a reload");
  await expect(priority(page)).toHaveValue("low");
  await expect(page.getByRole("button", {name: "Cancel reply", exact: true})).toBeVisible();
  expect(await pills(page).allTextContents()).toEqual(recipients);
});

test("attached files are not kept across a reload and a note names them", async ({page, room}) => {
  const h = await operator(room);
  await channelNamed(room, h, "alpha");
  await openRoom(page, room);
  await select(page, "alpha");
  await text(page).fill("with two files");
  await picker(page).setInputFiles([file("one.log"), file("two.log")]);
  await expect(page.locator(".attachment-chips")).toContainText("one.log");
  await expect.poll(async () => JSON.stringify(Object.values(await stored(page)))).toContain("two.log");
  await page.reload();
  await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
  await select(page, "alpha");
  await expect(status(page, "Attach again: one.log, two.log")).toBeVisible();
  await expect(page.locator(".attachment-chips li")).toHaveCount(0);
  await expectComposerText(text(page), "with two files");
});

test("an admitted send removes the draft, and a reload shows an empty composer", async ({page, room, agent}) => {
  const h = await operator(room);
  await channelNamed(room, h, "alpha", agent.id);
  await openRoom(page, room);
  await select(page, "alpha");
  await addressTo(page, agent.id);
  await text(page).fill("sent and gone");
  await expect.poll(async () => Object.keys(await stored(page)).length).toBe(1);
  const id = await sendOwn(page, "sent and gone");
  await expect(page.locator(`#message-scroller li[data-message-id="${id}"]`)).toBeVisible();
  await expect.poll(async () => Object.keys(await stored(page)).length).toBe(0);
  await page.reload();
  await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
  await select(page, "alpha");
  await expectComposerText(text(page), "");
});

test("two tabs store the last draft write without changing each other's composers", async ({page, context, room}) => {
  const h = await operator(room);
  await channelNamed(room, h, "alpha");
  await openRoom(page, room);
  await select(page, "alpha");

  const other = await context.newPage();
  await other.goto(page.url());
  await expect(other.locator(".connection")).toHaveAttribute("data-state", "connected");
  await select(other, "alpha");

  await text(page).fill("first tab draft");
  await text(page).blur();
  await expect.poll(async () => JSON.stringify(Object.values(await stored(page)))).toContain('"text":"first tab draft"');

  await text(other).fill("second tab draft");
  await text(other).blur();
  await expect.poll(async () => JSON.stringify(Object.values(await stored(other)))).toContain('"text":"second tab draft"');
  await expectComposerText(text(page), "first tab draft", "another tab's write does not replace this tab's open composer");

  await text(page).fill("first tab writes last");
  await text(page).blur();
  await expect.poll(async () => JSON.stringify(Object.values(await stored(page)))).toContain('"text":"first tab writes last"');
  await expectComposerText(text(other), "second tab draft", "the other tab keeps its own open composer until it writes again");
  await other.close();
});

// captures: both notices at 1440, 900 and 390, light and dark.
const sizes = [{w: 1440, h: 900}, {w: 900, h: 800}, {w: 390, h: 844}];
test("captures of the files note and the may-have-been-sent note", async ({page, room}, info) => {
  test.skip(info.project.name !== "desktop", "one capture set, taken once");
  const h = await operator(room);
  await channelNamed(room, h, "alpha");
  await openRoom(page, room);
  await select(page, "alpha");
  // Files note: attach two files and reload.
  await text(page).fill("Files note capture");
  await picker(page).setInputFiles([file("build.log"), file("trace.zip")]);
  await expect.poll(async () => JSON.stringify(Object.values(await stored(page)))).toContain("trace.zip");
  await page.reload();
  await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
  await select(page, "alpha");
  const files = status(page, "Attach again: build.log, trace.zip");
  await expect(files).toBeVisible();
  const shoot = async (name: string, note: ReturnType<typeof status>) => {
    for (const scheme of ["light", "dark"] as const) {
      await page.emulateMedia({colorScheme: scheme});
      for (const s of sizes) {
        await page.setViewportSize({width: s.w, height: s.h});
        await expect(note).toBeVisible();
        await note.scrollIntoViewIfNeeded();
        // Layout bounds and accessibility of the notice in this state.
        const box = (await note.boundingBox())!;
        expect(box.x).toBeGreaterThanOrEqual(0);
        expect(box.x + box.width).toBeLessThanOrEqual(s.w);
        expect(await page.locator(".composer").evaluate(element => element.scrollWidth - element.clientWidth)).toBeLessThanOrEqual(1);
        expect(await note.evaluate(element => element.scrollWidth - element.clientWidth)).toBeLessThanOrEqual(1);
        await expect(note.getByRole("button", {name: "Dismiss", exact: true})).toBeVisible();
        expect((await new AxeBuilder({page}).options({resultTypes: ["violations"]}).withTags(["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa"]).analyze()).violations).toEqual([]);
        const dir = process.env.TEAMUP_DURABLE_DRAFTS_SHOTS ?? info.outputPath("shots");
        await page.screenshot({path: `${dir}/${name}-${s.w}-${scheme}.png`});
      }
    }
  };
  await shoot("files-note", files);
  // May-have-been-sent note: rewrite the stored draft with sending: true.
  await page.evaluate(() => {
    for (let i = 0; i < localStorage.length; i++) {
      const k = localStorage.key(i)!;
      if (!k.includes('"draft"')) continue;
      const v = JSON.parse(localStorage.getItem(k)!); v.sending = true; v.files = []; localStorage.setItem(k, JSON.stringify(v));
    }
  });
  await page.setViewportSize({width: 1280, height: 900});
  await page.reload();
  await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
  await select(page, "alpha");
  const sent = status(page, "may already have been sent");
  await expect(sent).toBeVisible();
  await shoot("sent-note", sent);
});
