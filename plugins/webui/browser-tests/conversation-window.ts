import {expect, type Page} from "./csp-test";

export const conversationList = (page: Page) => page.locator("#message-scroller .message-list");
export const conversationRows = (page: Page) => conversationList(page).locator("li[data-message-id]");

/** The loaded conversation window is no longer the set of mounted DOM rows. */
export async function expectWindowCount(page: Page, count: number) {
  await expect(conversationList(page)).toHaveAttribute("data-window-count", String(count));
}

export async function windowCount(page: Page) {
  return Number(await conversationList(page).getAttribute("data-window-count"));
}
