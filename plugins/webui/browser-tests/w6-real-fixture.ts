import {execFileSync, spawn, type ChildProcess} from "node:child_process";
import {createHash} from "node:crypto";
import {copyFileSync, existsSync, mkdirSync, readFileSync, writeFileSync} from "node:fs";
import {request as unixRequest} from "node:http";
import {createConnection, createServer, type Server} from "node:net";
import {join, resolve} from "node:path";

type CoreResult<T> = {status: number; body: T};
type Status = {state?: string; reachable?: boolean};
export type ProtocolMismatchLaunch = {launchURL: string; output: () => string; close: () => Promise<void>};

const required = (name: string): string => {
  const value = process.env[name];
  if (!value) throw new Error(`${name} is required for the W-6 real-room fixture`);
  return resolve(value);
};

const digest = (path: string): string => createHash("sha256").update(readFileSync(path)).digest("hex");

export class W6RealRoom {
  readonly root: string;
  readonly project: string;
  readonly profile: string;
  readonly evidence: string;
  readonly manager: string;
  readonly core: string;
  readonly webui: string;
  readonly bundle: string;
  roomID = "";
  launchURL = "";
  browserOutput = "";
  browserProcess?: ChildProcess;

  constructor(projectName: string, pluginRoot: string) {
    const scratch = required("TEAMUP_W6_SCRATCH_ROOT");
    this.root = join(scratch, projectName);
    if (existsSync(this.root)) throw new Error(`W-6 scratch already exists: ${this.root}`);
    this.project = join(this.root, "project");
    this.profile = join(this.root, "profile");
    this.evidence = join(this.root, "evidence");
    const binaries = join(this.root, "bin");
    this.bundle = join(this.root, "webui-bundle");
    for (const path of [this.root, this.project, this.profile, this.evidence, binaries, this.bundle,
      join(this.profile, "config"), join(this.profile, "data"), join(this.profile, "state"), join(this.profile, "cache"), join(this.profile, "runtime")]) mkdirSync(path);
    this.manager = join(binaries, "teamup");
    this.core = join(binaries, "teamup-core");
    this.webui = join(this.bundle, "teamup-webui");
    copyFileSync(required("TEAMUP_W6_MANAGER_BIN"), this.manager, 0);
    copyFileSync(required("TEAMUP_W6_CORE_BIN"), this.core, 0);
    copyFileSync(required("TEAMUP_W6_WEBUI_BIN"), this.webui, 0);
    for (const name of ["manifest.json", "THIRD_PARTY_NOTICES.txt"]) copyFileSync(join(pluginRoot, name), join(this.bundle, name));
    for (const path of [this.manager, this.core, this.webui]) execFileSync("chmod", ["0700", path]);
  }

  private environment(extra: NodeJS.ProcessEnv = {}): NodeJS.ProcessEnv {
    return {...process.env,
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
    this.teamup("server", "up", "-d");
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
    this.browserProcess = spawn(this.manager, ["webui"], {cwd: this.project,
      env: this.environment({PATH: `${join(this.root, "bin")}:${process.env.PATH ?? ""}`}), stdio: ["ignore", "pipe", "pipe"]});
    this.browserProcess.stdout?.on("data", (data: Buffer) => { this.browserOutput += data.toString("utf8"); });
    this.browserProcess.stderr?.on("data", (data: Buffer) => { this.browserOutput += data.toString("utf8"); });
    this.launchURL = await this.until(() => existsSync(launchPath) ? readFileSync(launchPath, "utf8").trim() || undefined : undefined);

    const assetHashes = Object.fromEntries(["app.css", "app.js", "index.html"].map(name => [name, digest(join(pluginRoot, "assets", name))]));
    writeFileSync(join(this.evidence, "setup.json"), JSON.stringify({
      product_base: "745dadf090afa528d8e2ad8700d2343b45ea9e1b", room_id: this.roomID,
      protocol_1_positive: {status: protocol.status, snapshot_status: snapshot.status, through_sequence: snapshot.body.through_sequence, close_status: closed.status},
      binaries: {teamup: digest(this.manager), teamup_core: digest(this.core), teamup_webui: digest(this.webui)},
      shipping_files: {...assetHashes, manifest: digest(join(pluginRoot, "manifest.json")), notices: digest(join(pluginRoot, "THIRD_PARTY_NOTICES.txt"))}
    }, null, 2));
  }

  async until<T>(probe: () => T | undefined, milliseconds = 10_000): Promise<T> {
    const deadline = Date.now() + milliseconds;
    while (Date.now() < deadline) {
      const value = probe();
      if (value !== undefined) return value;
      await new Promise(done => setTimeout(done, 50));
    }
    throw new Error(`timed out waiting for W-6 fixture; browser=${this.browserOutput.slice(-2000)}`);
  }

  coreCall<T = Record<string, unknown>>(method: string, path: string, value?: unknown, handle?: string,
    headers: Record<string, string> = {}): Promise<CoreResult<T>> {
    const socketPath = `\0teamup-v1-u${process.getuid?.()}-${this.roomID}`;
    return new Promise((resolveCall, reject) => {
      const payload = value === undefined ? undefined : JSON.stringify(value);
      const request = unixRequest({socketPath, method, path, headers: {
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

  stopRoom(): void { this.teamup("server", "down", "--force"); }
  startRoom(): void { this.teamup("server", "up", "-d"); }
  status(): Status { return JSON.parse(this.teamup("server", "status", "--json")) as Status; }

  async protocolMismatchLauncher(): Promise<ProtocolMismatchLaunch> {
    const fakeID = "prj_00000000000000000000000001";
    const fakeRoot = join(this.root, "protocol-mismatch-project");
    const fakeData = join(fakeRoot, ".teamup", "data", "plugins", "teamup.webui");
    mkdirSync(fakeData, {recursive: true});
    const proxySocket = `\0teamup-v1-u${process.getuid?.()}-${fakeID}`;
    const upstreamSocket = `\0teamup-v1-u${process.getuid?.()}-${this.roomID}`;
    const proxy: Server = createServer(client => {
      let buffered = Buffer.alloc(0); let forwarded = false;
      client.on("data", chunk => {
        if (forwarded) return;
        buffered = Buffer.concat([buffered, chunk]);
        const end = buffered.indexOf("\r\n\r\n");
        if (end < 0) return;
        const match = buffered.subarray(0, end).toString("utf8").match(/\r\nContent-Length:\s*(\d+)/i);
        const length = match ? Number(match[1]) : 0;
        if (buffered.length < end + 4 + length) return;
        forwarded = true;
        const header = buffered.subarray(0, end + 4).toString("utf8");
        const body = buffered.subarray(end + 4, end + 4 + length).toString("utf8");
        const changed = header.startsWith("POST /v1/sessions/operator ") ? body.replace('"connector_protocol":1', '"connector_protocol":2') : body;
        if (header.startsWith("POST /v1/sessions/operator ") && changed === body) {
          client.destroy(new Error("operator bootstrap did not carry connector_protocol 1")); return;
        }
        const upstream = createConnection({path: upstreamSocket});
        upstream.on("connect", () => {
          upstream.write(Buffer.concat([Buffer.from(header + changed), buffered.subarray(end + 4 + length)]));
          client.pipe(upstream); upstream.pipe(client);
        });
        upstream.on("error", error => client.destroy(error)); client.on("error", () => upstream.destroy());
      });
    });
    await new Promise<void>((resolveListen, reject) => { proxy.once("error", reject); proxy.listen({path: proxySocket}, resolveListen); });

    const launchPath = join(this.evidence, "protocol-mismatch-launch-url");
    const opener = join(this.root, "bin", "xdg-open");
    writeFileSync(opener, `#!/bin/sh\nprintf '%s\\n' "$1" > ${JSON.stringify(launchPath)}\n`, {mode: 0o700});
    const bootstrap = JSON.stringify({protocol_version: 2, project_id: fakeID, project_root: fakeRoot, socket_path: proxySocket,
      plugin_id: "teamup.webui", config_path: fakeData, data_path: fakeData});
    let output = "";
    const child = spawn(this.webui, [], {cwd: fakeRoot, env: this.environment({PATH: `${join(this.root, "bin")}:${process.env.PATH ?? ""}`, TEAMUP_CLIENT_BOOTSTRAP_FD: "3"}),
      stdio: ["ignore", "pipe", "pipe", "pipe"]});
    child.stdout?.on("data", (data: Buffer) => { output += data.toString("utf8"); });
    child.stderr?.on("data", (data: Buffer) => { output += data.toString("utf8"); });
    const bootstrapPipe = child.stdio[3];
    if (!bootstrapPipe || !("write" in bootstrapPipe)) throw new Error("Web UI bootstrap pipe was not created");
    bootstrapPipe.write(bootstrap); bootstrapPipe.end();
    const launchURL = await this.until(() => existsSync(launchPath) ? readFileSync(launchPath, "utf8").trim() || undefined : undefined);
    return {launchURL, output: () => output, close: async () => {
      if (child.exitCode === null && child.signalCode === null) {
        const exited = new Promise<void>(done => child.once("exit", () => done())); child.kill("SIGTERM");
        await Promise.race([exited, new Promise<void>(done => setTimeout(done, 3000))]);
      }
      await new Promise<void>(done => proxy.close(() => done()));
      writeFileSync(join(this.evidence, "protocol-mismatch-webui.log"), output);
    }};
  }

  async cleanup(): Promise<void> {
    const started = new Date().toISOString();
    if (this.browserProcess && this.browserProcess.exitCode === null && this.browserProcess.signalCode === null) {
      const exited = new Promise<void>(done => this.browserProcess?.once("exit", () => done()));
      this.browserProcess.kill("SIGTERM");
      await Promise.race([exited, new Promise<void>(done => setTimeout(done, 3000))]);
      if (this.browserProcess.exitCode === null && this.browserProcess.signalCode === null) throw new Error(`W-6 Web UI did not exit; scratch retained at ${this.root}`);
    }
    let down = "not_started";
    if (this.roomID) { this.stopRoom(); down = "stopped"; }
    writeFileSync(join(this.evidence, "browser.log"), this.browserOutput);
    writeFileSync(join(this.evidence, "cleanup.json"), JSON.stringify({started_at: started, finished_at: new Date().toISOString(), webui_exit: this.browserProcess?.exitCode, room: down, scratch_retained: this.root}, null, 2));
  }
}
