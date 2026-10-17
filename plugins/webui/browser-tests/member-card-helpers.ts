import {expect, type Locator, type Page} from "@playwright/test";

export const personRow = (page: Page, name: string) => page.locator("#roster-panel .person").filter({hasText: name});
export const memberCard = (page: Page) => page.locator(".member-card");

/** Opens a member's profile card the way the device does it: hover with a pointer, a tap on touch. */
export async function openMemberCard(page: Page, row: Locator): Promise<Locator> {
  const trigger = row.locator(".member-avatar-button");
  if (await page.evaluate(() => matchMedia("(hover: none)").matches)) await trigger.tap(); else await trigger.hover();
  await expect(memberCard(page)).toBeVisible();
  await expect(memberCard(page)).toHaveAttribute("data-placed", "true");
  return memberCard(page);
}

export async function closeMemberCard(page: Page) {
  await page.keyboard.press("Escape");
  await expect(memberCard(page)).toHaveCount(0);
}
