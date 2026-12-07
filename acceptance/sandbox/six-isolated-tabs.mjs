// Six tabs of one trusted browser through the sticky relay; close four. Each tab is its own Playwright context
// sharing the paired storage (same trusted client), so Chromium's 6-connections-per-host pool doesn't hide the server
// behaviour. Pass: no tab shows the notice; probe +6 while open, +2 within the lease (180 s) after closing four.
// Then an observation only: four tabs in ONE context directly (the browser's own HTTP/1.1 pool).
// Usage (inside ns.sh): RUN=<run> node six-isolated-tabs.mjs <relay-port> <baseline-core-held>
import {join} from "node:path";
import {writeFileSync} from "node:fs";
import {chromium, newContext, notes, probe, eventsURLFrom, readLog, sleep, launchURL, evidence, run} from "./lib.mjs";

const [relayPort, baselineArg] = process.argv.slice(2);
const baseline = Number(baselineArg);
const {note} = notes("six-isolated-tabs");
const direct = launchURL();
const directPort = new URL(direct).port;
const viaRelay = direct.replace(/:\d+\//, `:${relayPort}/`);
const storage = join(run, "storage-relay.json"); // paired through the relay in S1
const probeStorage = join(run, "storage-desktop.json");
const browser = await chromium.launch({headless: true, channel: "chromium"});
const logFile = join(evidence, "six-isolated-tabs.ndjson");
const tabs = [];
for (let i = 1; i <= 6; i++) {
  const {context} = await newContext(browser, {name: "six-isolated-tabs", storage, log: logFile});
  const page = await context.newPage(); page.__accName = `tab${i}`;
  await page.goto(viaRelay);
  tabs.push({context, page});
  await sleep(1500);
}
const events = () => eventsURLFrom(logFile).replace(`:${relayPort}/`, `:${directPort}/`);
await sleep(20000);
for (const [i, {page}] of tabs.entries()) await page.screenshot({path: join(evidence, `six-isolated-tabs-tab${i + 1}-open.png`)});
let p = probe("Six open", probeStorage, events()); note(`six open: core_held=${p.core_held} (baseline ${baseline}, expect ${baseline + 6})`);
await sleep(100000);
p = probe("Six open +2min", probeStorage, events()); note(`six open after 2 min: core_held=${p.core_held}`);
const closedAt = Date.now();
for (const {context} of tabs.slice(2)) await context.close();
note("closed tabs 3 to 6 (relay keeps their Web UI sockets)");
await sleep(15000);
p = probe("Four closed +15s", probeStorage, events()); note(`15 s after closing four: core_held=${p.core_held} (retained streams may still count)`);
await sleep(Math.max(0, closedAt + 200000 - Date.now()));
p = probe("Four closed +200s", probeStorage, events()); note(`200 s after closing four: core_held=${p.core_held} (expect ${baseline + 2})`);
for (const [i, {page}] of tabs.slice(0, 2).entries()) await page.screenshot({path: join(evidence, `six-isolated-tabs-tab${i + 1}-end.png`)});
const log = readLog(logFile);
const notices = log.filter((e) => e.kind === "dom" && e.notice);
note(`notice appearances across all tabs: ${notices.length} ${JSON.stringify(notices.slice(0, 5))}`);
for (const {context} of tabs.slice(0, 2)) await context.close();

// Observation: four tabs in one browser context, direct (no relay).
const obsLog = join(evidence, "six-shared-context-tabs.ndjson");
const {context} = await newContext(browser, {name: "six-shared-context-tabs", storage: probeStorage, log: obsLog});
const pages = [];
for (let i = 1; i <= 4; i++) { const page = await context.newPage(); page.__accName = `ctx-tab${i}`; await page.goto(direct, {waitUntil: "commit"}); pages.push(page); await sleep(1500); }
await sleep(30000);
for (const [i, page] of pages.entries()) {
  await page.screenshot({path: join(evidence, `six-shared-context-tabs-tab${i + 1}.png`)});
  note(`one-context tab${i + 1}: connection=${await page.locator(".connection").getAttribute("data-state").catch(() => "none")}`);
}
writeFileSync(join(evidence, "six-isolated-tabs.result.json"), JSON.stringify({baseline, notices: notices.length}, null, 2));
await browser.close();
