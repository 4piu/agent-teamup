// Event tap for E1-C1: holds one room event stream (own tab ID, the trusted cookie) and logs each event's type, so the
// report can show the new event types really arrived while the page made no whole-room reload.
// Usage (inside ns.sh): node sse-tap.mjs <storage.json> <events-url-without-tab> <out.ndjson> <seconds>
import http from "node:http";
import {randomBytes} from "node:crypto";
import {readFileSync, appendFileSync} from "node:fs";

const [storageFile, eventsURL, out, seconds] = process.argv.slice(2);
const state = JSON.parse(readFileSync(storageFile, "utf8"));
const url = new URL(eventsURL);
url.searchParams.set("tab", randomBytes(16).toString("hex"));
const cookie = state.cookies.filter((c) => c.domain === url.hostname).map((c) => `${c.name}=${c.value}`).join("; ");
const request = http.get(url, {headers: {Cookie: cookie, Accept: "text/event-stream"}}, (response) => {
  appendFileSync(out, JSON.stringify({t: Date.now(), status: response.statusCode}) + "\n");
  let buffer = "";
  response.setEncoding("utf8");
  response.on("data", (chunk) => {
    buffer += chunk;
    let at;
    while ((at = buffer.indexOf("\n\n")) >= 0) {
      const block = buffer.slice(0, at); buffer = buffer.slice(at + 2);
      const event = block.match(/^event: ?(.*)$/m)?.[1];
      const data = block.match(/^data: ?(.*)$/m)?.[1] ?? "";
      let type = event;
      try { const parsed = JSON.parse(data); type = parsed.type ?? parsed.event_type ?? parsed.kind ?? event; } catch {}
      if (type || event) appendFileSync(out, JSON.stringify({t: Date.now(), event, type}) + "\n");
    }
  });
});
request.on("error", (error) => appendFileSync(out, JSON.stringify({t: Date.now(), error: String(error)}) + "\n"));
setTimeout(() => { request.destroy(); process.exit(0); }, Number(seconds) * 1000);
