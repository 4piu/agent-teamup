// AT-453: when does the room refuse a page ("replaced")? Open a page, watch 70 s, close, repeat after different gaps.
import {chromium, newContext, launchURL, sleep, evidence} from "./lib.mjs";
import {writeFileSync} from "node:fs"; import {join} from "node:path";
const browser = await chromium.launch({headless: true, channel: "chromium"});
const gaps = (process.argv[2] ?? "0,0,60,200").split(",").map(Number);
const out = [];
for (const [i, gap] of gaps.entries()) {
  if (i > 0) await sleep(gap * 1000);
  const t0 = Date.now();
  const {context} = await newContext(browser, {name: `lease${i}`, viewport: "desktop"});
  const page = await context.newPage();
  let refused = null; page.on("console", (m) => { if (/waiting for a reload/.test(m.text()) && refused === null) refused = Math.round((Date.now() - t0) / 1000); });
  const cdp = await context.newCDPSession(page); for (const d of (process.env.CDP ?? "").split(",").filter(Boolean)) await cdp.send(d);
  await page.goto(launchURL()); await page.locator("#message-scroller article").first().waitFor({timeout: 30000});
  if (process.env.CLICK) { await page.getByRole("button", {name: "# core", exact: true}).click(); await page.locator("#message-scroller article").first().waitFor(); }
  for (let s = 0; s < 14; s++) { await sleep(5000); if (refused === null && await page.getByRole("button", {name: "Reload", exact: true}).first().isVisible().catch(() => false)) refused = Math.round((Date.now() - t0) / 1000); }
  const row = {run: i + 1, gap_after_previous_s: gap, refused_at_s: refused}; out.push(row); console.log(JSON.stringify(row));
  await context.close();
}
writeFileSync(join(evidence, `leasetest-${(process.env.CDP ?? "none").replace(/[^A-Za-z]/g, "")}.json`), JSON.stringify(out, null, 1));
await browser.close();
