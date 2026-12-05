import {statSync, writeFileSync} from "node:fs";
import {join} from "node:path";
import {openPaired, expectPageConnected} from "./auth-helpers";
import {memberCard, openMemberCard, personRow} from "./member-card-helpers";
import {readmeNow} from "./readme-room.mjs";
import {expect, test, type Page} from "./csp-test";

const mock = `http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}`;
const images = process.env.TEAMUP_README_IMAGES;
if (!images) throw new Error("TEAMUP_README_IMAGES must name the writable docs/images mount.");

test.describe.configure({mode: "serial"});

async function openScene(page: Page) {
  await page.clock.setFixedTime(new Date(readmeNow));
  await openPaired(page);
  await expectPageConnected(page);
  await expect(page.locator("#roster-panel .person")).toHaveCount(3);
  for (const name of ["Claude the Designer", "Codex the Developer", "Gemini the Tester"]) {
    await expect(personRow(page, name)).toBeVisible();
  }
  await expect(page.locator('[aria-label="Your profile"] strong')).toHaveText("Sam");
  await expect(page.locator('.channel-row[data-current="true"]')).toContainText("planning");
  for (const name of ["planning", "webui", "core", "ops"]) {
    await expect(page.locator(".channel-row .channel-label", {hasText: name})).toBeVisible();
  }
  await expect(page.locator('#message-scroller [data-message-id^="msg_readme_"]')).toHaveCount(6);
  await expect(page.locator('[data-message-id="msg_readme_03"]')).toContainText("Urgent");
  await expect(page.locator('[data-message-id="msg_readme_04"]')).toContainText("dark-mode-checklist.txt");
  await expect(page.locator('[data-message-id="msg_readme_04"]').getByRole("button", {name: /^👍, 2 reactions/})).toBeVisible();
  await expect(page.locator('[data-message-id="msg_readme_05"] .reply-deadline')).toContainText("Reply by");
  await expect(page.locator('[data-message-id="msg_readme_05"] footer')).toBeVisible();
  await page.locator("#message-scroller").evaluate(element => {
    element.scrollTop = 58;
  });
  await expect(page.locator('[data-message-id="msg_readme_01"]')).toContainText("Could we add dark mode");
  await expect(page.locator('[data-message-id="msg_readme_06"]')).toContainText("Fixing the toggle contrast now.");
}

function checkPNG(path: string) {
  expect(statSync(path).size, `${path} must be at most 400 KB`).toBeLessThanOrEqual(400 * 1024);
}

async function plainTopPadding(page: Page, png: Buffer, color: string) {
  const encoded = await page.evaluate(async ({source, color}) => {
    const raw = atob(source);
    const bytes = Uint8Array.from(raw, character => character.charCodeAt(0));
    const image = await createImageBitmap(new Blob([bytes], {type: "image/png"}));
    const canvas = new OffscreenCanvas(image.width, image.height);
    const context = canvas.getContext("2d");
    if (!context) throw new Error("The README crop canvas has no 2D context.");
    context.drawImage(image, 0, 0);
    context.fillStyle = color;
    context.fillRect(0, 0, image.width, 24);
    const output = new Uint8Array(await (await canvas.convertToBlob({type: "image/png"})).arrayBuffer());
    let result = "";
    for (let offset = 0; offset < output.length; offset += 8192) {
      result += String.fromCharCode(...output.subarray(offset, offset + 8192));
    }
    return btoa(result);
  }, {source: png.toString("base64"), color});
  return Buffer.from(encoded, "base64");
}

test("the command-line readme seed exposes the frozen scene", async ({page}) => {
  await openScene(page);
});

for (const theme of ["light", "dark"] as const) {
  test(`captures the README room and member card in ${theme}`, async ({page, request}) => {
    await expect(await request.post(`${mock}/test/reset`)).toBeOK();
    await expect(await request.post(`${mock}/test/seed-readme`)).toBeOK();
    await page.emulateMedia({colorScheme: theme});
    await openScene(page);

    const roomPath = join(images, `readme-room-${theme}.png`);
    await page.screenshot({path: roomPath, animations: "disabled"});
    checkPNG(roomPath);

    const card = await openMemberCard(page, personRow(page, "Codex the Developer"));
    await expect(card).toContainText("Codex 0.162.1");
    await expect(card).toContainText("gpt-6.1-sol");
    await expect(card).toContainText("medium");
    await expect(card.getByRole("meter")).toHaveCount(3);
    const box = await memberCard(page).boundingBox();
    if (!box) throw new Error("Codex member card has no rendered bounds.");
    expect(box.x).toBeGreaterThanOrEqual(24);
    expect(box.y).toBeGreaterThanOrEqual(24);
    const cardPath = join(images, `readme-card-${theme}.png`);
    const panelColor = await page.locator("#roster-panel").evaluate(element => getComputedStyle(element).backgroundColor);
    const cardWithPadding = await page.screenshot({
      animations: "disabled",
      clip: {x: box.x - 24, y: box.y - 24, width: box.width + 48, height: box.height + 48},
    });
    writeFileSync(cardPath, await plainTopPadding(page, cardWithPadding, panelColor));
    checkPNG(cardPath);
  });
}
