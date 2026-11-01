import {expect, type Locator, type Page} from "@playwright/test";

/** W5-3/R-28: actually read through a message in the channel; no load-based Seen. */
export async function readMessageEnd(page: Page, row: Locator, pausedClock = false) {
  await page.bringToFront();
  const expand = row.getByRole("button", {name: "Show more", exact: true});
  if (await expand.isVisible()) await expand.click();
  // Footer follows the body/attachments and end marker; align its bottom so
  // the preceding 1px marker is in the scroller as well, on either build.
  await row.locator("footer").evaluate(element => element.scrollIntoView({block: "end"}));
  await expect(row.locator("footer")).toBeInViewport();
  if (pausedClock) await page.clock.runFor(1200);
  else await page.waitForTimeout(1200);
}
