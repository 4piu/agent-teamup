// AT-453: does reloading the page soon after it loaded get the tab refused ("replaced")? args: reloads, gap_ms, trials
import {chromium, newContext, launchURL, sleep, evidence} from "./lib.mjs";
import {writeFileSync} from "node:fs"; import {join} from "node:path";
const [reloads = 1, gapMs = 1500, trials = 4] = process.argv.slice(2).map(Number);
const browser = await chromium.launch({headless: true, channel: "chromium"});
const out = [];
for (let i = 0; i < trials; i++) {
  const {context} = await newContext(browser, {name: `reload${i}`, viewport: "desktop"});
  const page = await context.newPage();
  let refused = null; const t0 = Date.now(); page.on("console", (m) => { if (/waiting for a reload/.test(m.text()) && refused === null) refused = Math.round((Date.now() - t0) / 1000); });
  await page.goto(launchURL()); await page.locator("#message-scroller article").first().waitFor({timeout: 30000});
  for (let k = 0; k < reloads; k++) { await sleep(gapMs); if (process.env.MODE === "goto") await page.goto(launchURL()); else await page.reload(); await page.locator("#message-scroller article").first().waitFor({timeout: 30000}); }
  for (let s = 0; s < 8; s++) { await sleep(5000); if (refused === null && await page.getByRole("button", {name: "Reload", exact: true}).first().isVisible().catch(() => false)) refused = Math.round((Date.now() - t0) / 1000); }
  const row = {trial: i + 1, reloads, gap_ms: gapMs, refused_at_s: refused}; out.push(row); console.log(JSON.stringify(row));
  await context.close();
}
writeFileSync(join(evidence, `reloadtest-${process.env.MODE ?? "reload"}-${reloads}-${gapMs}.json`), JSON.stringify(out, null, 1));
await browser.close();
