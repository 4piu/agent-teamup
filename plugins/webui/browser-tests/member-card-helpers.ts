import {expect, type Locator, type Page} from "@playwright/test";

export const personRow = (page: Page, name: string) => page.locator("#roster-panel .person").filter({has: page.locator(".person-name", {hasText: name})});
export const memberCard = (page: Page) => page.locator(".member-card:not([data-ui-exit] *), .member-sheet:not([data-ui-exit] *)");

/** Opens a member's profile card the way the device does it: hover with a pointer, a tap on touch. */
export async function openMemberCard(page: Page, row: Locator): Promise<Locator> {
  const trigger = row.locator(".member-avatar-button");
  // Below 640 px the card is a sheet, which a tap or click opens; above it, hover opens a popover.
  if (page.viewportSize()!.width < 640) await trigger.click(); else if (await page.evaluate(() => matchMedia("(hover: none)").matches)) await trigger.tap(); else {
    // Escape leaves the pointer over the old trigger. Re-enter it deliberately.
    await page.mouse.move(0, 0);
    await trigger.hover();
  }
  await expect(memberCard(page)).toBeVisible();
  if (page.viewportSize()!.width >= 640) await expect(memberCard(page)).toHaveAttribute("data-side", /./);
  return memberCard(page);
}

export async function closeMemberCard(page: Page) {
  await page.keyboard.press("Escape");
  await expect(memberCard(page)).toHaveCount(0);
}

/** CP-2 / CP-6: settings open from their value; member details from the row menu. */
export async function cardEdit(page: Page, name: string, label: "Change model" | "Change auto-compact limit" | "Edit details") {
  if (label === "Edit details") {
    // Pointer-only row actions are revealed by entering their row (AT-369).
    if (await page.evaluate(() => matchMedia("(hover: hover)").matches)) await personRow(page, name).hover();
    await personRow(page, name).getByRole("button", {name: `Actions for ${name}`, exact: true}).click();
    await page.getByRole("menuitem", {name: label, exact: true}).click();
  } else {
    const card = await openMemberCard(page, personRow(page, name));
    await card.getByRole("button", {name: label === "Change model" ? /^Model: / : /^Auto-compact: /}).click();
  }
}
