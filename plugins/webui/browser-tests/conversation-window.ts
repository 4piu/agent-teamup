import {expect, type APIRequestContext, type Page} from "./csp-test";
import {demoRoom} from "./demo-room.mjs";

const mock = `http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}`;

/** Keep a fixture's message assertions independent of unrelated virtual-history pages. */
export async function useDemoHistory(request: APIRequestContext, ids: string[] = []) {
  const {history, inbox} = demoRoom();
  const response = await request.post(`${mock}/test/mailbox`, {data: {
    history: history.filter(message => ids.includes(message.id)),
    inbox: {...inbox, messages: [], unseen_total: 0, unseen_urgent: 0},
  }});
  expect(response.ok()).toBe(true);
}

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
    // A virtual row may be replaced between locator.count() and Playwright's
    // actionability scroll. Find and scroll it in one DOM turn instead.
    const found = await scroller.evaluate((element, messageID) => {
      const mounted = element.querySelector<HTMLElement>(`li[data-message-id="${CSS.escape(messageID)}"]`);
      if (!mounted) return false;
      mounted.scrollIntoView({block: "nearest"});
      return true;
    }, id);
    if (!found) return false;
    await page.evaluate(() => new Promise<void>(done => requestAnimationFrame(() => requestAnimationFrame(() => done()))));
    return await row.count() > 0;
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
