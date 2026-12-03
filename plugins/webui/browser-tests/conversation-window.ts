import {expect, type Page} from "./csp-test";

export const conversationList = (page: Page) => page.locator("#message-scroller .message-list");
export const conversationRows = (page: Page) => conversationList(page).locator("li[data-message-id]");

/** The loaded conversation window is no longer the set of mounted DOM rows. */
export async function expectWindowCount(page: Page, count: number) {
  await expect(conversationList(page)).toHaveAttribute("data-window-count", String(count));
}

export async function windowCount(page: Page) {
  const count = await conversationList(page).getAttribute("data-window-count");
  if (count === null || !/^(0|[1-9]\d*)$/.test(count) || !Number.isSafeInteger(Number(count))) {
    throw new Error(`Expected a nonnegative integer data-window-count on the conversation list, got ${JSON.stringify(count)}`);
  }
  return Number(count);
}

/** Pin the first message article a reader can actually see, not an overscan row. */
export async function firstVisibleArticle(page: Page) {
  return conversationList(page).evaluate(list => {
    const viewport = list.closest("#message-scroller")!.getBoundingClientRect();
    const articles = [...list.querySelectorAll<HTMLElement>("li[data-message-id] article")];
    const article = articles.find(node => {
      const box = node.getBoundingClientRect();
      return box.bottom > viewport.top && box.top < viewport.bottom;
    });
    if (!article) throw new Error("no visible message article");
    const row = article.closest<HTMLElement>("li[data-message-id]")!;
    return {id: row.dataset.messageId!, top: article.getBoundingClientRect().top};
  });
}

/**
 * Reach a message through the conversation's real virtual scroll surface.
 * The loaded window is intentionally larger than the mounted DOM rows.
 */
export async function reachMessage(page: Page, id: string) {
  const row = page.locator(`#message-scroller li[data-message-id="${id}"]`);
  const scroller = page.locator("#message-scroller");
  const scrollMountedRow = async () => {
    for (let attempt = 0; attempt < 3; attempt++) {
      if (!await row.count()) return false;
      try {
        await row.scrollIntoViewIfNeeded();
        return true;
      } catch (error) {
        if (!(error instanceof Error) || !error.message.includes("not attached to the DOM")) throw error;
        await page.evaluate(() => new Promise<void>(done => requestAnimationFrame(() => done())));
      }
    }
    return false;
  };
  for (let pageNumber = 0; pageNumber < 5; pageNumber++) {
    if (await scrollMountedRow()) return row;
    const geometry = await scroller.evaluate(element => ({
      maximum: Math.max(0, element.scrollHeight - element.clientHeight),
      step: Math.max(1, Math.floor(element.clientHeight * 0.75)),
    }));
    for (let top = geometry.maximum; top >= 0; top -= geometry.step) {
      await scroller.evaluate((element, next) => {
        element.scrollTop = next;
        element.dispatchEvent(new Event("scroll"));
      }, top);
      await page.evaluate(() => new Promise<void>(done => requestAnimationFrame(() => requestAnimationFrame(() => done()))));
      if (await scrollMountedRow()) return row;
    }
    const older = page.getByRole("button", {name: "Load older messages", exact: true});
    if (!await older.isVisible()) break;
    const before = await windowCount(page);
    await older.evaluate((button: HTMLButtonElement) => button.click());
    await expect.poll(() => windowCount(page)).toBeGreaterThan(before);
  }
  throw new Error(`message ${id} was not found in the loaded conversation`);
}
