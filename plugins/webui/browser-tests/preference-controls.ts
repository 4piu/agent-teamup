import {setChoiceByHit} from "./choice-hit";
import {expect, type Locator, type Page} from "@playwright/test";

/** Frequent toggles live only in the app bar, on desktop and phone. */
export async function togglePreference(page: Page, kind: "notifications" | "sound") {
  const quick = page.getByRole("button", {name: kind === "sound" ? "Message sound" : "Notifications", exact: true, includeHidden: true});
  await quick.click();
}

/** Opens Settings → Room, the only settings tab that shows and edits the room name. */
export async function openProjectRename(page: Page) {
  const panel = page.getByRole("dialog", {name: "Settings", exact: true});
  if (!await panel.isVisible()) await page.getByRole("button", {name: "Settings", exact: true}).click();
  await panel.getByRole("tab", {name: "Room", exact: true}).click();
  await expect(panel.getByRole("tab", {name: "Room", exact: true})).toHaveAttribute("aria-selected", "true");
  await expect(panel.getByText("Change it with: teamup config set display_name <name>", {exact:true})).toHaveCount(0);
  return panel;
}

export async function cycleTheme(page: Page) {
  await page.getByRole("button", {name: "Settings", exact: true}).click();
  const panel = page.getByRole("dialog", {name: "Settings", exact: true});
  const labels = ["System", "Light", "Dark"];
  for (let index = 0; index < labels.length; index++) {
    if (await panel.getByRole("radio", {name: labels[index], exact: true}).isChecked()) {
      await setChoiceByHit(panel.getByRole("radio", {name: labels[(index + 1) % labels.length], exact: true})); break;
    }
  }
  await panel.getByRole("button", {name: "Close", exact: true}).click();
}

export async function chooseStatus(page: Page, control: Locator, choice: "available" | "busy" | "away") {
  // The profile is inside the Channels drawer on phone.
  if (!await control.isVisible() && await page.getByRole("button", {name: "Channels", exact: true}).isVisible())
    await page.getByRole("button", {name: "Channels", exact: true}).click();
  await control.click();
  const label = choice[0].toUpperCase() + choice.slice(1);
  await page.getByRole("dialog", {name: "Choose your status", exact: true}).getByRole("button", {name: label, exact: true}).click();
  await expect(control).toHaveAttribute("data-status", choice);
}
