// Interactive driver: keeps one browser open inside the sandbox and runs JS steps sent by say.mjs, so the scenario
// walks (S4 to S11) are done step by step like a user, with every step, screenshot and note kept as evidence.
// Usage (inside ns.sh): RUN=<run> node repl.mjs <control-port>
import http from "node:http";
import {appendFileSync} from "node:fs";
import {join} from "node:path";
import * as lib from "./lib.mjs";

const port = Number(process.argv[2] ?? 4501);
const browser = await lib.chromium.launch({headless: true, channel: "chromium"});
const state = {browser, lib, pages: {}, contexts: {}, data: {}};
const AsyncFunction = (async () => {}).constructor;
const stepsLog = join(lib.evidence, "repl-steps.ndjson");

state.open = async (name, {viewport = "desktop", storage, url} = {}) => {
  const {context, logFile, storageFile} = await lib.newContext(browser, {name, viewport, storage});
  const page = await context.newPage(); page.__accName = name;
  state.contexts[name] = {context, logFile, storageFile, viewport};
  state.pages[name] = page;
  if (url !== false) { await page.goto(url ?? lib.launchURL()); await page.waitForTimeout(4000); }
  return page;
};
state.shot = (name, label) => state.pages[name].screenshot({path: join(lib.evidence, `${name}-${label}.png`)});
state.note = (scenario, text) => { appendFileSync(join(lib.evidence, `${scenario}.notes.ndjson`), JSON.stringify({t: lib.stamp(), text}) + "\n"); return text; };

http.createServer((request, response) => {
  let body = "";
  request.on("data", (chunk) => { body += chunk; });
  request.on("end", async () => {
    const started = Date.now();
    let result;
    try { result = {ok: true, value: await new AsyncFunction("s", body)(state)}; }
    catch (error) { result = {ok: false, error: String(error?.stack ?? error).split("\n").slice(0, 4).join("\n")}; }
    appendFileSync(stepsLog, JSON.stringify({t: lib.stamp(), ms: Date.now() - started, body, result}) + "\n");
    response.setHeader("Content-Type", "application/json");
    response.end(JSON.stringify(result, null, 1));
  });
}).listen(port, "127.0.0.1", () => console.log(`repl on ${port}`));
