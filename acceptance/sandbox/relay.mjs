// Sticky relay: mimics VS Code port forwarding as traced in the tab-lease guide. When the browser side of a connection
// closes, the Web UI side is kept open and drained, so the Web UI never sees the page go away.
// Usage (inside ns.sh): node relay.mjs <listen-port> <target-port> <log-file>
import net from "node:net";
import {appendFileSync} from "node:fs";

const [listenPort, targetPort, logFile] = process.argv.slice(2);
let next = 0, open = 0, retained = 0;
const publicAuthority = `127.0.0.1:${listenPort}`, targetAuthority = `127.0.0.1:${targetPort}`;
if (publicAuthority.length !== targetAuthority.length) throw new Error("ports must have the same length");
const log = (event) => appendFileSync(logFile, JSON.stringify({t: Date.now(), open, retained, ...event}) + "\n");

net.createServer((down) => {
  const id = ++next;
  const up = net.connect(Number(targetPort), "127.0.0.1");
  open++;
  log({event: "open", id});
  // Like a port forwarder, map the public port to the Web UI's own in both directions (Host, Origin, Location); the
  // two authorities have the same length, so lengths never change.
  const toUp = (chunk) => Buffer.from(chunk.toString("latin1").replaceAll(publicAuthority, targetAuthority), "latin1");
  const toDown = (chunk) => Buffer.from(chunk.toString("latin1").replaceAll(targetAuthority, publicAuthority), "latin1");
  down.on("data", (chunk) => { if (!up.destroyed) up.write(toUp(chunk)); });
  up.on("data", (chunk) => { if (!down.destroyed) down.write(toDown(chunk)); });
  const retain = () => {
    if (up.destroyed || up.retained) return;
    up.retained = true; retained++;
    log({event: "browser-closed-upstream-retained", id});
  };
  down.on("close", retain);
  down.on("error", retain);
  up.on("end", () => { if (!down.destroyed) down.end(); });
  up.on("close", () => {
    open--; if (up.retained) retained--;
    log({event: "upstream-closed", id});
    if (!down.destroyed) down.destroy();
  });
  up.on("error", () => {});
}).listen(Number(listenPort), "127.0.0.1", () => log({event: "listening", listenPort, targetPort}));
