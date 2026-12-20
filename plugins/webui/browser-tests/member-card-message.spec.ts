import {composerSelection, expectComposerText} from "./composer-editor-helpers";
import {createHash} from "node:crypto";
import {fileURLToPath} from "node:url";
import {openPaired, expectPageConnected} from "./auth-helpers";
import AxeBuilder from "./axe";
import {expectLayoutBounds} from "./bounds";
import {clearDefaultRecipients, chooseRecipient} from "./composer-helpers";
import {expect, test, type Locator, type Page, type TestInfo} from "./csp-test";
import {closeMemberCard, memberCard, openMemberCard, personRow} from "./member-card-helpers";
import {mock} from "./worker-fixture";

import {WorkerviewRoom} from "./workerview-fixture";

const targets = [
  {id: "mem_worker1", name: "opencode-worker a1b2c3", conversation: true},
  {id: "human_peer", name: "Reviewer", conversation: false},
];
const prior = ["Claude 98d7fe32", "Codex 01a0b89d"];
const draftText = "Draft for the member on this card";
const fileText = "Draft attachment from the channel";
const expectedFile = {
  file_name: "notes.txt",
  size_bytes: Buffer.byteLength(fileText),
  sha256: createHash("sha256").update(fileText).digest("hex"),
};

function messageActions(card: Locator) {
  return card.getByRole("button", {name: /^Message(?: |$)/})
    .or(card.locator("button").filter({hasText: /^\s*Message\s*$/}));
}

async function audit(page: Page, scope: Locator, info: TestInfo, stage: string) {
  await expect.poll(() => scope.evaluate(element => (
    Number(getComputedStyle(element).opacity) === 1 &&
    !element.getAnimations().some(animation => animation.pending || animation.playState === "running")
  ))).toBe(true);
  await expectLayoutBounds(page, info, stage);
  const result = await new AxeBuilder({page}).withTags(["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa"]).analyze();
  expect(result.violations, stage).toEqual([]);
  await page.screenshot({path: info.outputPath(`${stage}.png`)});
}

async function expectFootRow(foot: Locator, withConversation: boolean) {
  const buttons = foot.getByRole("button");
  await expect(buttons).toHaveText(withConversation ? ["Conversation", "Message"] : ["Message"]);
  const layout = await foot.evaluate(element => {
    const footBox = element.getBoundingClientRect();
    const probe = document.createElement("div");
    probe.style.cssText = "position:fixed;visibility:hidden;width:var(--space-2);";
    element.append(probe);
    const expectedGap = probe.getBoundingClientRect().width;
    probe.remove();
    const buttons = [...element.querySelectorAll("button")];
    const boxes = buttons.map(button => button.getBoundingClientRect());
    const textFits = buttons.every(button => {
      const range = document.createRange();
      range.selectNodeContents(button);
      const text = range.getBoundingClientRect();
      const box = button.getBoundingClientRect();
      return range.getClientRects().length === 1 && text.left >= box.left && text.right <= box.right;
    });
    return {
      textFits,
      allInside: boxes.every(box => box.left >= footBox.left - 1 && box.right <= footBox.right + 1),
      start: boxes[0].left - footBox.left,
      verticalDrift: Math.abs(boxes.at(-1)!.top - boxes[0].top),
      gapError: boxes.length === 2 ? Math.abs(boxes[1].left - boxes[0].right - expectedGap) : 0,
    };
  });
  expect(layout.textFits).toBe(true);
  expect(layout.allInside).toBe(true);
  expect(Math.abs(layout.start)).toBeLessThanOrEqual(1);
  expect(layout.verticalDrift).toBeLessThanOrEqual(1);
  expect(layout.gapError).toBeLessThanOrEqual(1);
}

for (const width of [1440, 900, 390]) {
  const phone = width === 390;
  test.describe(`addressing from a member card at ${width}px`, () => {
    test.use({viewport: {width, height: phone ? 844 : 900}, isMobile: phone, hasTouch: phone});
    for (const theme of ["light", "dark"] as const) {
      test.describe(theme, () => {
        test.use({colorScheme: theme});
        for (const target of targets) {
          test(`send the preserved draft to ${target.name} alone`, async ({page, request}, info) => {
            test.skip(info.project.name === "phone", "the case supplies its own viewport and input");
            expect((await request.post(`${mock}/test/reset`)).ok()).toBe(true);
            expect((await request.post(`${mock}/test/seed-demo`)).ok()).toBe(true);
            await openPaired(page);
            await expectPageConnected(page);
            await page.evaluate(value => { document.documentElement.dataset.theme = value; }, theme);
            await expect(page.locator("#messages-heading")).toHaveText("# global");

            await clearDefaultRecipients(page);
            const picker = page.getByRole("dialog", {name: "Add recipient", exact: true});
            const add = page.getByRole("button", {name: "Add recipient", exact: true});
            await add.click();
            await expect(picker.locator(`[data-recipient-id="${target.id}"]`)).toHaveText(target.name);
            await picker.getByRole("textbox", {name: "Find recipient", exact: true}).press("Escape");
            for (const label of prior) await chooseRecipient(page, {label});
            const chips = page.locator(".recipient-chips li > span");
            await expect(chips).toHaveText(prior);

            const composer = page.getByRole("textbox", {name: "Message", exact: true});
            await composer.fill(draftText);
            await composer.press("Home");
            await page.getByLabel("Choose attachments", {exact: true}).setInputFiles({
              name: "notes.txt", mimeType: "text/plain", buffer: Buffer.from(fileText),
            });
            const attachment = page.getByRole("button", {name: "Remove draft attachment notes.txt", exact: true});
            await expect(attachment).toBeVisible();
            if (phone) await page.getByRole("button", {name: "Members", exact: true}).click();
            const card = await openMemberCard(page, personRow(page, target.name));
            await expect(card).toContainClass(phone ? "member-sheet" : "member-card");
            const foot = card.locator(".member-card-footer");
            await expect(foot).toHaveCount(1);
            const message = foot.getByRole("button", {name: `Message ${target.name}`, exact: true});
            await expect(message).toHaveText("Message");
            await expectFootRow(foot, target.conversation);
            await audit(page, card, info, "member-card");

            await message.click();
            await expect(memberCard(page)).toHaveCount(0);
            await expect(chips).toHaveText([target.name]);
            await expectComposerText(composer, draftText);
            await expect(attachment).toBeVisible();
            await expect(composer).toBeFocused();
            await expect.poll(() => composerSelection(composer)).toEqual([draftText.length, draftText.length]);

            const attempts = async () => (await request.get(`${mock}/test/message-attempts`)).json();
            expect(await attempts()).toMatchObject({admissions: 0, attempts: []});
            await audit(page, page.locator(".composer"), info, "addressed-composer");
            const send = page.getByRole("button", {name: "Send message", exact: true});
            await expect(send).toBeEnabled();
            await send.click();
            await expect.poll(attempts).toMatchObject({
              admissions: 1,
              attempts: [{body: {channel_id: "chn_global", recipient_member_ids: [target.id], content: {text: draftText}},
                files: [expectedFile]}],
            });

            // A phone's virtual list can stay in history after admission. Open its latest window to read the sent row.
            if (phone) {
              const latest = page.getByRole("button", {name: /^Jump to latest/});
              await expect.poll(async () => {
                if (await latest.isVisible()) await latest.click();
                return page.locator('[data-message-id="msg_upload_1"]').isVisible();
              }).toBe(true);
            }
            const sent = page.locator('[data-message-id="msg_upload_1"]');
            await expect(sent).toContainText(draftText);
            await expect(sent).toContainText("notes.txt");
            await sent.locator(".sender-button").click();
            const viewerCard = memberCard(page);
            await expect(viewerCard).toBeVisible();
            await expect(viewerCard.locator(".member-card-name")).toHaveText("Owner");
            await expect(messageActions(viewerCard)).toHaveCount(0);
            await closeMemberCard(page);

            if (phone) await page.getByRole("button", {name: "Channels", exact: true}).click();
            await page.getByRole("button", {name: /^Questions/}).click();
            await expect(page.locator("#messages-heading")).toHaveText("Questions");
            await expect(composer).toHaveCount(0);
            if (phone) await page.getByRole("button", {name: "Members", exact: true}).click();
            const withoutComposer = await openMemberCard(page, personRow(page, target.name));
            await expect(messageActions(withoutComposer)).toHaveCount(0);
          });
        }
      });
    }
  });
}

test("the scratch room admits the addressed draft with its file", async ({page}, info) => {
  test.skip(info.project.name !== "desktop", "the wire journey uses the desktop route");
  test.setTimeout(120_000);
  const plugin = fileURLToPath(new URL("../", import.meta.url));
  const room = new WorkerviewRoom("card-message", plugin);
  try {
    await room.setup(plugin);
    const first = await room.create("First recipient");
    const second = await room.create("Second recipient");
    const target = await room.create("Card recipient");
    await room.load(page);
    await expect(page.locator("#messages-heading")).toHaveText("# global");
    await clearDefaultRecipients(page);
    for (const worker of [first, second]) await chooseRecipient(page, worker.member);
    const chips = page.locator(".recipient-chips li > span");
    await expect(chips).toHaveText([first.name, second.name]);

    const composer = page.getByRole("textbox", {name: "Message", exact: true});
    await composer.fill(draftText);
    await page.getByLabel("Choose attachments", {exact: true}).setInputFiles({
      name: "notes.txt", mimeType: "text/plain", buffer: Buffer.from(fileText),
    });
    const posts: string[] = [];
    page.on("request", request => {
      if (request.method() === "POST" && new URL(request.url()).pathname.endsWith("/api/v1/messages")) posts.push(request.url());
    });
    const card = await openMemberCard(page, personRow(page, target.name));
    await card.getByRole("button", {name: `Message ${target.name}`, exact: true}).click();
    await expect(chips).toHaveText([target.name]);
    await expectComposerText(composer, draftText);
    await expect(page.getByRole("button", {name: "Remove draft attachment notes.txt", exact: true})).toBeVisible();
    await expect(composer).toBeFocused();
    expect(posts).toHaveLength(0);

    const admission = page.waitForResponse(response => (
      response.request().method() === "POST" && new URL(response.url()).pathname.endsWith("/api/v1/messages")
    ));
    await page.getByRole("button", {name: "Send message", exact: true}).click();
    const response = await admission;
    expect(response.status()).toBe(201);
    const {message} = await response.json();
    expect(message).toMatchObject({
      recipient_member_ids: [target.member],
      content: {text: draftText},
      attachments: [expectedFile],
    });
    const sent = page.locator(`[data-message-id="${message.id}"]`);
    await expect(sent).toContainText(draftText);
    await expect(sent).toContainText("notes.txt");
    expect(posts).toHaveLength(1);
  } finally {
    await room.cleanup();
  }
});
