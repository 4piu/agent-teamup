// exploration: pair and print the page's accessibility tree. Run inside ns.sh with RUN=<run>.
import {chromium, newContext, pairIfNeeded, launchURL} from "./lib.mjs";
const browser = await chromium.launch({headless: true, channel: "chromium"});
const {context, storageFile} = await newContext(browser, {name: "explore", viewport: process.argv[2] ?? "desktop"});
const page = await context.newPage();
await page.goto(launchURL());
console.log("paired", await pairIfNeeded(page, context, storageFile, "room-ui-scale " + (process.argv[2] ?? "desktop")));
await page.goto(launchURL());
await page.waitForTimeout(5000); await page.screenshot({path: process.env.EVIDENCE_DIR + "/phone.png"});
console.log(await page.locator("body").ariaSnapshot());
await browser.close();
