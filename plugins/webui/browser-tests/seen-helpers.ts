import {expect, test, type Locator, type Page, type Request} from "@playwright/test";

/** pass the row's top, or reach the latest bottom. */
export async function readMessageEnd(page: Page, row: Locator, pausedClock = false) {
  await page.bringToFront();
  await row.scrollIntoViewIfNeeded();
  const scroller = page.locator("#message-scroller");
  const viewport = await scroller.boundingBox();
  if (!viewport) throw new Error("Messages region is not visible");
  const reached = () => row.evaluate(element => {
    const scroller = element.closest("#message-scroller") as HTMLElement;
    const scrollerBox = scroller.getBoundingClientRect();
    const article = element.querySelector("article") ?? element;
    const messageID = (element.closest("li[data-message-id]") as HTMLElement | null)?.dataset.messageId ?? "unknown";
    const articleTop = article.getBoundingClientRect().top;
    if (articleTop < scrollerBox.top) return {branch: "top", messageID, articleTop, scrollerTop: scrollerBox.top};
    const list = scroller.querySelector<HTMLElement>("[data-window-count]");
    const lastIndex = Number(list?.dataset.windowCount) - 1;
    const latestDrawn = Boolean(list && Number.isInteger(lastIndex) && lastIndex >= 0
      && list.querySelector(`li[data-index="${lastIndex}"]`));
    const remaining = scroller.scrollHeight - scroller.scrollTop - scroller.clientHeight;
    return {branch: latestDrawn && remaining <= 1 ? "bottom" : null, messageID,
      articleTop, scrollerTop: scrollerBox.top, remaining, lastIndex, latestDrawn, scrollTop: scroller.scrollTop};
  });
  const settle = () => pausedClock
    ? page.clock.runFor(100)
    : page.evaluate(() => new Promise<void>(done => requestAnimationFrame(() => requestAnimationFrame(() => done()))));
  await page.mouse.move(viewport.x + viewport.width / 2, viewport.y + viewport.height / 2);
  // Virtual rows can finish measuring after scrollIntoViewIfNeeded, increasing the remaining distance.
  const maxWheelSteps = 40;
  for (let step = 0; step < maxWheelSteps && !(await reached()).branch; step++) {
    await page.mouse.wheel(0, 48);
    await settle();
  }
  const afterWheel = await reached();
  await expect.poll(async () => (await reached()).branch,
    {message: `readMessageEnd did not reach an end: ${JSON.stringify(afterWheel)}`}).not.toBeNull();
  await settle();
  const result = await reached();
  expect(result.branch).not.toBeNull();
  test.info().annotations.push({type: "read-message-end", description: `${result.messageID}: ${result.branch}`});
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
