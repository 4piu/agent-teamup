import {chromium, newContext, launchURL} from "./lib.mjs";
const browser = await chromium.launch({headless: true, channel: "chromium"});
const {context} = await newContext(browser, {name: "probe5", viewport: "desktop"});
const page = await context.newPage();
page.on("response", async (r) => { if (/api\/v1\/messages\?/.test(r.url())) { const j = await r.json(); console.log(Object.keys(j), Object.entries(j).map(([k, v]) => Array.isArray(v) ? `${k}[${v.length}]` : `${k}=${JSON.stringify(v).slice(0, 50)}`).join(" "), new URL(r.url()).search.slice(0, 120)); } });
await page.goto(launchURL()); await page.waitForTimeout(3000);
await page.getByRole("button", {name: "# managed-agents", exact: true}).click(); await page.waitForTimeout(2000);
await page.locator("#message-scroller").hover();
for (let i = 0; i < 6; i++) { await page.mouse.wheel(0, -20000); await page.waitForTimeout(500); }
await browser.close();
