// Stream-count probe (plan §3): core's room-wide limit is 64 live streams. Open event streams through the Web UI, each
// with a fresh tab ID and the trusted browser's cookie, until one is refused; core held = 64 - accepted. Every probe
// is closed before exit. Usage (inside ns.sh):
//   node probe.mjs <storage-state.json> <events-url-without-tab> <label> <out.ndjson>
import http from "node:http";
import {randomBytes} from "node:crypto";
import {readFileSync, appendFileSync} from "node:fs";

const [storageFile, eventsURL, label, out] = process.argv.slice(2);
const LIMIT = 64;
const state = JSON.parse(readFileSync(storageFile, "utf8"));
const target = new URL(eventsURL);
const cookie = state.cookies.filter((c) => c.domain === target.hostname).map((c) => `${c.name}=${c.value}`).join("; ");
const agent = new http.Agent({keepAlive: false, maxSockets: Infinity});

function openOne() {
  return new Promise((resolve) => {
    const url = new URL(eventsURL);
    url.searchParams.set("tab", randomBytes(16).toString("hex"));
    const request = http.get(url, {agent, headers: {Cookie: cookie, Accept: "text/event-stream"}}, (response) => {
      if (response.statusCode !== 200) { response.resume(); resolve({ok: false, status: response.statusCode, request}); return; }
      response.once("data", () => resolve({ok: true, status: 200, request}));
      response.on("error", () => {});
    });
    request.on("error", (error) => resolve({ok: false, status: String(error.code), request}));
    request.setTimeout(10000, () => { request.destroy(); resolve({ok: false, status: "timeout", request}); });
  });
}

const held = [];
let refused;
for (let i = 0; i < LIMIT + 2; i++) {
  const result = await openOne();
  if (!result.ok) { refused = result.status; result.request.destroy(); break; }
  held.push(result.request);
}
for (const request of held) request.destroy();
const record = {t: new Date().toISOString(), label, accepted: held.length, refused_with: refused ?? null,
  core_held: refused === undefined ? null : LIMIT - held.length};
appendFileSync(out, JSON.stringify(record) + "\n");
console.log(JSON.stringify(record));
setTimeout(() => process.exit(0), 500);
