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

const pendingSeen = new WeakMap<Page, Set<Request>>();
/** Register before navigation, including reads already in flight when settling begins. */
export function watchSeen(page: Page) {
  if (pendingSeen.has(page)) return;
  const pending = new Set<Request>(); pendingSeen.set(page, pending);
  page.on("request", request => {if (request.method() === "POST" && new URL(request.url()).pathname.endsWith("/inbox:seen")) pending.add(request);});
  page.on("requestfinished", request => pending.delete(request));
  page.on("requestfailed", request => pending.delete(request));
}
/** W5 existing-case timing ruling: >=1200ms after the last scroll/channel change, no unfinished Seen. */
export async function settleSeen(page: Page) {
  expect(pendingSeen.has(page), "Seen tracking registered before navigation").toBe(true);
  await page.waitForTimeout(1200);
  await expect.poll(() => pendingSeen.get(page)!.size, {timeout: 5000}).toBe(0);
}
