import {expect, type Locator, type Page} from "@playwright/test";

// Scope each action to the row with the matching displayed browser name.
export function trustedBrowserRow(page: Page, name: string): Locator {
  return page.locator(".trusted-browser-list > li").filter({has: page.getByText(name, {exact: true})});
}
export async function beginBrowserRename(page: Page, name: string): Promise<Locator> {
  await trustedBrowserRow(page, name).getByRole("button", {name: `Rename ${name}`, exact: true}).click();
  const input = page.getByRole("textbox", {name: `Name for ${name}`, exact: true});
  await expect(input).toBeFocused();
  return input;
}
export async function chooseBrowserExpiry(page: Page, name: string, days: string): Promise<void> {
  await trustedBrowserRow(page, name).getByRole("button", {name: `Automatic revocation for ${name}`, exact: true}).click();
  const popover = page.locator(".ui-popover").filter({has: page.getByRole("switch", {name: "Automatically revoke if inactive", exact: true})}).last();
  const enabled = popover.getByRole("switch", {name: "Automatically revoke if inactive", exact: true});
  if (days === "never") {
    if (await enabled.isChecked()) await enabled.click();
  } else {
    if (!await enabled.isChecked()) await enabled.click();
    await popover.getByRole("combobox", {name: "After", exact: true}).selectOption(days);
  }
  // Close only this popover. A page-level Escape can also close the Settings
  // dialog before its bounds and accessibility checks run.
  await trustedBrowserRow(page, name).getByRole("button", {name: `Automatic revocation for ${name}`, exact: true}).click();
  await expect(popover).toHaveCount(0);
}
// The menu has no selected-value control. Check the same exact saved value at
// the fixture's public document seam, and its user-visible expiry on the row.
export async function expectBrowserExpiry(page: Page, name: string, days: string): Promise<void> {
  const mock = `http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}`;
  await expect.poll(async () => {
    const response = await page.request.get(`${mock}/test/auth?prefix=${encodeURIComponent("/test-launch/")}`);
    const state = await response.json();
    const client = state.view.clients.find((client: {name: string}) => client.name === name);
    return client ? client.expire_after_days == null ? "never" : String(client.expire_after_days) : "missing";
  }, {timeout: 15_000}).toBe(days);
  await expect(trustedBrowserRow(page, name).locator(".trusted-browser-times")).toContainText(days === "never" ? "Not revoked automatically" : `Revoked after ${days} day${days === "1" ? "" : "s"} inactive`);
}
