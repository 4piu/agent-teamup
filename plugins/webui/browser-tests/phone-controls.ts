import {expect, type Page} from "@playwright/test";

export const compactPhone = (page: Page) => page.viewportSize()!.width <= 640;

/** Follow the specified phone entry points; wider windows retain their existing controls. */
export async function openSettings(page: Page) {
  if (compactPhone(page)) {
    await page.getByRole("button", {name: "More", exact: true}).click();
    await page.getByRole("menuitem", {name: "Settings", exact: true}).click();
  } else await page.getByRole("button", {name: "Settings", exact: true}).click();
  await expect(page.getByRole("dialog", {name: "Settings", exact: true})).toBeVisible();
}

export async function openPhoneSearch(page: Page) {
  if (compactPhone(page) && !await page.getByRole("combobox", {name: "Search messages", exact: true}).isVisible())
    await page.getByRole("button", {name: "Search", exact: true}).click();
}
