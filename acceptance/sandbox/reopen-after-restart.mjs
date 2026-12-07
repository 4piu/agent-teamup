// Reopen the app from a trusted browser. Variants: plain; sign-in answer delayed 3 s; first answer 503 then OK;
// switch away and back with a delayed answer; unreachable for good (then Try again); a revoked browser.
// Pass: no overlay and no inert app during any successful episode; "Can't reach the room." with Try again and no link
// when unreachable; the revoked browser gets its message and "Open project address".
// Usage (inside ns.sh): RUN=<run> node reopen-after-restart.mjs <desktop|phone>
import {join} from "node:path";
import {chromium, newContext, notes, readLog, sleep, launchURL, evidence, run, pairIfNeeded, setHidden} from "./lib.mjs";

const viewport = process.argv[2] ?? "desktop";
const {note} = notes(`reopen-after-restart-${viewport}`);
const url = launchURL();
const browser = await chromium.launch({headless: true, channel: "chromium"});
const activate = "**/browser-session:activate";
const overlayEntries = (file, name) => readLog(file).filter((e) => e.kind === "dom" && e.page === name && (e.overlay || e.inert));
const posts = (file, t0) => readLog(file).filter((e) => e.kind === "request" && e.t >= t0 && /browser-session:activate/.test(e.url)).length;
const interactive = async (page) => page.getByRole("textbox", {name: /^Message/}).first().isVisible().catch(() => false);

async function variant(label, setup, act) {
  const {context, logFile} = await newContext(browser, {name: `restart-${label}`, viewport});
  const page = await context.newPage(); page.__accName = label;
  await setup?.(page, context);
  const t0 = Date.now();
  await page.goto(url);
  await sleep(6000);
  await act?.(page, context);
  await page.screenshot({path: join(evidence, `restart-${viewport}-${label}.png`)});
  note(`${label}: overlay/inert entries ${JSON.stringify(overlayEntries(logFile, label))}; activation POSTs ${posts(logFile, t0)}; composer visible ${await interactive(page)}`);
  await context.close();
}

await variant("plain");
await variant("slow-3s", (page) => page.route(activate, async (route) => { await sleep(3000); await route.continue(); }));
let first = true;
await variant("first-503", (page) => page.route(activate, async (route) => {
  if (first) { first = false; await route.fulfill({status: 503, body: "unavailable"}); } else await route.continue(); }));
await variant("away-and-back", (page) => page.route(activate, async (route) => { await sleep(3000); await route.continue(); }),
  async (page, context) => {
    for (let i = 0; i < 3; i++) {
      await setHidden(page, true); await sleep(2000);
      note(`away-and-back ${i}: visibility=${await page.evaluate(() => document.visibilityState)}`);
      await setHidden(page, false); await sleep(5000);
    }
  });
await variant("unreachable", (page) => page.route(activate, (route) => route.abort("connectionrefused")), async (page) => {
  await sleep(4000);
  const overlay = page.locator(".auth-overlay");
  note(`unreachable: overlay text ${JSON.stringify(await overlay.innerText().catch(() => null))}; Try again ${await overlay.getByRole("button", {name: "Try again"}).count()}; link ${await overlay.getByRole("link").count()}`);
  await page.screenshot({path: join(evidence, `restart-${viewport}-unreachable-overlay.png`)});
  const before = Date.now();
  await overlay.getByRole("button", {name: "Try again"}).click();
  await sleep(4000);
  note(`unreachable: Try again made ${readLog(join(evidence, `reopen-while-unreachable-${viewport}.ndjson`)).filter((e) => e.kind === "request" && e.t >= before && /browser-session:activate/.test(e.url)).length} activation POSTs`);
  await page.unroute(activate);
  await overlay.getByRole("button", {name: "Try again"}).click();
  await sleep(4000);
  note(`unreachable then back: overlay ${await page.locator(".auth-overlay").count()}; composer visible ${await interactive(page)}`);
});

// A revoked browser: pair a throwaway browser, revoke it from the trusted one, reopen the throwaway.
const revokedStorage = join(run, `storage-revoke-${viewport}.json`);
{
  const {context} = await newContext(browser, {name: "revoke-browser-pair", viewport, storage: revokedStorage});
  const page = await context.newPage(); page.__accName = "revoke-pair";
  await page.goto(url);
  note(`revoke: paired throwaway ${await pairIfNeeded(page, context, revokedStorage, `revoked browser ${viewport}`)}`);
  await context.close();
}
note("revoke: now revoke it from Settings › Access in the trusted browser (revoke-browser step)");
await browser.close();
