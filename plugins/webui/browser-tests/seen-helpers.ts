import {expect, type Locator, type Page, type Request} from "@playwright/test";

/** W5-3/R-28: actually read through a message in the channel; no load-based Seen. */
export async function readMessageEnd(page: Page, row: Locator, pausedClock = false) {
  await page.bringToFront();
  const expand = row.getByRole("button", {name: "Show more", exact: true});
  if (await expand.isVisible()) await expand.click();
  const id = await row.getAttribute("data-message-id");
  const marker = row.locator(`span.seen-marker[data-seen-id="${id}"]`);
  // Base-only fallback: a rejected Seen write can leave its footer empty.
  const footer = row.locator("footer");
  const end = await marker.count() ? marker : await footer.isVisible() ? footer : row.locator(".message-content");
  await end.scrollIntoViewIfNeeded();
  await expect(end).toBeInViewport();
  if (pausedClock) await page.clock.runFor(1200);
  else await page.waitForTimeout(1200);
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
/** W5 settle ruling: >=1200ms after scroll/channel change and last Seen response; no unfinished Seen/mailbox read. */
export async function settleSeen(page: Page) {
  expect(pendingSeen.has(page), "Seen tracking registered before navigation").toBe(true);
  await page.waitForTimeout(1200);
  await expect.poll(() => {
    const pending = pendingSeen.get(page)!;
    return pending.requests.size === 0 && Date.now() - pending.lastSeenResponse >= 1200;
  }, {timeout: 5000}).toBe(true);
}
