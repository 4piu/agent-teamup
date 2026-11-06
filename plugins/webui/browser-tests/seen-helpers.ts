import {expect, type Locator, type Page, type Request} from "@playwright/test";

/** READSCROLL R-1/R-2: pass the row's top, or reach the latest bottom. */
export async function readMessageEnd(page: Page, row: Locator, pausedClock = false) {
  await page.bringToFront();
  await row.scrollIntoViewIfNeeded();
  await row.evaluate(element => {
    const scroller = document.querySelector<HTMLElement>("#message-scroller")!;
    const article = element.querySelector("article") ?? element;
    scroller.scrollTop += article.getBoundingClientRect().top - scroller.getBoundingClientRect().top + 4;
    scroller.dispatchEvent(new Event("scroll"));
  });
  if (pausedClock) await page.clock.runFor(100);
  else await page.evaluate(() => new Promise<void>(done => requestAnimationFrame(() => requestAnimationFrame(() => done()))));
}

const pendingSeen = new WeakMap<Page, {requests: Set<Request>; lastSeenResponse: number}>();
/** Register before navigation, including reads already in flight when settling begins. */
export function watchSeen(page: Page) {
  if (pendingSeen.has(page)) return;
  const pending = {requests: new Set<Request>(), lastSeenResponse: 0}; pendingSeen.set(page, pending);
  const isSeen = (request: Request) => request.method() === "POST" && new URL(request.url()).pathname.endsWith("/inbox:seen");
  page.on("request", request => {
    const path = new URL(request.url()).pathname;
    // Inbox and the message-history endpoint supply the visible mailbox state.
    if (isSeen(request) || request.method() === "GET" && (path.endsWith("/inbox") || path === "/api/v1/messages")) pending.requests.add(request);
  });
  page.on("response", response => {if (isSeen(response.request())) pending.lastSeenResponse = Date.now();});
  page.on("requestfinished", request => pending.requests.delete(request));
  page.on("requestfailed", request => pending.requests.delete(request));
}
/** Writer/network settling (not a read dwell): >=1200ms after scroll/channel change and last Seen response; no unfinished Seen/mailbox read. */
export async function settleSeen(page: Page) {
  expect(pendingSeen.has(page), "Seen tracking registered before navigation").toBe(true);
  await page.waitForTimeout(1200);
  await expect.poll(() => {
    const pending = pendingSeen.get(page)!;
    return pending.requests.size === 0 && Date.now() - pending.lastSeenResponse >= 1200;
  }, {timeout: 5000}).toBe(true);
}
