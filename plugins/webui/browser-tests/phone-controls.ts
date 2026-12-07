import {expect, type Locator, type Page} from "@playwright/test";

export const compactPhone = (page: Page) => page.viewportSize()!.width <= 640;

/** Follow the specified phone entry points; wider windows retain their existing controls. */
export async function openSettings(page: Page) {
  const settingsName = /^Settings(?:, update available)?$/;
  if (compactPhone(page)) {
    await page.getByRole("button", {name: /^More(?:, update available)?$/}).click();
    await page.getByRole("menuitem", {name: settingsName}).click();
  } else await page.getByRole("button", {name: settingsName}).click();
  await expect(page.getByRole("dialog", {name: "Settings", exact: true})).toBeVisible();
}

export async function openPhoneSearch(page: Page) {
  if (compactPhone(page) && !await page.getByRole("combobox", {name: "Search messages", exact: true}).isVisible())
    await page.getByRole("button", {name: "Search", exact: true}).click();
}

/** Toggle a choice through the painted mark a person taps; coarse-pointer pages give that point to its label's 44px tap area. */
export async function toggleChoiceAtPaintedCenter(page: Page, choice: Locator) {
  if (!compactPhone(page)) { await choice.click(); return; }
  await choice.evaluate(async input => {
    const surface = input.closest("dialog") ?? input;
    await Promise.all(surface.getAnimations().map(animation => animation.finished.catch(() => undefined)));
  });
  const box = await choice.boundingBox();
  expect(box, "the painted choice mark is visible").not.toBeNull();
  const label = choice.locator("xpath=ancestor::label[1]");
  const labelBox = await label.boundingBox();
  expect(labelBox, "the choice's label tap area is visible").not.toBeNull();
  await label.tap({position: {
    x: box!.x + box!.width / 2 - labelBox!.x,
    y: box!.y + box!.height / 2 - labelBox!.y,
  }});
}
