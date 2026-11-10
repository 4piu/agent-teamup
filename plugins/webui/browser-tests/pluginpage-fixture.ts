import {execFileSync} from "node:child_process";
import {copyFileSync, mkdirSync, writeFileSync} from "node:fs";
import {join, resolve} from "node:path";
import {expect, type Page} from "@playwright/test";
import {pairFromTerminal} from "./auth-helpers";
import {W6RealRoom} from "./w6-real-fixture";
import {PluginReleaseServer} from "./pluginpage-release-server";

export const productRoot = resolve(import.meta.dirname, "..");
export class PluginPageRoom extends W6RealRoom {
  release?: PluginReleaseServer;
  override run(command: string, args: string[], cwd = this.project): string {
    const env = Object.fromEntries(Object.entries(process.env).filter(([k]) => !k.startsWith("TEAMUP_") && !["CODEX_HOME", "CLAUDE_CONFIG_DIR"].includes(k)));
    return execFileSync(command, args, {cwd, encoding: "utf8", timeout: 90_000, env: {...env,
      HOME: join(this.profile, "home"), XDG_CONFIG_HOME: join(this.profile, "config"), XDG_DATA_HOME: join(this.profile, "data"),
      XDG_STATE_HOME: join(this.profile, "state"), XDG_CACHE_HOME: join(this.profile, "cache"), XDG_RUNTIME_DIR: join(this.profile, "runtime"),
      PATH: `${join(this.root, "bin")}:${process.env.PATH ?? ""}`,
      ...(this.release ? {TEAMUP_RELEASE_API_BASE: this.release.base, SSL_CERT_FILE: this.release.ca} : {})}});
  }
  async setup(): Promise<void> {
    this.release = new PluginReleaseServer(join(this.root, "releases")); await this.release.start();
    this.release.addBundle("webui", this.bundle);
    this.release.addBundle("session-manager", required("PLUGINPAGE_MANAGER_BUNDLE"));
    this.release.addBundle("discord-bridge", required("PLUGINPAGE_BRIDGE_BUNDLE"));
    await this.start(productRoot);
    this.teamup("install", required("PLUGINPAGE_MANAGER_BUNDLE"));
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
  async expectWorkersRunning(operator: string, ids: string[]): Promise<void> {
    for (const id of ids) await expect.poll(async () => {
      const member = await this.coreCall<{worker?: {state: string}}>("GET", `/v1/members/${id}`, undefined, operator);
      return member.body.worker?.state;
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
