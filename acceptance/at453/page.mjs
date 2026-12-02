// AT-453 page efficiency harness (Chromium + CDP). Run inside the scratch room's sandbox with runjs.sh.
// Usage: runjs.sh <run> page.mjs <viewport desktop|phone> <label> [actions comma list | all] [repeats=1]
// Per action it records: CPU/script/layout/style time and heap/DOM after a forced GC (CDP Performance),
// long tasks over 50 ms (PerformanceObserver), the requests the page made (grouped by route), a sampled
// JS CPU profile (top self-time functions), and repeats for kept memory.
import {chromium, newContext, pairIfNeeded, launchURL, evidence, run, sleep, setHidden} from "./lib.mjs";
import {writeFileSync, mkdirSync, readdirSync, readlinkSync, readFileSync} from "node:fs";
import {join} from "node:path";
import {execFile} from "node:child_process";
import {promisify} from "node:util";
import {deflateSync, crc32} from "node:zlib";
const png = (w, h) => { const raw = Buffer.alloc((w * 3 + 1) * h); for (let i = 0; i < raw.length; i++) raw[i] = (i * 2654435761 >>> 24) & 255; for (let y = 0; y < h; y++) raw[y * (w * 3 + 1)] = 0; const chunk = (t, d) => { const b = Buffer.concat([Buffer.from(t), d]); const o = Buffer.alloc(4); o.writeUInt32BE(d.length); const c = Buffer.alloc(4); c.writeUInt32BE(crc32(b)); return Buffer.concat([o, b, c]); }; const ih = Buffer.alloc(13); ih.writeUInt32BE(w, 0); ih.writeUInt32BE(h, 4); ih[8] = 8; ih[9] = 2; return Buffer.concat([Buffer.from([137, 80, 78, 71, 13, 10, 26, 10]), chunk("IHDR", ih), chunk("IDAT", deflateSync(raw)), chunk("IEND", Buffer.alloc(0))]); };
const execFileP = promisify(execFile);

const [viewport = "desktop", label = "x", actionArg = "all", repeatArg = "1"] = process.argv.slice(2);
const repeats = Number(repeatArg);
const browser = await chromium.launch({headless: true, channel: "chromium"});
const {context, storageFile} = await newContext(browser, {name: `page-${label}`, viewport});
await context.addInitScript(() => {
  window.__lt = [];
  try { new PerformanceObserver((l) => { for (const e of l.getEntries()) window.__lt.push(Math.round(e.duration)); }).observe({entryTypes: ["longtask"]}); } catch {}
  // every timer and animation frame the page schedules, by kind (for idle work)
  window.__timers = {setInterval: [], setTimeout: 0, raf: 0};
  const si = window.setInterval; window.setInterval = function (f, ms, ...a) { window.__timers.setInterval.push(ms); return si.call(this, f, ms, ...a); };
  const st = window.setTimeout; window.setTimeout = function (f, ms, ...a) { window.__timers.setTimeout++; return st.call(this, f, ms, ...a); };
  const raf = window.requestAnimationFrame; window.requestAnimationFrame = function (f) { window.__timers.raf++; return raf.call(this, f); };
});
const page = await context.newPage();
const cdp = await context.newCDPSession(page);
await cdp.send("Performance.enable"); await cdp.send("HeapProfiler.enable"); await cdp.send("Profiler.enable");
await cdp.send("Profiler.setSamplingInterval", {interval: 500});

let requests = [];
const norm = (u) => { const x = new URL(u); return x.pathname.replace(/^\/c\/[^/]+/, "").replace(/msg_[0-9a-z]{26}/g, "msg_X").replace(/(mem|chn|att|evt|svc)_[0-9a-z]{26}/g, "$1_X") ; };
page.on("request", (r) => { const u = new URL(r.url()); if (/\/api\/|browser-session|sidebar|\/c\//.test(u.pathname) && !/\.(js|css|woff2?|png|svg|ico)$/.test(u.pathname)) requests.push({m: r.method(), id: (u.pathname.match(/msg_[0-9a-z]{26}$/) || [])[0], p: norm(r.url()), q: u.search.replace(/[?&](tab|load)=[0-9a-f]+/g, "").slice(0, 80)}); });
let sent = 0; page.on("request", (r) => { const l = Number(r.headers()["content-length"] ?? 0); if (l) sent += l; });
let bytes = 0; await cdp.send("Network.enable"); cdp.on("Network.loadingFinished", (e) => { bytes += e.encodedDataLength; });

const serverSample = () => { // CPU ticks and RSS of every process of this scratch room (core, web UI)
  const out = {}; const tick = 1000 / 100;
  for (const pid of readdirSync("/proc").filter((d) => /^\d+$/.test(d))) {
    try { const exe = readlinkSync(`/proc/${pid}/exe`); if (!exe.startsWith(run) || /\/(node|sleep)$/.test(exe)) continue;
      const st = readFileSync(`/proc/${pid}/stat`, "utf8"); const f = st.slice(st.lastIndexOf(")") + 2).split(" ");
      out[exe.split("/").pop()] = {cpu_ms: (Number(f[11]) + Number(f[12])) * tick, rss_mb: +(Number(f[21]) * 4 / 1024).toFixed(1)};
    } catch {}
  }
  return out;
};
const metrics = async () => Object.fromEntries((await cdp.send("Performance.getMetrics")).metrics.map((m) => [m.name, m.value]));
const gc = async () => { await cdp.send("HeapProfiler.collectGarbage"); };
const topFunctions = (profile) => {
  const nodes = new Map(profile.nodes.map((n) => [n.id, n])); const self = new Map();
  profile.samples.forEach((id, i) => { const dt = (profile.timeDeltas[i] ?? 0) / 1000; self.set(id, (self.get(id) ?? 0) + dt); });
  const byFn = new Map();
  for (const [id, ms] of self) { const f = nodes.get(id).callFrame; const key = `${f.functionName || "(anon)"} ${f.url.split("/").slice(-1)[0]}:${f.lineNumber}`; byFn.set(key, (byFn.get(key) ?? 0) + ms); }
  return [...byFn.entries()].sort((a, b) => b[1] - a[1]).slice(0, 8).map(([k, v]) => `${k} ${v.toFixed(0)}ms`);
};
const group = (reqs) => { const g = {}; for (const r of reqs) { const k = `${r.m} ${r.p}`; g[k] = (g[k] ?? 0) + 1; } return g; };

async function measure(name, fn, {settle = 400, profile = process.env.PROFILE === "1"} = {}) {
  await gc();
  const m0 = await metrics(); const s0 = serverSample();
  await page.evaluate(() => { window.__lt.length = 0; });
  requests = []; bytes = 0; sent = 0;
  if (profile) await cdp.send("Profiler.start");
  let loads = 0; const onLoad = () => { loads++; }; page.on("load", onLoad);
  const t0 = Date.now();
  let error = null;
  try { await fn(); } catch (e) { error = String(e).split("\n")[0]; }
  const wall = Date.now() - t0;
  await sleep(settle);
  const prof = profile ? (await cdp.send("Profiler.stop")).profile : null;
  page.off("load", onLoad);
  const m1 = await metrics();
  if (loads) for (const k of Object.keys(m0)) if (/Duration|Count/.test(k)) m0[k] = 0; // a new document resets the counters
  const s1 = serverSample();
  const lt = await page.evaluate(() => window.__lt.slice());
  const reqs = requests.slice(); const b = bytes;
  await gc(); const m2 = await metrics();
  const dom = await page.evaluate(() => document.getElementsByTagName("*").length);
  const row = {action: name, viewport, wall_ms: wall, cpu_ms: Math.round((m1.TaskDuration - m0.TaskDuration) * 1000), script_ms: Math.round((m1.ScriptDuration - m0.ScriptDuration) * 1000),
    layout_ms: Math.round((m1.LayoutDuration - m0.LayoutDuration) * 1000), style_ms: Math.round((m1.RecalcStyleDuration - m0.RecalcStyleDuration) * 1000),
    server: Object.fromEntries(Object.entries(s1).map(([k, v]) => [k, {cpu_ms: Math.round(v.cpu_ms - (s0[k]?.cpu_ms ?? 0)), rss_mb: v.rss_mb}])), sent_kb: Math.round(sent / 1024), layouts: m1.LayoutCount - m0.LayoutCount, navigations: loads, long_tasks: lt, requests: reqs.length, response_kb: Math.round(b / 1024), by_route: group(reqs), distinct_msg_gets: new Set(reqs.filter((r) => r.id).map((r) => r.id)).size, msg_gets: reqs.filter((r) => r.id).length,
    heap_mb: +(m2.JSHeapUsedSize / 1048576).toFixed(1), dom_nodes: dom, cdp_nodes: m2.Nodes, listeners: m2.JSEventListeners, top: prof ? topFunctions(prof) : undefined, error};
  console.log(JSON.stringify({a: name, wall: row.wall_ms, cpu: row.cpu_ms, script: row.script_ms, layout: row.layout_ms, lt: lt.length, req: row.requests, kb: row.response_kb, heap: row.heap_mb, dom: row.dom_nodes, err: error}));
  return row;
}

// ---- actions ----
const scroller = () => page.locator("#message-scroller");
const openChannel = async (name) => { await page.getByRole("button", {name: `# ${name}`, exact: true}).click(); await page.locator("#message-scroller article").first().waitFor({timeout: 15000}); };
const loadApp = async () => { await page.goto(launchURL()); await page.locator("#message-scroller article").first().waitFor({timeout: 30000}); };
const compose = async (text) => { const box = page.locator("#composer-text"); await box.click(); await page.keyboard.type(text, {delay: 5}); };
const arrivals = (channel, n, seconds, tag) => { // sends from the operator CLI: the arrival path of the page is the same
  return execFileP("bash", [join(run, "h", "send-burst.sh"), run, channel, String(n), String(seconds), tag], {timeout: 180000});
};

const actions = {
  async open_channel() { return measure("A1 open channel (managed-agents)", () => openChannel("managed-agents")); },
  async scroll_back() {
    return measure("A2 scroll back ~2000 messages", async () => {
      const target = 2000; let loaded = 0; let stuck = 0;
      page.on("response", async (r) => { if (/api\/v1\/messages\?/.test(r.url())) { try { const j = await r.json(); loaded += (j.messages ?? j.items ?? []).length; } catch {} } });
      await scroller().hover();
      while (loaded < target && stuck < 8) { const before = loaded; await page.mouse.wheel(0, -20000); await sleep(350); if (loaded === before) stuck++; else stuck = 0; }
    }, {settle: 800});
  },
  async type_send() {
    await openChannel("core");
    return measure("A3 type and send 200 characters", async () => {
      await compose("x".repeat(200));
      await page.getByRole("button", {name: "Send message", exact: true}).click();
    });
  },
  async switch_channels() {
    return measure("A4 switch 5 channels", async () => { for (const c of ["core", "planning", "webui", "connectors", "ops"]) { await openChannel(c); await sleep(300); } });
  },
  async settings() {
    return measure("A5 open and close Settings", async () => { await page.getByRole("button", {name: "Settings", exact: true}).click(); await page.getByRole("dialog").first().waitFor(); await sleep(500); await page.keyboard.press("Escape"); await sleep(300); });
  },
  async resize_panels() {
    return measure("A6 resize panels", async () => {
      const handle = page.getByRole("separator", {name: "Resize channels"}); const box = await handle.boundingBox();
      if (!box) throw new Error("no resize handle");
      await page.mouse.move(box.x + box.width / 2, box.y + 200); await page.mouse.down();
      for (let i = 0; i < 30; i++) { await page.mouse.move(box.x + 5 + i * 4, box.y + 200); await sleep(16); }
      await page.mouse.up(); await sleep(200);
    });
  },
  async arrivals() {
    await openChannel("core"); await sleep(1000);
    return measure("A7 50 arrivals in 10 s", async () => { await arrivals("core", 50, 10, "at453-arr"); }, {settle: 1500});
  },
  async hidden_return() {
    await openChannel("core"); await sleep(1000);
    const hide = measure("A8a hidden (2 h simulated)", async () => { await setHidden(page, true); await arrivals("core", 5, 5, "at453-hid"); await sleep(1000); }, {settle: 200});
    const h = await hide;
    const back = await measure("A8b return from 2 hours hidden", async () => { await setHidden(page, false); await sleep(3000); });
    return [h, back];
  },
  async search() {
    const rows = [];
    const box = page.getByRole("combobox", {name: "Search messages", exact: true});
    rows.push(await measure("A9a type a three-word query", async () => { await box.click(); await page.keyboard.type("worker host adapter", {delay: 30}); await sleep(2000); }));
    const opts = page.getByRole("dialog", {name: "Search messages", exact: true}).getByRole("button", {name: /^[^:]{2,40}: /});
    rows.push(await measure("A9b open the 10th result", async () => { const n = await opts.count(); await opts.nth(Math.min(9, n - 1)).click(); await sleep(2500); }));
    return rows;
  },
  async attachments() {
    await openChannel("core"); await sleep(800);
    const rows = [];
    rows.push(await measure("A10a send a 5 MB file", async () => {
      await page.getByLabel("Choose attachments", {exact: true}).setInputFiles({name: "at453-5mb.bin", mimeType: "application/octet-stream", buffer: Buffer.alloc(5 * 1024 * 1024, 7)});
      await compose("at453 5 MB file"); await page.getByRole("button", {name: "Send message", exact: true}).click();
      await page.locator("#message-scroller").getByText("at453-5mb.bin").first().waitFor({timeout: 60000}); await sleep(500);
    }));
    rows.push(await measure("A10b send an image and open its preview", async () => {
      await page.getByLabel("Choose attachments", {exact: true}).setInputFiles({name: "at453-image.png", mimeType: "image/png", buffer: png(640, 640)});
      await compose("at453 image"); await page.getByRole("button", {name: "Send message", exact: true}).click();
      const thumb = page.locator("#message-scroller").getByRole("button", {name: /at453-image\.png/}).last(); await thumb.waitFor({timeout: 60000}); await thumb.click(); await sleep(1500);
      await page.keyboard.press("Escape"); await sleep(300);
    }));
    rows.push(await measure("A10c Settings, Attachments tab, scroll the list", async () => {
      await page.getByRole("button", {name: "Settings", exact: true}).click(); await page.getByRole("tab", {name: "Attachments"}).click(); await sleep(2000);
      for (let i = 0; i < 6; i++) { await page.mouse.wheel(0, 2500); await sleep(300); }
      await page.keyboard.press("Escape"); await sleep(300);
    }));
    return rows;
  },
  async questions() {
    await page.getByRole("button", {name: /^Questions/}).click(); await sleep(1500);
    return measure("A11 open a question form, answer it, submit", async () => {
      await page.getByRole("region", {name: "Questions"}).getByRole("button", {name: /: “/}).first().click(); await sleep(800);
      const boxes = page.getByRole("textbox", {name: /^Answer to question/}); const n = await boxes.count();
      for (let i = 0; i < n; i++) { await boxes.nth(i).click(); await page.keyboard.type("Yes, as proposed.", {delay: 5}); }
      await page.getByRole("button", {name: "Submit answers"}).click(); await sleep(1500);
    });
  },
  async add_agent() {
    return measure("A12 Add agent: open, wait for the choices, cancel", async () => {
      await page.getByRole("button", {name: "Add agent"}).click(); await sleep(400);
      await page.getByRole("menuitem", {name: "Create agent"}).click().catch(() => page.getByText("Create agent").click()); await sleep(3000);
      await page.keyboard.press("Escape"); await sleep(400);
    });
  },
  async idle() {
    const rows = [];
    await openChannel("core"); await sleep(3000);
    rows.push(await measure("A13a idle visible 10 min", async () => { await sleep(600_000); }, {settle: 200}));
    const t = await page.evaluate(() => ({setInterval: window.__timers.setInterval, timeouts: window.__timers.setTimeout, raf: window.__timers.raf}));
    rows[0].timers_total = t;
    await setHidden(page, true);
    rows.push(await measure("A13b idle hidden 10 min", async () => { await sleep(600_000); }, {settle: 200}));
    await setHidden(page, false);
    return rows;
  },
};

await page.goto(launchURL());
await pairIfNeeded(page, context, storageFile, `AT453 ${viewport}`);
await loadApp().catch(() => {});
const results = [];
const want = actionArg === "all" ? Object.keys(actions).filter((k) => k !== "idle") : actionArg.split(",");
const loadRow = await (async () => { requests = []; bytes = 0; const t0 = Date.now(); await page.reload(); await page.locator("#message-scroller article").first().waitFor({timeout: 30000}); await sleep(1500); await gc(); const m = await metrics(); return {action: "A0 page load", viewport, wall_ms: Date.now() - t0, requests: requests.length, response_kb: Math.round(bytes / 1024), by_route: group(requests), heap_mb: +(m.JSHeapUsedSize / 1048576).toFixed(1), cpu_ms: Math.round(m.TaskDuration * 1000), script_ms: Math.round(m.ScriptDuration * 1000)}; })();
console.log(JSON.stringify({a: loadRow.action, wall: loadRow.wall_ms, req: loadRow.requests, kb: loadRow.response_kb, heap: loadRow.heap_mb}));
results.push(loadRow);
for (const name of want) {
  for (let i = 0; i < repeats; i++) {
    const r = await actions[name]();
    for (const row of [].concat(r)) { row.repeat = i + 1; results.push(row); }
    if (name === "arrivals" || name === "type_send") await sleep(500);
  }
}
const out = join(evidence, `page-${label}-${viewport}.json`);
writeFileSync(out, JSON.stringify(results, null, 1));
console.log("wrote", out);
await browser.close();
