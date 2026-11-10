import {expect, type Page, type Locator} from "@playwright/test";

export const changed = "Changed elsewhere. Your edit is kept. Reload to see the new value.";
export const failure = "The room had a problem with this. Try again; if it keeps happening, restart the room.";
export async function settings(page: Page) {
  const dialog = page.getByRole("dialog", {name: "Settings", exact: true});
  if (!await dialog.isVisible()) await page.getByRole("button", {name: "Settings", exact: true}).click();
  await expect(dialog).toBeVisible();
  return dialog;
}
// FormRow owns its label/help and wraps the inner save form; keep this locator
// stable while Save changes its accessible name to Saving….
export function entry(panel: Locator, key: string): Locator {
  return panel.locator(".ui-form-row").filter({has: panel.page().getByText(key, {exact: true})});
}
// R-17 changes pairing to Pair browser; leave earlier-slice auth helpers intact.
export async function pairW1W2FromTerminal(page: Page, entryURL: string, terminalOutput: () => string) {
  await page.goto(entryURL);
  const code = page.getByRole("textbox", {name: "Enter code", exact: true});
  if (await code.isVisible()) {
    const codes = [...terminalOutput().matchAll(/\b([0-9A-HJKMNP-TV-Z]{4}-[0-9A-HJKMNP-TV-Z]{4})\b/g)];
    if (!codes.length) throw new Error("The disposable launcher did not print a pairing code.");
    await code.fill(codes.at(-1)![1]);
    await page.getByRole("button", {name: "Pair browser", exact: true}).click();
    await page.getByRole("textbox", {name: "Browser name", exact: true}).fill("Disposable browser");
    await page.getByRole("button", {name: "Save and continue", exact: true}).click();
  }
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

// SETRELOAD F-3: real browser tab activation, without a fabricated DOM event.
export async function refreshSettingsFromTabActivation(page: Page) {
  const away = await page.context().newPage();
  try {
    await away.goto("about:blank");
    await away.bringToFront();
    await expect.poll(() => page.evaluate(() => document.visibilityState)).toBe("hidden");
    const read = page.waitForResponse(r => new URL(r.url()).pathname.endsWith("/api/v1/config") && r.request().method() === "GET");
    await page.bringToFront();
    expect((await read).status(), "F-3: tab activation reads the real configuration").toBe(200);
  } finally { await away.close(); }
}
