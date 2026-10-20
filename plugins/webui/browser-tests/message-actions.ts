import {expect, type Locator, type Page} from "@playwright/test";

/** Whether this device cannot hover: there a message's actions are one overflow button (contract UI-2 §1). */
export const touchDevice = (page: Page) => page.evaluate(() => matchMedia("(hover: none)").matches);

export type MessageAction = "Reply" | "Reply all" | "Add reaction" | "Copy text";
const direct: Record<MessageAction, string> = {Reply: "Reply", "Reply all": "Reply all", "Add reaction": "Add reaction", "Copy text": "Copy message"};

/** The control that carries a message action on this device: the row's own button with a pointer, the overflow button on touch. */
export async function actionControl(page: Page, row: Locator, action: MessageAction): Promise<Locator> {
  if (await touchDevice(page)) return row.getByRole("button", {name: "Message actions", exact: true});
  await row.hover();
  return row.getByRole("button", {name: direct[action], exact: true});
}

/** Performs a message action the way the device offers it: the button on hover, the sheet item on touch. */
export async function messageAction(page: Page, row: Locator, action: MessageAction): Promise<void> {
  if (await touchDevice(page)) {
    await row.getByRole("button", {name: "Message actions", exact: true}).click();
    // Below 640 px the actions are a bottom sheet, above it a menu; either way the item is named for the action.
    const item = page.locator('[role="menuitem"], dialog[open] .ui-sheet-action').filter({hasText: new RegExp(`^${action}$`)});
    await expect(item).toBeVisible();
    await item.click();
    return;
  }
  await row.hover();
  await row.getByRole("button", {name: direct[action], exact: true}).click();
}

/** A message's receipts are one "Seen by" trigger (contract UI-2 §2); it opens the names with Read or Seen and the time. */
export const receiptsTrigger = (row: Locator) => row.getByRole("button", {name: /^Seen by/});
export async function receiptList(page: Page, row: Locator): Promise<Locator> {
  await receiptsTrigger(row).click();
  const list = page.locator(".receipt-list:visible");
  await expect(list).toBeVisible();
  return list;
}
