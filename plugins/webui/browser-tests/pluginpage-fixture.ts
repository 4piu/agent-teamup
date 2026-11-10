import {execFileSync, spawn, type ChildProcess} from "node:child_process";
import {copyFileSync, cpSync, existsSync, mkdirSync, readFileSync, readdirSync, readlinkSync, rmSync, statSync, writeFileSync} from "node:fs";
import {dirname, join, resolve} from "node:path";
import {expect, type Page} from "@playwright/test";
import {pairFromTerminal} from "./auth-helpers";
import {W6RealRoom} from "./w6-real-fixture";
import {createHash} from "node:crypto";
import {PluginReleaseServer} from "./pluginpage-release-server";

// Preserve the installer's private directory permissions in scratch copies.
process.umask(0o077);

export const productRoot = resolve(import.meta.dirname, "..");
export class PluginPageRoom extends W6RealRoom {
  release?: PluginReleaseServer;
  sourcePlugins: string[] = [];
  private roomStartedAt = 0;
  override startRoom(): void {this.roomStartedAt = Date.now(); super.startRoom();}
  protectProject(): void {
    this.teamup("protect", "on");
    expect(JSON.parse(readFileSync(join(this.project, ".teamup/project.json"), "utf8")).protected, "fixture is actually protected").toBe(true);
  }
  private isolatedEnvironment(): NodeJS.ProcessEnv {
    const env = Object.fromEntries(Object.entries(process.env).filter(([k]) => !k.startsWith("TEAMUP_") && !["CODEX_HOME", "CLAUDE_CONFIG_DIR"].includes(k)));
    return {...env,
      HOME: join(this.profile, "home"), XDG_CONFIG_HOME: join(this.profile, "config"), XDG_DATA_HOME: join(this.profile, "data"),
      XDG_STATE_HOME: join(this.profile, "state"), XDG_CACHE_HOME: join(this.profile, "cache"), XDG_RUNTIME_DIR: join(this.profile, "runtime"),
      PATH: `${join(this.root, "bin")}:${process.env.PATH ?? ""}`,
      ...(this.release ? {TEAMUP_RELEASE_API_BASE: this.release.base, SSL_CERT_FILE: this.release.ca} : {})};
  }
  override run(command: string, args: string[], cwd = this.project): string {
    return execFileSync(command, args, {cwd, encoding: "utf8", timeout: 90_000, env: this.isolatedEnvironment()});
  }
  async setup(sourcePlugins: string[] = []): Promise<void> {
    this.sourcePlugins = sourcePlugins;
    this.release = new PluginReleaseServer(join(this.root, "releases")); await this.release.start();
    this.release.addBundle("webui", this.bundle);
    this.release.addBundle("session-manager", required("PLUGINPAGE_MANAGER_BUNDLE"));
    this.release.addBundle("discord-bridge", required("PLUGINPAGE_BRIDGE_BUNDLE"));
    await this.start(productRoot);
    if (!sourcePlugins.length) this.teamup("install", required("PLUGINPAGE_MANAGER_BUNDLE"));
  }
  override async start(pluginRoot: string): Promise<void> {
    if (!this.sourcePlugins.length) {await super.start(pluginRoot); return;}
    this.teamup("init", this.project);
    const seed = required("PLUGINPAGE_SOURCE_SEED");
    for (const name of ["toolchain.json", "plugin-bundles.json", "programs"]) {
      cpSync(join(seed, ".teamup", name), join(this.project, ".teamup", name), {recursive: true, preserveTimestamps: true, verbatimSymlinks: true});
    }
    // The seed was installed by the real --from path without running a room.
    // Each room keeps its freshly initialized binding and starts no shared ID.
    if (!this.sourcePlugins.includes("discord-bridge")) this.teamup("plugin", "remove", "teamup.discord-bridge");
    const toolchain = JSON.parse(readFileSync(join(this.project, ".teamup/toolchain.json"), "utf8"));
    for (const name of this.sourcePlugins) expect(toolchain.plugins[`teamup.${name}`].source.kind, "source-installed fixture provenance").toBe("dir");
    this.startRoom();
    this.roomID = JSON.parse(readFileSync(join(this.project, ".teamup/project.json"), "utf8")).project_id;
    const op = await this.operator();
    const snapshot = await this.coreCall("GET", "/v1/snapshot", undefined, op);
    expect(snapshot.status, "source fixture positive control").toBe(200);
    await this.coreCall("DELETE", "/v1/session", undefined, op);
    const selections = Object.fromEntries(Object.entries(toolchain.plugins).map(([id, selected]) => {
      const path = join(this.project, (selected as {manifest: string}).manifest);
      const manifest = JSON.parse(readFileSync(path, "utf8"));
      const ancestors: Record<string, unknown> = {};
      for (let dir = dirname(path); ; dir = dirname(dir)) {ancestors[dir] = statSync(dir); if (dir === dirname(dir)) break;}
      const hash = (file: string) => createHash("sha256").update(readFileSync(file)).digest("hex");
      return [id, {path, manifest, ancestors, manifest_sha256: hash(path), executable_sha256: hash(join(path, "..", manifest.entrypoint.executable)), stat: statSync(path), executable: statSync(join(path, "..", manifest.entrypoint.executable))}];
    }));
    writeFileSync(join(this.evidence, "source-launch-diagnostic.json"), JSON.stringify({selections, list: this.teamup("plugin", "list", "--json"), status: (await this.coreCall("GET", "/v1/plugins", undefined, await this.operator())).body}, null, 2));
    await this.launchClient();
    writeFileSync(join(this.evidence, "source-setup.json"), JSON.stringify({room_id: this.roomID, source_toolchain: toolchain}, null, 2));
  }
  async launchClient(): Promise<void> {
    this.browserOutput = "";
    const launchPath = join(this.evidence, "launch-url"); rmSync(launchPath, {force: true});
    const opener = join(this.root, "bin/xdg-open");
    // Fixture paths use only controlled ASCII components.
    writeFileSync(opener, `#!/bin/sh\nprintf '%s\\n' "$1" > '${launchPath}'\n`, {mode: 0o700});
    this.browserProcess = spawn(this.manager, ["webui"], {cwd: this.project, env: this.isolatedEnvironment(), stdio: ["ignore", "pipe", "pipe"]});
    this.browserProcess.stdout?.on("data", data => {this.browserOutput += data.toString();});
    this.browserProcess.stderr?.on("data", data => {this.browserOutput += data.toString();});
    this.launchURL = await this.until(() => existsSync(launchPath) ? readFileSync(launchPath, "utf8").trim() || undefined : undefined);
  }
  async stopClient(): Promise<void> {
    const child = this.browserProcess;
    if (!child || child.exitCode !== null || child.signalCode !== null) return;
    const exit = new Promise<void>(done => child.once("exit", () => done()));
    child.kill("SIGTERM"); await Promise.race([exit, new Promise<void>(done => setTimeout(done, 3000))]);
    expect(child.exitCode !== null || child.signalCode !== null, "foreground client exits on terminal stop").toBe(true);
  }
  clientExecutables(): Array<{pid: number; executable: string}> {
    const result: Array<{pid: number; executable: string}> = [];
    const visit = (pid: number) => {
      try {
        result.push({pid, executable: readlinkSync(`/proc/${pid}/exe`).replace(/ \(deleted\)$/, "")});
        // Go may start a child from any OS thread, not just its leader thread.
        const children = new Set<number>();
        for (const tid of readdirSync(`/proc/${pid}/task`)) {
          try {
            const listed = readFileSync(`/proc/${pid}/task/${tid}/children`, "utf8").trim();
            for (const child of listed ? listed.split(/\s+/) : []) children.add(Number(child));
          } catch { /* An idle Go thread can exit while inspecting its children. */ }
        }
        for (const child of [...children].sort((a, b) => a - b)) visit(child);
      } catch (error) {writeFileSync(join(this.evidence, `process-${pid}-inspection-error.txt`), String(error));}
    };
    if (this.browserProcess?.pid) visit(this.browserProcess.pid); return result;
  }
  async operator(): Promise<string> {
    const op = await this.coreCall<{session_handle: string}>("POST", "/v1/sessions/operator", {attach_human: true, connector_protocol: 1});
    expect(op.status, "setup: real operator session").toBe(201); return op.body.session_handle;
  }
  async startTwoWorkers(): Promise<{operator: string; memberIDs: string[]}> {
    const fake = join(this.root, "bin", "fake-claude"); copyFileSync(required("PLUGINPAGE_FAKE_CLAUDE"), fake);
    const config = join(this.project, ".teamup/config"); mkdirSync(join(config, "plugins"), {recursive: true});
    writeFileSync(join(config, "plugins/teamup.session-manager.json"), JSON.stringify({claude_binary: fake, restart_policy: {default: "last_state"}}), {mode: 0o600});
    writeFileSync(join(config, "templates.json"), JSON.stringify({"pp-worker": {adapter: "claude-stream-json", model: "sonnet", reasoning_effort: "medium"}}), {mode: 0o600});
    // Restart the scratch room to load the plugin-owned launch configuration.
    this.stopRoom(); this.startRoom();
    this.teamup("plugin", "enable", "teamup.session-manager", "--json");
    const operator = await this.operator();
    let host = "";
    await expect.poll(async () => {
      const result = await this.coreCall<{hosts: Array<{host_id: string; report: unknown}>}>("GET", "/v1/hosts", undefined, operator);
      host = result.body.hosts?.find(h => h.report)?.host_id ?? ""; return Boolean(host);
    }, {timeout: 30_000}).toBe(true);
    const memberIDs: string[] = [];
    for (let i = 1; i <= 2; i++) {
      const created = await this.coreCall<{member_id: string; command: {command_id: string}}>("POST", "/v1/workers", {kind: "create", idempotency_key: `pp-create-${i}`,
        args: {host, template: "pp-worker", folder: this.project, model: "sonnet", effort: "medium", display_name: `PP Agent ${i}`, description: "", autocompact: "auto"}}, operator);
      expect(created.status, "setup: real host creates model-free worker").toBe(201);
      memberIDs.push(created.body.member_id);
    }
    await this.expectWorkersRunning(operator, memberIDs); return {operator, memberIDs};
  }
  nativeConversations(): Array<{member: string; conversation: string}> {
    const launches = readdirSync(join(this.root, "bin/records")).filter(name => name.startsWith("launch-")).sort();
    const identities = new Map<string, string>();
    for (const name of launches) {
      const record = JSON.parse(readFileSync(join(this.root, "bin/records", name), "utf8"));
      if (!record.env.TEAMUP_MANAGED_MEMBER) continue; // Adapter capability probes have no conversation.
      const args: string[] = record.args;
      const flag = args.includes("--resume") ? "--resume" : "--session-id";
      const conversation = args[args.indexOf(flag) + 1];
      expect(args.includes(flag), "real host provides native conversation identity").toBe(true);
      identities.set(record.env.TEAMUP_MANAGED_MEMBER, conversation);
    }
    return [...identities].map(([member, conversation]) => ({member, conversation})).sort((a, b) => a.member.localeCompare(b.member));
  }
  async expectWorkersRunning(operator: string, ids: string[]): Promise<void> {
    await expect.poll(async () => {
      const plugins = await this.coreCall<{plugins: Array<{plugin_id: string; runtime_state?: string}>}>("GET", "/v1/plugins", undefined, operator);
      return plugins.body.plugins?.find(p => p.plugin_id === "teamup.session-manager")?.runtime_state;
    }, {timeout: 40_000}).toBe("running");
    for (const id of ids) await expect.poll(async () => {
      const member = await this.coreCall<{worker?: {state: string; reported_at: string}}>("GET", `/v1/members/${id}`, undefined, operator);
      const worker = member.body.worker;
      return worker && Date.parse(worker.reported_at) >= this.roomStartedAt ? worker.state : undefined;
    }, {timeout: 40_000}).toBe("running");
  }
  override async cleanup(): Promise<void> {try {await super.cleanup();} finally {await this.release?.close();}}
}
export function required(name: string): string {const value = process.env[name]; if (!value) throw new Error(`${name} required`); return resolve(value);}
export async function openPlugins(page: Page, room: PluginPageRoom, launchURL = room.launchURL, terminalOutput = () => room.browserOutput) {
  await pairFromTerminal(page, launchURL, terminalOutput);
  await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
  await page.getByRole("button", {name: "Settings", exact: true}).click();
  const panel = page.getByRole("dialog", {name: "Settings", exact: true});
  await panel.getByRole("tab", {name: "Plugins", exact: true}).click(); return panel;
}
