// One tab left open, through the sticky relay, with 5 reloads and 3 hides (30 s, 2 min, 4 min > the 3 min lease).
// Pass: the notice never appears; the probe shows core holding the tab's one stream (plus, for at most the lease
// after a reload, the retained stream of the page it replaced); one alive per ~30 s; service commands <= 60/min.
// Usage (inside ns.sh): RUN=<run> node tab-reload-soak.mjs <relay-port> [scale=1]
import {join} from "node:path";
import {writeFileSync} from "node:fs";
import {chromium, newContext, notes, shooter, probe, eventsURLFrom, readLog, sleep, launchURL, evidence, run, setHidden, pairIfNeeded} from "./lib.mjs";

const [relayPort, scaleArg] = process.argv.slice(2);
const scale = Number(scaleArg ?? 1);
const {note} = notes("tab-reload-soak");
const direct = launchURL();
const viaRelay = direct.replace(/:\d+\//, `:${relayPort}/`);
const browser = await chromium.launch({headless: true, channel: "chromium"});
// Through the relay the page is its own origin, so it is paired there once, as the owner paired through the forward.
const {context, logFile, storageFile} = await newContext(browser, {name: "tab-reload-soak", storage: join(run, "storage-relay.json")});
const page = await context.newPage(); page.__accName = "soak";
const shot = shooter(page, "tab-reload-soak");
const directEvents = () => eventsURLFrom(logFile).replace(/:\d+\//, new URL(direct).port ? `:${new URL(direct).port}/` : "/");
let t0 = Date.now();
const at = (seconds) => sleep(Math.max(0, t0 + seconds * 1000 * scale - Date.now()));
const visibility = () => page.evaluate(() => document.visibilityState);
// A hide: the visibility override (lib.setHidden). The 4-minute hide also blocks this tab's keep-alive requests, which
// is what a sleeping laptop looks like to the server: the lease (180 s) expires, and the page must recover on return.
const alive = "**/browser-session:alive";
const hide = async (sleepLike = false) => {
  if (sleepLike) await page.route(alive, (route) => route.abort("internetdisconnected"));
  await setHidden(page, true); note(`hidden${sleepLike ? " (keep-alive blocked)" : ""}: visibility=${await visibility()}`);
};
const show = async () => { await page.unroute(alive).catch(() => {}); await setHidden(page, false); await sleep(300); note(`shown: visibility=${await visibility()}`); };
const check = async (label) => { const p = probe(`desktop tab soak: ${label}`, join(run, "storage-desktop.json"), directEvents()); note(`probe ${label}: core_held=${p.core_held} accepted=${p.accepted} refused_with=${p.refused_with}`); };

await page.goto(viaRelay);
note(`paired through the relay: ${await pairIfNeeded(page, context, storageFile, "Acceptance relay")}`);
await page.goto(viaRelay);
await page.waitForTimeout(4000);
t0 = Date.now();
note(`loaded through relay ${viaRelay}; visibility=${await visibility()}`);
await shot("0-loaded");
await at(20); await check("t20 after load");
await at(60); await hide(); await at(90); await show(); await at(100); await check("t100 after 30s hide");
await at(120); await page.reload(); note("reload 1"); await at(140); await check("t140 after reload 1");
await at(240); await page.reload(); note("reload 2");
await at(270); await hide(); await at(390); await show(); await at(400); await check("t400 after 2min hide");
await at(420); await page.reload(); note("reload 3"); await at(440); await check("t440 after reload 3");
await at(450); await hide(true); await at(690); await show(); await shot("1-after-4min-hide"); await at(700); await check("t700 after 4min hide");
await at(720); await page.reload(); note("reload 4"); await at(730); await check("t730 after reload 4");
await at(780); await page.reload(); note("reload 5"); await at(790); await check("t790 after reload 5");
await at(900); await check("t900 (reload 4 + 180 s)");
await at(975); await check("t975 (reload 5 + 195 s)");
const session = await context.newCDPSession(page);
await session.send("HeapProfiler.collectGarbage");
const heap = (await session.send("Runtime.getHeapUsage")).usedSize;
await at(1080); await check("t1080 final");
await shot("2-final");

const log = readLog(logFile);
const requests = log.filter((e) => e.kind === "request" && e.t >= t0);
const count = (re) => requests.filter((r) => re.test(r.url)).length;
const minutes = Math.ceil((Date.now() - t0) / 60000);
const perMinute = Array.from({length: minutes}, (_, m) => requests.filter((r) => /\/api\/v1\/(service-commands|services\/[^/]+\/commands)/.test(r.url) && r.t >= t0 + m * 60000 && r.t < t0 + (m + 1) * 60000).length);
const notices = log.filter((e) => e.kind === "dom" && e.page === "soak" && e.notice);
const overlays = log.filter((e) => e.kind === "dom" && e.page === "soak" && (e.overlay || e.inert));
const result = {duration_s: Math.round((Date.now() - t0) / 1000), alive: count(/browser-session:alive/), snapshot: count(/\/api\/v1\/snapshot\b/),
  events_opens: count(/\/api\/v1\/events\b/), presence_opens: count(/browser-presence/), service_commands_per_minute: perMinute,
  notice_appearances: notices.length, notice_samples: notices.slice(0, 5), overlay_or_inert: overlays.length, heap_used_bytes_after_gc: heap,
  errors_4xx_5xx: log.filter((e) => e.kind === "response" && e.t >= t0).map((e) => `${e.status} ${e.url.replace(/^https?:\/\/[^/]+/, "")}`)};
writeFileSync(join(evidence, "tab-reload-soak.result.json"), JSON.stringify(result, null, 2));
note(`result ${JSON.stringify(result)}`);
await browser.close();
