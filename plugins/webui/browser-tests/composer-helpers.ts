import type {Page} from "@playwright/test";

/** Give a test that asserts the initial audience an explicit browser preference. */
export async function defaultEveryone(page: Page) {
  await page.addInitScript(() => localStorage.setItem('teamup.webui.v1:["prj_browser_test","/test-launch/","recipient-default"]', '"everyone"'));
}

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

export async function chooseRecipient(page: Page, choice: string | {label: string}, keyboard = false) {
  const trigger = page.getByRole("button", {name: "Add recipient", exact: true});
  if (keyboard) await trigger.press("Enter"); else await trigger.click();
  const dialog = page.getByRole("dialog", {name: "Add recipient", exact: true});
  const button = typeof choice === "string" ? dialog.locator(`[data-recipient-id="${choice}"]`)
    : dialog.getByRole("button", {name: choice.label, exact: true});
  if (keyboard) {await button.focus();await button.press("Enter");} else await button.click();
}
