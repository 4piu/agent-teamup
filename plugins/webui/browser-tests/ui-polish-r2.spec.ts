import {openPaired} from "./auth-helpers";
import {expect, test, type Page} from "@playwright/test";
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
