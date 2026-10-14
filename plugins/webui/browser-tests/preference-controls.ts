import {expect, type Locator, type Page} from "@playwright/test";

/** Quick actions on desktop, the same choices in General on phones. */
export async function togglePreference(page: Page, kind: "notifications" | "sound") {
  const quick = page.getByRole("button", {name: kind === "sound" ? "Message sound" : "Notifications", exact: true, includeHidden: true});
  if (await quick.isVisible()) { await quick.click(); return; }
  const panel = page.getByRole("dialog", {name: "Settings", exact: true});
  const opened = !await panel.isVisible();
  if (opened) await page.getByRole("button", {name: "Settings", exact: true}).click();
  await panel.getByRole("checkbox", {name: kind === "sound" ? "Play a sound" : "Show a notification while this tab is in the background", exact: true}).click();
  if (opened) await panel.getByRole("button", {name: "Close", exact: true}).click();
}

export async function openProjectRename(page: Page) {
  const quick = page.locator(".project-name").getByRole("button", {name: "Rename project", exact: true, includeHidden: true});
  if (await quick.isVisible()) { await page.locator(".project-name").hover(); await quick.click(); }
  else {
    const panel = page.getByRole("dialog", {name: "Settings", exact: true});
    if (!await panel.isVisible()) await page.getByRole("button", {name: "Settings", exact: true}).click();
    await panel.getByRole("button", {name: "Rename project", exact: true}).click();
  }
  return page.getByRole("dialog", {name: "Rename project", exact: true});
}

export async function cycleTheme(page: Page) {
  const quick = page.getByRole("button", {name: /^Theme/, includeHidden: true});
  if (await quick.isVisible()) { await quick.click(); return; }
  await page.getByRole("button", {name: "Settings", exact: true}).click();
  const panel = page.getByRole("dialog", {name: "Settings", exact: true});
  const labels = ["Follow the system", "Light", "Dark"];
  for (let index = 0; index < labels.length; index++) {
    if (await panel.getByRole("radio", {name: labels[index], exact: true}).isChecked()) {
      await panel.getByRole("radio", {name: labels[(index + 1) % labels.length], exact: true}).check(); break;
    }
  }
  await panel.getByRole("button", {name: "Close", exact: true}).click();
}

export async function chooseStatus(page: Page, control: Locator, choice: "available" | "busy" | "away") {
  await control.click();
  const label = choice[0].toUpperCase() + choice.slice(1);
  await page.getByRole("dialog", {name: "Choose your status", exact: true}).getByRole("button", {name: label, exact: true}).click();
  await expect(control).toHaveAttribute("data-status", choice);
}
