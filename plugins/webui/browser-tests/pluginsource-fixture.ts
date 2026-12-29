import {execFileSync} from "node:child_process";
import {createServer, type Server} from "node:https";
import {copyFileSync, cpSync, mkdirSync, readFileSync, writeFileSync} from "node:fs";
import {basename, join} from "node:path";
import {PluginPageRoom, required} from "./pluginpage-fixture";

/** The existing real-room/worker harness with opt-in test CA. */
export class PluginSourceRoom extends PluginPageRoom {
  private packages?: Server;
  ca = "";
  address = "";
  servedBy = "";
  readonly downloads: string[] = [];
  protected override roomEnvironment(): NodeJS.ProcessEnv {
    return {TEAMUP_ENABLE_TEST_COMMANDS: "1", TEAMUP_TEST_PACKAGE_CA: this.ca};
  }
  async startPackages(): Promise<void> {
    const root = join(this.root, "packages"); mkdirSync(root);
    this.ca = join(root, "ca.pem");
    execFileSync("openssl", ["req", "-x509", "-newkey", "rsa:2048", "-nodes", "-keyout", join(root, "key.pem"),
      "-out", this.ca, "-days", "1", "-subj", "/CN=PLUGINSOURCE scratch only", "-addext", "subjectAltName=IP:127.0.0.1,IP:127.0.0.2"], {stdio: "ignore"});
    this.packages = createServer({key: readFileSync(join(root, "key.pem")), cert: readFileSync(this.ca)}, (req, res) => {
      this.downloads.push(`${req.headers.host}${req.url}`);
      if (req.url === "/redirect") {res.writeHead(302, {Location: `https://${this.servedBy}/service.tar.gz`}); res.end(); return;}
      if (req.url === "/service.tar.gz") {
        const data = readFileSync(join(root, "service-1.0.0.tar.gz"));
        res.writeHead(200, {"Content-Length": data.length}); res.end(data); return;
      }
      res.writeHead(404); res.end();
    });
    await new Promise<void>((done, reject) => {this.packages!.once("error", reject); this.packages!.listen(0, "0.0.0.0", done);});
    const bound = this.packages.address(); if (!bound || typeof bound === "string") throw new Error("package listener missing");
    this.address = `https://127.0.0.1:${bound.port}/redirect`; this.servedBy = `127.0.0.2:${bound.port}`;
  }
  servicePackage(version: string, options: {defaults?: object; notices?: boolean; name?: string} = {}): string {
    const source = join(this.productPluginRoot, "../../acceptance/room-configuration/fixture-service");
    const bundle = join(this.root, "packages", options.name ?? `service-${version}`); mkdirSync(bundle);
    const manifest = JSON.parse(readFileSync(join(source, "manifest.json"), "utf8"));
    manifest.plugin_version = version;
    writeFileSync(join(bundle, "manifest.json"), JSON.stringify(manifest));
    copyFileSync(required("PLUGINSOURCE_SERVICE_BIN"), join(bundle, manifest.entrypoint.executable));
    if (options.notices !== false) writeFileSync(join(bundle, "THIRD_PARTY_NOTICES.txt"), "Controlled acceptance bundle.\n"); // a plugin bundle carries its notices
    if (options.defaults) {mkdirSync(join(bundle, "config-defaults")); writeFileSync(join(bundle, "config-defaults/settings.json"), JSON.stringify(options.defaults));}
    return this.pack(bundle);
  }
  managerPackage(): string {
    const bundle = join(this.root, "packages", "managed-agents-candidate");
    cpSync(required("TEAMUP_REAL_BROWSER_SESSION_MANAGER_BUNDLE"), bundle, {recursive: true});
    const manifest = JSON.parse(readFileSync(join(bundle, "manifest.json"), "utf8"));
    manifest.plugin_version = "0.2.0";
    writeFileSync(join(bundle, "manifest.json"), JSON.stringify(manifest));
    return this.pack(bundle);
  }
  corePackage(): string {
    const bundle = join(this.root, "packages", "core"); mkdirSync(bundle);
    copyFileSync(this.core, join(bundle, "teamup-core"));
    const target = join(this.root, "packages", "core.tar.gz");
    execFileSync("tar", ["-czf", target, "-C", bundle, "teamup-core"]); return target;
  }
  private pack(bundle: string): string {
    const target = `${bundle}.tar.gz`;
    execFileSync("tar", ["-czf", target, "-C", join(bundle, ".."), basename(bundle)]); return target;
  }
  fingerprint(file: string): string {return execFileSync("sha256sum", [file], {encoding: "utf8"}).split(/\s/)[0];}
  override async cleanup(): Promise<void> {
    try {await super.cleanup();} finally {
      this.packages?.closeAllConnections();
      if (this.packages) await new Promise<void>(done => this.packages!.close(() => done()));
    }
  }
}
