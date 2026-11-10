import {execFileSync} from "node:child_process";
import {mkdirSync} from "node:fs";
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
    await this.start(productRoot);
    this.teamup("install", required("PLUGINPAGE_MANAGER_BUNDLE"));
  }
  async operator(): Promise<string> {
    const op = await this.coreCall<{session_handle: string}>("POST", "/v1/sessions/operator", {attach_human: true, connector_protocol: 1});
    expect(op.status, "setup: real operator session").toBe(201); return op.body.session_handle;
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
