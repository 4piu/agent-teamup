import {expect, type Page, type Locator} from "@playwright/test";

export const changed = "Changed elsewhere. Your edit is kept. Reload to see the new value.";
export const failure = "The room had a problem with this. Try again; if it keeps happening, restart the room.";
export async function settings(page: Page) {
  const dialog = page.getByRole("dialog", {name: "Settings", exact: true});
  if (!await dialog.isVisible()) await page.getByRole("button", {name: "Settings", exact: true}).click();
  await expect(dialog).toBeVisible();
  return dialog;
}
// Locate the smallest semantic field container with its own Save, by the published key.
// No implementation class or developer-authored test seam is required.
export function entry(panel: Locator, key: string): Locator {
  return panel.locator('form, fieldset, [role="group"]').filter({has: panel.page().getByText(key, {exact: true})})
    .filter({has: panel.page().getByRole("button", {name: "Save", exact: true})}).last();
}
export function input(row: Locator, value: unknown) {
  return typeof value === "boolean" ? row.getByRole("switch") : typeof value === "number" ? row.getByRole("spinbutton") : row.getByRole("textbox");
}
export async function draft(row: Locator, value: unknown) {
  const control = input(row, value);
  if (typeof value === "boolean") await control.setChecked(value);
  else await control.fill(value === null ? "" : String(value));
  return control;
}
export async function profile(page: Page) {
  const toggle = page.getByRole("button", {name: "Channels", exact: true});
  if (page.viewportSize()!.width < 600 && await toggle.getAttribute("aria-expanded") !== "true") await toggle.click();
  const button = page.getByRole("button", {name: "Your status", exact: true});
  await button.click();
  return page.getByRole("dialog", {name: "Choose your status", exact: true});
}
export async function fit(panel: Locator) {
  expect(await panel.evaluate(el => el.scrollWidth <= el.clientWidth + 1), "AGENTS §5: no clipped horizontal content").toBe(true);
  const box = await panel.boundingBox();
  expect(box!.x).toBeGreaterThanOrEqual(0);
  expect(box!.x + box!.width).toBeLessThanOrEqual(panel.page().viewportSize()!.width + 1);
}
