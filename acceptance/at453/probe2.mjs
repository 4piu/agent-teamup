import {chromium, newContext, launchURL} from "./lib.mjs";
const browser = await chromium.launch({headless: true, channel: "chromium"});
const {context} = await newContext(browser, {name: "probe2", viewport: "desktop"});
const page = await context.newPage();
await page.goto(launchURL()); await page.waitForTimeout(4000);
const box = page.getByRole("combobox", {name: "Search messages", exact: true}); await box.click(); await page.keyboard.type("worker host adapter", {delay: 30});
await page.waitForTimeout(2500);
console.log(await page.locator("body").ariaSnapshot().then(s => s.split("\n").filter(l => /dialog|option|listbox|result|Search/i.test(l)).slice(0, 25).join("\n")));
await browser.close();
