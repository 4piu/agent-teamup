import type {Page} from "@playwright/test";

// Explicit addressing tests clear the initial draft's recipients first;
// new drafts now start with everyone in the channel rather than nobody.
export async function clearDefaultRecipients(page: Page) {
  const all = page.getByRole("button", {name: /^Remove everyone in # /});
  if (await all.count()) await all.click();
  else {
    const buttons = page.locator(".recipient-chips").getByRole("button");
    while (await buttons.count()) await buttons.first().click();
  }
}
