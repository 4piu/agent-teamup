import {createHash} from "node:crypto";
import {execFileSync} from "node:child_process";
import {createServer, type Server} from "node:https";
import {copyFileSync, cpSync, existsSync, mkdirSync, readFileSync, writeFileSync} from "node:fs";
import {join} from "node:path";

export type ReleaseMode = "available" | "none" | "empty" | "down" | "rate-limited";

/** A real HTTPS GitHub-shaped source, trusted only by the scratch room's CA. */
export class PluginReleaseServer {
  mode: ReleaseMode = "none";
  readonly requests: Array<{path: string; at: number}> = [];
  readonly ca: string;
  base = "";
  private server?: Server;
  private assets = new Map<string, Buffer>();
  private held?: Promise<void>;
  private releaseHeld?: () => void;
  constructor(readonly root: string) {
    mkdirSync(root, {recursive: true, mode: 0o700});
    this.ca = join(root, "ca.pem");
    execFileSync("openssl", ["req", "-x509", "-newkey", "rsa:2048", "-nodes", "-keyout", join(root, "key.pem"),
      "-out", this.ca, "-days", "1", "-subj", "/CN=PLUGINPAGE scratch only", "-addext", "subjectAltName=IP:127.0.0.1"], {stdio: "ignore"});
  }
  async start(): Promise<void> {
    this.server = createServer({key: readFileSync(join(this.root, "key.pem")), cert: readFileSync(this.ca)}, async (req, res) => {
      const path = req.url ?? "/"; this.requests.push({path, at: Date.now()});
      if (this.mode === "down") {req.socket.destroy(); return;}
      if (this.mode === "rate-limited") {res.writeHead(429, {"X-RateLimit-Remaining": "0", "Retry-After": "1"}); res.end("rate limited"); return;}
      if (this.mode === "none") {res.writeHead(404); res.end("not published"); return;}
      const asset = this.assets.get(path);
      if (asset) {
        if (path.endsWith(".tar.gz") && this.held) await this.held;
        if (!res.destroyed) {res.writeHead(200, {"Content-Length": asset.length}); res.end(asset);} return;
      }
      const versions = [...new Set([...this.assets.keys()].filter(p => p.endsWith(".tar.gz")).map(p => p.split("_")[1]))];
      const releases = this.mode === "empty" ? [] : versions.map(version => ({tag_name: `v${version}`, draft: false, prerelease: false,
        assets: [...this.assets.keys()].filter(p => p.includes(`_${version}_`)).map(p => ({name: p.slice(1), browser_download_url: new URL(p, this.base).href}))}));
      const tag = path.match(/^\/releases\/tags\/v([^/?]+)$/);
      const data = tag ? releases.find(r => r.tag_name === `v${tag[1]}`) : releases;
      res.writeHead(data ? 200 : 404, {"Content-Type": "application/json"}); res.end(JSON.stringify(data ?? {}));
    });
    await new Promise<void>((done, reject) => {this.server!.once("error", reject); this.server!.listen(0, "127.0.0.1", done);});
    const address = this.server.address(); if (!address || typeof address === "string") throw new Error("no release listener");
    this.base = `https://127.0.0.1:${address.port}/releases`;
  }
  addBundle(name: string, source: string, version = "0.2.0"): void {
    const bundleName = `teamup-${name}_${version}_linux_amd64`;
    const bundle = join(this.root, bundleName); mkdirSync(bundle, {mode: 0o700});
    const manifest = JSON.parse(readFileSync(join(source, "manifest.json"), "utf8")); manifest.plugin_version = version;
    writeFileSync(join(bundle, "manifest.json"), JSON.stringify(manifest));
    copyFileSync(join(source, manifest.entrypoint.executable), join(bundle, manifest.entrypoint.executable));
    for (const extra of ["schemas", "config-defaults", "THIRD_PARTY_NOTICES.txt"]) if (existsSync(join(source, extra))) cpSync(join(source, extra), join(bundle, extra), {recursive: true});
    const filename = `teamup-${name}_${version}_linux_amd64.tar.gz`, path = join(this.root, filename);
    execFileSync("tar", ["-czf", path, "-C", this.root, bundleName]);
    const bytes = readFileSync(path); this.assets.set(`/${filename}`, bytes);
    this.assets.set(`/${filename}.sha256`, Buffer.from(`${createHash("sha256").update(bytes).digest("hex")}  ${filename}\n`));
  }
  holdDownloads(): void {this.held = new Promise(done => {this.releaseHeld = done;});}
  resumeDownloads(): void {this.releaseHeld?.(); this.held = undefined;}
  async close(): Promise<void> {this.resumeDownloads(); this.server?.closeAllConnections(); if (this.server) await new Promise<void>(done => this.server!.close(() => done()));}
}
