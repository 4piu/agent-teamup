import {expect, type Locator} from "@playwright/test";

// AT-365 ST-7: sorting is now a named icon button and checked menu choices.
export async function openAttachmentSort(list: Locator) {
  await list.getByRole("button", {name: /^Sort: (Largest first|Newest first)$/}).click();
  const choices = list.page().getByRole("menuitemradio");
  await expect(choices).toHaveText(["Largest first", "Newest first"]);
  return choices;
}
export async function newestAttachments(list: Locator) {
  const choices = await openAttachmentSort(list);
  await choices.filter({hasText: /^Newest first$/}).click();
  await expect(list.getByRole("button", {name: "Sort: Newest first", exact: true})).toBeVisible();
  await expect(choices.filter({hasText: /^Newest first$/})).toHaveAttribute("aria-checked", "true");
  // A radio menu can stay open after selection; dismiss it before using the list.
  await list.page().keyboard.press("Escape");
  await expect(list.page().getByRole("menu")).not.toBeVisible();
}
