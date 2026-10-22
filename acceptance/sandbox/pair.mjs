// Pairs the desktop and phone storages, then checks that a covering page really hides a tab in this Chromium.
import {join} from "node:path";
import {chromium, newContext, pairIfNeeded, launchURL, run, sleep} from "./lib.mjs";
const browser = await chromium.launch({headless: true, channel: "chromium"});
for (const viewport of ["desktop", "phone"]) {
  const {context, storageFile} = await newContext(browser, {name: `pair`, viewport});
  const page = await context.newPage(); page.__accName = `pair-${viewport}`;
  await page.goto(launchURL());
  console.log(viewport, "paired", await pairIfNeeded(page, context, storageFile, `Acceptance ${viewport}`));
  await page.screenshot({path: join(process.env.EVIDENCE_DIR ?? "/home/foo/teamup-logs/ui-batch-acceptance", run.split("/").pop(), `pair-${viewport}.png`)});
  if (viewport === "desktop") {
    const cover = await context.newPage(); await cover.bringToFront(); await sleep(500);
    console.log("covered:", await page.evaluate(() => document.visibilityState));
    await page.bringToFront(); await cover.close(); await sleep(500);
    console.log("shown:", await page.evaluate(() => document.visibilityState));
  }
  await context.close();
}
await browser.close();
