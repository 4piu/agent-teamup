import {chromium, newContext, launchURL} from "./lib.mjs";
const browser = await chromium.launch({headless: true, channel: "chromium"});
const {context} = await newContext(browser, {name: "probe1", viewport: "desktop"});
const page = await context.newPage();
const reqs = [];
page.on("response", async (r) => { const u = new URL(r.url()); if (!/\.(js|css|woff2?|png|svg|ico)$/.test(u.pathname)) { let n = ""; try { const b = await r.text(); n = b.length + "B"; } catch {} reqs.push(`${r.request().method()} ${u.pathname}${u.search.slice(0,120)} ${r.status()} ${n}`); } });
await page.goto(launchURL()); await page.waitForTimeout(4000);
console.log("--- load"); console.log(reqs.splice(0).join("\n"));
await page.getByRole("button", {name: "# managed-agents", exact: true}).click(); await page.waitForTimeout(3000);
console.log("--- open channel"); console.log(reqs.splice(0).join("\n"));
for (let i = 0; i < 3; i++) { await page.evaluate(() => { document.querySelector("#message-scroller").scrollTop = 0; }); await page.waitForTimeout(2500); }
console.log("--- scroll up x3"); console.log(reqs.splice(0).join("\n"));
console.log("articles in DOM:", await page.locator("#message-scroller article").count());
await browser.close();
