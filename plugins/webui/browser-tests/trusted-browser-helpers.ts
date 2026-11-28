import {expect, type Locator, type Page} from "@playwright/test";

// ST-6 gives each row generic actions; scope them by its displayed browser name.
export function trustedBrowserRow(page: Page, name: string): Locator {
  return page.locator(".trusted-browser-list > li").filter({has: page.getByText(name, {exact: true})});
}
export async function beginBrowserRename(page: Page, name: string): Promise<Locator> {
  await trustedBrowserRow(page, name).getByRole("button", {name: "Rename", exact: true}).click();
  const input = page.getByRole("textbox", {name: `Name for ${name}`, exact: true});
  await expect(input).toBeFocused();
  return input;
}
export async function chooseBrowserExpiry(page: Page, name: string, days: string): Promise<void> {
  await trustedBrowserRow(page, name).getByRole("button", {name: "Expiry", exact: true}).click();
  const label = days === "never" ? "Never" : `After ${days} day${days === "1" ? "" : "s"}`;
  await page.getByRole("menuitem", {name: label, exact: true}).click();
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
  await expect(trustedBrowserRow(page, name).locator(".trusted-browser-times")).toContainText(days === "never" ? "Never expires" : "Expires ");
}
