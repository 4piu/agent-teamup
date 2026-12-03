// Shared helpers for the UI batch acceptance scenarios (plan dev-notes ui-batch-acceptance 0240149).
// Every scenario runs inside ns.sh. Evidence lands in $EVIDENCE/<run-name>/.
import {createRequire} from "node:module";
import {mkdirSync, readFileSync, writeFileSync, appendFileSync, existsSync} from "node:fs";
import {basename, join} from "node:path";
import {execFileSync} from "node:child_process";
const require = createRequire("/home/foo/Documents/Project/agent-teamup/plugins/webui/package.json");
export const {chromium} = require("@playwright/test");

export const run = process.env.RUN;
export const evidence = join(process.env.EVIDENCE_DIR ?? "/home/foo/teamup-logs/ui-batch-acceptance", basename(run));
mkdirSync(evidence, {recursive: true});
export const launchURL = () => readFileSync(join(run, "launch-url"), "utf8").trim();
export const viewports = {desktop: {width: 1440, height: 900}, phone: {width: 390, height: 844}};
export const sleep = (ms) => new Promise((resolve) => setTimeout(resolve, ms));
export const stamp = () => new Date().toISOString();

// The page-side observer (plan §3): logs every change of the notice stack, the sign-in overlay, the app's inert
// state and the connection state, with the page's visibility. Installed before any page script runs.
const observerScript = () => {
  let last = "";
  const read = () => {
    const stack = document.querySelector(".ui-notice-stack");
    const content = document.querySelector(".authenticated-content");
    const state = {
      notice: stack ? stack.innerText.replace(/\s+/g, " ").trim() : "",
      overlay: document.querySelector(".auth-overlay")?.innerText.replace(/\s+/g, " ").trim() ?? null,
      inert: content ? content.hasAttribute("inert") || content.getAttribute("aria-hidden") === "true" : null,
      connection: document.querySelector(".connection")?.getAttribute("data-state") ?? null,
      visibility: document.visibilityState,
    };
    const key = JSON.stringify(state);
    if (key !== last) { last = key; window.__accLog?.({kind: "dom", ...state}); }
  };
  let queued = false;
  const schedule = () => { if (!queued) { queued = true; queueMicrotask(() => { queued = false; read(); }); } };
  new MutationObserver(schedule).observe(document, {subtree: true, childList: true, characterData: true, attributes: true,
    attributeFilter: ["inert", "aria-hidden", "data-state", "class"]});
  document.addEventListener("visibilitychange", schedule);
  window.addEventListener("pageshow", schedule);
};

export async function newContext(browser, {name, viewport = "desktop", storage, log}) {
  const phone = viewport === "phone";
  const storageFile = storage ?? join(run, `storage-${viewport}.json`);
  const context = await browser.newContext({viewport: viewports[viewport], isMobile: phone, hasTouch: phone,
    storageState: existsSync(storageFile) ? JSON.parse(readFileSync(storageFile, "utf8")) : undefined});
  const logFile = log ?? join(evidence, `${name}-${viewport}.ndjson`);
  await context.exposeBinding("__accLog", ({page}, event) => appendFileSync(logFile,
    JSON.stringify({t: Date.now(), page: page.__accName ?? page.url().slice(-12), ...event}) + "\n"));
  await context.addInitScript(observerScript);
  context.on("request", (request) => appendFileSync(logFile, JSON.stringify({t: Date.now(), kind: "request",
    method: request.method(), url: request.url()}) + "\n"));
  context.on("response", (response) => { if (response.status() >= 400) appendFileSync(logFile, JSON.stringify({t: Date.now(),
    kind: "response", status: response.status(), url: response.url()}) + "\n"); });
  return {context, logFile, storageFile};
}

export const readLog = (file) => existsSync(file) ? readFileSync(file, "utf8").trim().split("\n").filter(Boolean).map((l) => JSON.parse(l)) : [];

// Pairs a context if it shows the pairing screen; saves its storage.
export async function pairIfNeeded(page, context, storageFile, browserName) {
  const codeBox = page.getByRole("textbox", {name: "Enter code", exact: true});
  await Promise.race([codeBox.waitFor({timeout: 15000}), page.locator("#message-scroller").waitFor({timeout: 15000})]).catch(() => {});
  if (await codeBox.isVisible().catch(() => false)) {
    const out = readFileSync(join(run, "webui.out"), "utf8");
    const code = [...out.matchAll(/\b([0-9A-HJKMNP-TV-Z]{4}-[0-9A-HJKMNP-TV-Z]{4})\b/g)].at(-1)?.[1];
    await codeBox.fill(code);
    await page.getByRole("button", {name: "Pair browser", exact: true}).click();
    await page.getByRole("textbox", {name: "Browser name", exact: true}).fill(browserName);
    await page.getByRole("button", {name: "Save and continue", exact: true}).click();
    await page.waitForTimeout(3000);
    await context.storageState({path: storageFile});
    return true;
  }
  return false;
}

export function notes(name) {
  const items = [];
  const file = join(evidence, `${name}.notes.json`);
  return {
    note: (text) => { items.push(`${stamp()} ${text}`); console.log(text); writeFileSync(file, JSON.stringify(items, null, 2)); },
    items,
  };
}

export const shooter = (page, name) => async (label) => page.screenshot({path: join(evidence, `${name}-${label}.png`)});

// The probe (plan §3) runs as its own process so its sockets never share the browser's pool.
export function probe(label, storageFile, eventsURL) {
  const out = execFileSync("node", [join(import.meta.dirname, "probe.mjs"), storageFile, eventsURL, label,
    join(evidence, "probes.ndjson")], {encoding: "utf8", timeout: 900000});
  return JSON.parse(out.trim().split("\n").at(-1));
}

// The room event stream's URL without its tab, as the page itself used it.
export function eventsURLFrom(logFile) {
  const hit = readLog(logFile).reverse().find((e) => e.kind === "request" && /\/api\/v1\/events\b/.test(e.url));
  if (!hit) return undefined;
  const url = new URL(hit.url); url.searchParams.delete("tab"); return url.toString();
}

// Headless Chromium here never hides a page (covering, minimizing and CDP freeze were all tried: still "visible", timers
// running). So a hide is a script-level override of document.visibilityState plus the visibilitychange event: the app's
// own hide/return logic runs, but the browser's hidden-tab timer throttling is NOT reproduced (reported as such).
export const setHidden = (page, hidden) => page.evaluate((hidden) => {
  if (hidden) {
    Object.defineProperty(document, "visibilityState", {configurable: true, get: () => "hidden"});
    Object.defineProperty(document, "hidden", {configurable: true, get: () => true});
  } else { delete document.visibilityState; delete document.hidden; }
  document.dispatchEvent(new Event("visibilitychange"));
}, hidden);
