import {execFileSync, spawn, type ChildProcess} from "node:child_process";
import {createHash} from "node:crypto";
import {copyFileSync, cpSync, existsSync, mkdirSync, readFileSync, rmSync, writeFileSync} from "node:fs";
import {request as unixRequest, createServer, type ClientRequest, type ServerResponse} from "node:http";
import {join, resolve} from "node:path";

type CoreResult<T> = {status: number; body: T};
type Status = {state?: string; reachable?: boolean};
export type ProtocolMismatchLaunch = {launchURL: string; projectID: string; output: () => string; refusedAt: () => number;
  dropEvents: () => void; restoreEvents: () => void; refuseProtocol: () => void; refuseRoomProtocol: () => void; close: () => Promise<void>};

const required = (name: string): string => {
  const value = process.env[name];
  if (!value) throw new Error(`${name} is required for the real-room fixture`);
  return resolve(value);
};

const digest = (path: string): string => createHash("sha256").update(readFileSync(path)).digest("hex");

export class RealBrowserRoom {
  readonly root: string;
  readonly project: string;
  readonly profile: string;
  readonly evidence: string;
  readonly manager: string;
  readonly core: string;
  readonly webui: string;
  readonly bundle: string;
  readonly productPluginRoot: string;
  roomID = "";
  launchURL = "";
  browserOutput = "";
  browserProcess?: ChildProcess;

  constructor(projectName: string, pluginRoot: string) {
    this.productPluginRoot = process.env.TEAMUP_REAL_BROWSER_PRODUCT_PLUGIN_ROOT ? required("TEAMUP_REAL_BROWSER_PRODUCT_PLUGIN_ROOT") : pluginRoot;
    const scratch = required("TEAMUP_REAL_BROWSER_SCRATCH_ROOT");
    this.root = join(scratch, projectName);
    if (existsSync(this.root)) throw new Error(`scratch already exists: ${this.root}`);
    this.project = join(this.root, "project");
    this.profile = join(this.root, "profile");
    this.evidence = process.env.TEAMUP_REAL_BROWSER_EVIDENCE_ROOT ? join(required("TEAMUP_REAL_BROWSER_EVIDENCE_ROOT"), projectName) : join(this.root, "evidence");
    const binaries = join(this.root, "bin");
    this.bundle = join(this.root, "webui-bundle");
    for (const path of [this.root, this.project, this.profile, this.evidence, binaries, this.bundle,
      join(this.profile, "home"), join(this.profile, "config"), join(this.profile, "data"), join(this.profile, "state"), join(this.profile, "cache"), join(this.profile, "runtime")]) mkdirSync(path, {mode: 0o700});
    this.manager = join(binaries, "teamup");
    this.core = join(binaries, "teamup-core");
    this.webui = join(this.bundle, "teamup-webui");
    copyFileSync(required("TEAMUP_REAL_BROWSER_MANAGER_BIN"), this.manager, 0);
    copyFileSync(required("TEAMUP_REAL_BROWSER_CORE_BIN"), this.core, 0);
    copyFileSync(required("TEAMUP_REAL_BROWSER_WEBUI_BIN"), this.webui, 0);
    for (const name of ["manifest.json", "THIRD_PARTY_NOTICES.txt"]) copyFileSync(join(this.productPluginRoot, name), join(this.bundle, name));
    for (const dir of ["schemas", "config-defaults"]) cpSync(join(this.productPluginRoot, dir), join(this.bundle, dir), {recursive: true}); // the packaged settings schema and defaults
    for (const path of [this.manager, this.core, this.webui]) execFileSync("chmod", ["0700", path]);
  }

  private environment(extra: NodeJS.ProcessEnv = {}): NodeJS.ProcessEnv {
    return {...Object.fromEntries(Object.entries(process.env).filter(([key]) => !key.startsWith("TEAMUP_"))), HOME: join(this.profile, "home"),
      XDG_CONFIG_HOME: join(this.profile, "config"), XDG_DATA_HOME: join(this.profile, "data"),
      XDG_STATE_HOME: join(this.profile, "state"), XDG_CACHE_HOME: join(this.profile, "cache"),
      XDG_RUNTIME_DIR: join(this.profile, "runtime"), ...extra};
  }

  run(command: string, args: string[], cwd = this.project): string {
    return execFileSync(command, args, {cwd, encoding: "utf8", timeout: 90_000, env: this.environment()});
  }
  teamup(...args: string[]): string { return this.run(this.manager, args); }

  async start(pluginRoot: string): Promise<void> {
    this.teamup("init", this.project);
    this.teamup("install", this.core);
    this.teamup("install", this.bundle);
    this.teamup("start");
    this.roomID = (JSON.parse(readFileSync(join(this.project, ".teamup", "project.json"), "utf8")) as {project_id: string}).project_id;

    const protocol = await this.coreCall<{session_handle: string}>("POST", "/v1/sessions/operator", {attach_human: true, connector_protocol: 1});
    if (protocol.status !== 201 || !protocol.body.session_handle) throw new Error(`protocol-1 positive control failed: ${JSON.stringify(protocol)}`);
    const snapshot = await this.coreCall<{through_sequence: number}>("GET", "/v1/snapshot", undefined, protocol.body.session_handle);
    if (snapshot.status !== 200 || !Number.isSafeInteger(snapshot.body.through_sequence)) throw new Error(`positive-control snapshot failed: ${JSON.stringify(snapshot)}`);
    const closed = await this.coreCall("DELETE", "/v1/session", undefined, protocol.body.session_handle);
    if (closed.status !== 204) throw new Error(`positive-control close failed: ${JSON.stringify(closed)}`);

    const launchPath = join(this.evidence, "launch-url");
    const opener = join(this.root, "bin", "xdg-open");
    writeFileSync(opener, `#!/bin/sh\nprintf '%s\\n' "$1" > ${JSON.stringify(launchPath)}\n`, {mode: 0o700});
    this.browserProcess = spawn(this.manager, ["open"], {cwd: this.project,
      env: this.environment({PATH: `${join(this.root, "bin")}:${process.env.PATH ?? ""}`}), stdio: ["ignore", "pipe", "pipe"]});
    this.browserProcess.stdout?.on("data", (data: Buffer) => { this.browserOutput += data.toString("utf8"); });
    this.browserProcess.stderr?.on("data", (data: Buffer) => { this.browserOutput += data.toString("utf8"); });
    this.launchURL = await this.until(() => existsSync(launchPath) ? readFileSync(launchPath, "utf8").trim() || undefined : undefined);

    const assetHashes = Object.fromEntries(["app.css", "app.js", "index.html"].map(name => [name, digest(join(this.productPluginRoot, "assets", name))]));
    writeFileSync(join(this.evidence, "setup.json"), JSON.stringify({
      product_base: process.env.TEAMUP_REAL_BROWSER_PRODUCT_HEAD ?? "unspecified", room_id: this.roomID,
      protocol_1_positive: {status: protocol.status, snapshot_status: snapshot.status, through_sequence: snapshot.body.through_sequence, close_status: closed.status},
      binaries: {teamup: digest(this.manager), teamup_core: digest(this.core), teamup_webui: digest(this.webui)},
      shipping_files: {...assetHashes, manifest: digest(join(this.productPluginRoot, "manifest.json")), notices: digest(join(this.productPluginRoot, "THIRD_PARTY_NOTICES.txt"))}
    }, null, 2));
  }

  async until<T>(probe: () => T | undefined, milliseconds = 10_000): Promise<T> {
    const deadline = Date.now() + milliseconds;
    while (Date.now() < deadline) {
      const value = probe();
      if (value !== undefined) return value;
      await new Promise(done => setTimeout(done, 50));
    }
    throw new Error(`timed out waiting for the real-room fixture; browser=${this.browserOutput.slice(-2000)}`);
  }

  coreCall<T = Record<string, unknown>>(method: string, path: string, value?: unknown, handle?: string,
    headers: Record<string, string> = {}): Promise<CoreResult<T>> {
    const socketPath = `\0teamup-v1-u${process.getuid?.()}-${this.roomID}`;
    return new Promise((resolveCall, reject) => {
      const payload = value === undefined ? undefined : JSON.stringify(value);
      // Blocking CLI restart leaves Node's pooled Unix socket stale until the
      // event loop resumes. Each scratch control request owns one connection.
      const request = unixRequest({socketPath, agent: false, method, path, headers: {
        ...(payload ? {"Content-Type": "application/json", "Content-Length": Buffer.byteLength(payload)} : {}),
        ...(handle ? {Authorization: `TeamupSession ${handle}`} : {}), ...headers
      }}, response => {
        const chunks: Buffer[] = [];
        response.on("data", (chunk: Buffer) => chunks.push(chunk));
        response.on("end", () => {
          const raw = Buffer.concat(chunks).toString("utf8");
          resolveCall({status: response.statusCode ?? 0, body: raw ? JSON.parse(raw) as T : {} as T});
        });
      });
      request.on("error", reject);
      request.setTimeout(15_000, () => request.destroy(new Error(`core request timed out: ${method} ${path}`)));
      request.end(payload);
    });
  }

  stopRoom(): void { this.teamup("stop", "--force"); }
  startRoom(): void { this.teamup("start"); }
  status(): Status { return JSON.parse(this.teamup("status", "--json")) as Status; }

  async protocolMismatchLauncher(mutateProtocol = true, fault?: (request: import("node:http").IncomingMessage, response: ServerResponse, body: string) => Promise<boolean>, launcherEnv: NodeJS.ProcessEnv = {}): Promise<ProtocolMismatchLaunch> {
    // Preserve the real ID's validated terminal base32 character while using
    // a distinct namespace for this test-owned proxy endpoint.
    const fakeID = `prj_${this.roomID[4] === "0" ? "1" : "0"}${this.roomID.slice(5)}`;
    const fakeRoot = join(this.root, "protocol-mismatch-project");
    const fakeData = join(fakeRoot, ".teamup", "data", "plugins", "teamup.webui");
    mkdirSync(fakeData, {recursive: true});
    // The launcher reads the project's saved settings and checks them against the installed schema, as the manager launches it.
    mkdirSync(join(fakeRoot, ".teamup", "config"), {recursive: true});
    writeFileSync(join(fakeRoot, ".teamup", "config", "plugin.webui.json"), '{"listen_host":"127.0.0.1","port":0,"public_url":""}\n', {mode: 0o600});
    const proxyEndpoint = `@teamup-v1-u${process.getuid?.()}-${fakeID}`;
    const proxySocket = `\0${proxyEndpoint.slice(1)}`;
    const upstreamSocket = `\0teamup-v1-u${process.getuid?.()}-${this.roomID}`;
    let firstRefusalAt = 0, blockEvents = false, reportOldRoom = false;
    const upstreamRequests = new Set<ClientRequest>();
    const downstreamResponses = new Set<ServerResponse>();
    const eventRequests = new Set<ClientRequest>();
    const eventResponses = new Set<ServerResponse>();
    const proxy = createServer((incoming, outgoing) => {
      const chunks: Buffer[] = [];
      incoming.on("data", chunk => chunks.push(chunk));
      incoming.on("end", async () => {
        const body = Buffer.concat(chunks).toString();
        if (fault && await fault(incoming, outgoing, body)) return;
        // The launcher's own settings session is detached (attach_human false); only the sessions made for the browser (attach_human true) carry the fault.
        const operatorBootstrap = incoming.method === "POST" && incoming.url === "/v1/sessions/operator";
        let browserSession = false;
        if (operatorBootstrap) { try { browserSession = (JSON.parse(body) as {attach_human?: boolean}).attach_human === true; } catch { browserSession = false; } }
        const bootstrapRequest = operatorBootstrap && browserSession;
        const changed = mutateProtocol && bootstrapRequest ? body.replace('"connector_protocol":1', '"connector_protocol":0') : body;
        if (mutateProtocol && bootstrapRequest && changed === body) {
          outgoing.destroy(new Error("operator bootstrap did not carry connector_protocol 1")); return;
        }
        const events = incoming.method === "GET" && incoming.url?.split("?")[0] === "/v1/events";
        if (events && blockEvents) { outgoing.destroy(); return; }
        downstreamResponses.add(outgoing); if (events) eventResponses.add(outgoing);
        const headers = {...incoming.headers};
        if (headers["content-length"] !== undefined) headers["content-length"] = String(Buffer.byteLength(changed));
        const upstream = unixRequest({socketPath: upstreamSocket, path: incoming.url, method: incoming.method, headers}, response => {
          if (mutateProtocol && bootstrapRequest && (response.statusCode ?? 0) >= 400) {
            if (!firstRefusalAt) firstRefusalAt = Date.now();
            const capture: Buffer[] = [];
            response.on("data", chunk => capture.push(chunk));
            response.on("end", () => writeFileSync(join(this.evidence, "protocol-refusal.json"), JSON.stringify({at_ms: firstRefusalAt,
              mutation: "connector_protocol:1→0", status: response.statusCode, upstream_body: Buffer.concat(capture).toString()}, null, 2)));
          }
          if (reportOldRoom && bootstrapRequest && response.statusCode === 201) {
            // Fault only the successful bootstrap's room-version field. The
            // actual launcher checks its minimum, closes the issued handle,
            // and generates room_too_old itself; no 409 is fabricated.
            const chunks: Buffer[] = [];
            response.on("data", chunk => chunks.push(chunk));
            response.on("end", () => {
              const document = JSON.parse(Buffer.concat(chunks).toString()) as {session_handle?: string; connector_protocol?: number};
              if (!document.session_handle) {outgoing.destroy(new Error("bootstrap positive control has no handle"));return;}
              const original = document.connector_protocol ?? 1;
              document.connector_protocol = 0;
              const body = JSON.stringify(document);
              const headers = {...response.headers};delete headers["transfer-encoding"];headers["content-length"] = String(Buffer.byteLength(body));
              writeFileSync(join(this.evidence,"room-version-fault.json"),JSON.stringify({at_ms:Date.now(),upstream_status:201,original_protocol:original,reported_protocol:0,expected_launcher_minimum:1},null,2));
              outgoing.writeHead(201,headers);outgoing.end(body);
            });
            response.on("error",()=>outgoing.destroy());return;
          }
          outgoing.writeHead(response.statusCode ?? 502, response.headers);
          outgoing.flushHeaders(); response.pipe(outgoing);
          response.on("error", () => outgoing.destroy());
        });
        upstreamRequests.add(upstream); if (events) eventRequests.add(upstream);
        upstream.on("error", () => outgoing.destroy());
        outgoing.on("close", () => { upstream.destroy(); downstreamResponses.delete(outgoing); eventResponses.delete(outgoing); });
        upstream.on("close", () => { upstreamRequests.delete(upstream); eventRequests.delete(upstream); });
        upstream.end(changed || undefined);
      });
    });
    await new Promise<void>((resolveListen, reject) => { proxy.once("error", reject); proxy.listen({path: proxySocket}, resolveListen); });

    const launchPath = join(this.evidence, "protocol-mismatch-launch-url");
    const opener = join(this.root, "bin", "xdg-open");
    writeFileSync(opener, `#!/bin/sh\nprintf '%s\\n' "$1" > ${JSON.stringify(launchPath)}\n`, {mode: 0o700});
    const bootstrap = JSON.stringify({protocol_version: 2, project_id: fakeID, project_root: fakeRoot, socket_path: proxyEndpoint,
      plugin_id: "teamup.webui", config_path: fakeData, data_path: fakeData});
    let output = "";
    // The launcher reads its address from the room it talks to, which is the real room here; bind its own free port for this run only.
    const child = spawn(this.webui, ["--listen", "127.0.0.1:0"], {cwd: fakeRoot, env: this.environment({PATH: `${join(this.root, "bin")}:${process.env.PATH ?? ""}`, ...launcherEnv, TEAMUP_WEBUI_SETTINGS_SCHEMA: join(this.bundle, "schemas", "plugin.schema.json"), TEAMUP_CLIENT_BOOTSTRAP_FD: "3"}),
      stdio: ["ignore", "pipe", "pipe", "pipe"]});
    child.stdout?.on("data", (data: Buffer) => { output += data.toString("utf8"); });
    child.stderr?.on("data", (data: Buffer) => { output += data.toString("utf8"); });
    const bootstrapPipe = child.stdio[3];
    if (!bootstrapPipe || !("write" in bootstrapPipe)) throw new Error("Web UI bootstrap pipe was not created");
    bootstrapPipe.write(bootstrap); bootstrapPipe.end();
    const saveOutput = () => writeFileSync(join(this.evidence, "protocol-mismatch-webui.log"), output.replace(/\b[0-9A-HJKMNP-TV-Z]{4}-[0-9A-HJKMNP-TV-Z]{4}\b/g, "[redacted]"));
    writeFileSync(join(this.evidence, "proxy-launcher-process.json"), JSON.stringify({pid: child.pid, fake_project_id: fakeID, wire_socket: proxyEndpoint}, null, 2));
    const close = async () => {
      if (child.exitCode === null && child.signalCode === null) {
        const exited = new Promise<void>(done => child.once("exit", () => done())); child.kill("SIGTERM");
        await Promise.race([exited, new Promise<void>(done => setTimeout(done, 3000))]);
        if (child.exitCode === null && child.signalCode === null) {
          child.kill("SIGKILL"); await exited;
        }
      }
      for (const request of upstreamRequests) request.destroy(); for (const response of downstreamResponses) response.destroy();
      await new Promise<void>(done => proxy.close(() => done())); saveOutput();
    };
    let launchURL: string;
    try {
      launchURL = await this.until(() => existsSync(launchPath) ? readFileSync(launchPath, "utf8").trim() || undefined : undefined);
    } catch (error) {
      await close();
      throw new Error(`Secondary proxy launcher did not initialize: ${output.slice(-2000)}`, {cause: error});
    }
    return {launchURL, projectID: fakeID, output: () => output, refusedAt: () => firstRefusalAt,
      dropEvents: () => { blockEvents = true; for (const request of eventRequests) request.destroy(); for (const response of eventResponses) response.destroy(); },
      restoreEvents: () => { blockEvents = false; }, refuseProtocol: () => { mutateProtocol = true; }, refuseRoomProtocol: () => { reportOldRoom = true; }, close};
  }

  async cleanup(): Promise<void> {
    const started = new Date().toISOString();
    if (this.browserProcess && this.browserProcess.exitCode === null && this.browserProcess.signalCode === null) {
      const exited = new Promise<void>(done => this.browserProcess?.once("exit", () => done()));
      this.browserProcess.kill("SIGTERM");
      await Promise.race([exited, new Promise<void>(done => setTimeout(done, 3000))]);
      if (this.browserProcess.exitCode === null && this.browserProcess.signalCode === null) throw new Error(`Web UI did not exit; scratch retained at ${this.root}`);
    }
    let down = "not_started";
    if (this.roomID) { this.stopRoom(); down = "stopped"; }
    const after = this.roomID ? this.status() : undefined;
    if (after?.reachable) throw new Error("Owned test room remains reachable after cleanup");
    writeFileSync(join(this.evidence, "browser.log"), this.browserOutput.replace(/\b[0-9A-HJKMNP-TV-Z]{4}-[0-9A-HJKMNP-TV-Z]{4}\b/g, "[redacted]"));
    // The room's own log is evidence: an unmapped error shows here and nowhere else.
    const roomLog = join(this.project, ".teamup", "logs", "server.log");
    if (existsSync(roomLog)) writeFileSync(join(this.evidence, "server.log"), readFileSync(roomLog, "utf8").replace(/\b[0-9A-HJKMNP-TV-Z]{4}-[0-9A-HJKMNP-TV-Z]{4}\b/g, "[redacted]"));
    const ledgerDir = join(this.root, "service-state");
    if (existsSync(ledgerDir)) cpSync(ledgerDir, join(this.evidence, "service-state"), {recursive: true});
    const pluginConfig = join(this.project, ".teamup", "config", "plugins");
    if (existsSync(pluginConfig)) cpSync(pluginConfig, join(this.evidence, "plugin-config"), {recursive: true});
    const pluginLogs = join(this.project, ".teamup", "logs", "plugins");
    if (existsSync(pluginLogs)) cpSync(pluginLogs, join(this.evidence, "plugin-logs"), {recursive: true});
    const externalEvidence = !this.evidence.startsWith(this.root + "/");
    if (externalEvidence) rmSync(this.root, {recursive: true, force: true});
    writeFileSync(join(this.evidence, "cleanup.json"), JSON.stringify({started_at: started, finished_at: new Date().toISOString(), webui_exit: this.browserProcess?.exitCode, room: down, status_after: after, scratch_removed: externalEvidence && !existsSync(this.root), scratch_retained: externalEvidence ? null : this.root}, null, 2));
  }
}
