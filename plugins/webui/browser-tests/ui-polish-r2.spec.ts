import {openPaired} from "./auth-helpers";
import {expect, test, type Page} from "@playwright/test";
import {clearDefaultRecipients} from "./composer-helpers";
import {memberCard, openMemberCard, personRow} from "./member-card-helpers";

// UI polish round 2 (owner feedback, 2026-10-21): the contract's C-IDs, one block each.
const mock = "http://127.0.0.1:4179";
const worker = "opencode-worker a1b2c3";

async function load(page: Page) {
  await openPaired(page);
  await expect(page.getByRole("status").filter({hasText: "Connected"})).toBeVisible();
  if (page.viewportSize()!.width < 600) await page.getByRole("button", {name: "Members", exact: true}).click();
}

test.beforeEach(async ({request}) => {
  await request.post(`${mock}/test/reset`);
  await request.post(`${mock}/test/seed-demo`);
});
test.afterAll(async ({request}) => { await request.post(`${mock}/test/reset`); });

test("C-1: the member card's footer is one button, Conversation, at the right (full width on a phone sheet)", async ({page}) => {
  await load(page);
  const card = await openMemberCard(page, personRow(page, worker));
  const footer = card.locator(".member-card-footer");
  await expect(footer).toBeVisible();
  const buttons = footer.getByRole("button");
  await expect(buttons).toHaveCount(1);
  await expect(buttons.first()).toHaveText("Conversation");
  await expect(card.getByRole("button", {name: "More actions"})).toHaveCount(0);
  const box = (await buttons.first().boundingBox())!;
  const area = (await footer.boundingBox())!;
  // Vertically centred in the footer, with no extra margin above it (amendment A1).
  expect(Math.abs((box.y - area.y) - ((area.y + area.height) - (box.y + box.height)))).toBeLessThanOrEqual(1);
  if (page.viewportSize()!.width < 600) {
    expect(Math.abs(box.x - area.x)).toBeLessThanOrEqual(1);
    expect(Math.abs(box.width - area.width)).toBeLessThanOrEqual(1);
  } else {
    expect(Math.abs((box.x + box.width) - (area.x + area.width))).toBeLessThanOrEqual(1);
    expect(box.width).toBeLessThan(area.width / 2);
  }
});

test("C-2: every recipient picker row's content starts at the row's left padding, including Everyone and the group rows", async ({page}) => {
  await load(page);
  // Clear the default recipients so the picker offers Everyone and the members.
  if (page.viewportSize()!.width < 600) await page.keyboard.press("Escape");
  await clearDefaultRecipients(page);
  await page.getByRole("button", {name: "Add recipient", exact: true}).click();
  const picker = page.getByRole("dialog", {name: "Add recipient", exact: true});
  const rows = picker.locator(".recipient-choices button[data-recipient-id]");
  await expect(rows.first()).toBeVisible();
  expect(await rows.count()).toBeGreaterThan(2);
  const offsets = await rows.evaluateAll((buttons) => buttons.map((button) => {
    const style = getComputedStyle(button), box = button.getBoundingClientRect();
    const content = box.left + parseFloat(style.paddingLeft) + parseFloat(style.borderLeftWidth);
    const first = button.firstElementChild ?? button;
    let left = first.getBoundingClientRect().left;
    if (!button.firstElementChild) { const range = document.createRange(); range.selectNodeContents(button); left = range.getBoundingClientRect().left; }
    return {id: (button as HTMLElement).dataset.recipientId, drift: Math.round((left - content) * 10) / 10};
  }));
  for (const row of offsets) expect(Math.abs(row.drift), `row ${row.id}`).toBeLessThanOrEqual(1);
  expect(offsets.some((row) => row.id === "*")).toBe(true);
});
