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
    const item = page.locator('[role="menu"][data-open] [role="menuitem"], dialog[open][data-open] .ui-sheet-action').filter({hasText: new RegExp(`^${action}$`)});
    await expect(item).toBeVisible();
    await item.click();
    return;
  }
  await row.hover();
  await row.getByRole("button", {name: direct[action], exact: true}).click();
}

/** A message's receipts are one "Seen by" trigger (contract UI-2 §2); it opens the names with Read or Seen and the time. */
export const receiptsTrigger = (row: Locator) => row.getByRole("button", {name: /^(Seen by|Sent)/});
export async function receiptList(page: Page, row: Locator): Promise<Locator> {
  await receiptsTrigger(row).click();
  const list = page.locator(".receipt-list:visible");
  await expect(list).toBeVisible();
  return list;
}

/**
 * A channel row's menu (AT-319 TD-3, TD-4): the row's own ⋯ (shown on hover or focus with a pointer, and on touch for the open
 * channel's row only); on touch every other row opens it by a right-click at the row, as a long press does. `label` is the row's
 * own name, such as "# ops". Returns the open menu.
 */
export async function openRowMenu(page: Page, row: Locator, label: string): Promise<Locator> {
  const trigger = row.getByRole("button", {name: `Actions for ${label}`, exact: true});
  if (!await touchDevice(page)) { await row.hover(); await trigger.click(); }
  else if (await trigger.isVisible()) await trigger.click();
  else { const box = (await row.boundingBox())!; await row.click({button: "right", position: {x: Math.min(80, box.width / 2), y: box.height / 2}}); }
  const menu = page.locator("[role=menu][data-open]");
  await expect(menu).toBeVisible();
  return menu;
}
export async function openChannelDetails(page: Page, row: Locator, label: string): Promise<void> {
  const menu = await openRowMenu(page, row, label);
  await menu.getByRole("menuitem", {name: /^(Edit channel|Channel details)$/}).click();
}
