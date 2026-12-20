import {expectComposerText} from "./composer-editor-helpers";
// One scratch room and Web UI built from this checkout.
import {execFileSync, spawn, type ChildProcess} from "node:child_process";
import {cpSync, appendFileSync, copyFileSync, existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync} from "node:fs";
import {request as unixRequest} from "node:http";
import {tmpdir} from "node:os";
import {dirname, join, resolve} from "node:path";
import {fileURLToPath} from "node:url";
import {expect, type Browser, type Page} from "@playwright/test";
import {chooseRecipient, clearDefaultRecipients} from "./composer-helpers";

const pluginRoot = resolve(dirname(fileURLToPath(import.meta.url)), "..");
const repositoryRoot = resolve(pluginRoot, "../..");

export type CoreResult<T> = {status: number; body: T};

export class PolishRoom {
  artifacts = ""; project = ""; manager = ""; launchURL = ""; roomID = "";
  /** What the Web UI launcher has printed so far (pairing codes), kept in a file so test workers can read it. */
  get browserOutput(): string { const path = join(this.artifacts, "browser.log"); return existsSync(path) ? readFileSync(path, "utf8") : ""; }
  private browserProcess?: ChildProcess;
  private keys = 0;

  /** A test worker's view of the room the global setup started. */
  static attach(state: {artifacts: string; project: string; manager: string; launchURL: string; roomID: string}): PolishRoom {
    return Object.assign(new PolishRoom(), state);
  }
  state() { return {artifacts: this.artifacts, project: this.project, manager: this.manager, launchURL: this.launchURL, roomID: this.roomID}; }

  private environment(extra: NodeJS.ProcessEnv = {}): NodeJS.ProcessEnv {
    const profile = join(this.artifacts, "profile");
    const home = {HOME: join(profile, "home"), XDG_CONFIG_HOME: join(profile, "config"), XDG_DATA_HOME: join(profile, "data"),
      XDG_STATE_HOME: join(profile, "state"), XDG_CACHE_HOME: join(profile, "cache"), XDG_RUNTIME_DIR: join(profile, "runtime")};
    for (const path of Object.values(home)) mkdirSync(path, {recursive: true, mode: 0o700});
    return {...Object.fromEntries(Object.entries(process.env).filter(([key]) => !key.startsWith("TEAMUP_"))),
      GOWORK: "off", GOTOOLCHAIN: "local", GOPROXY: "off", GOSUMDB: "off", ...home, ...extra};
  }
  private run(command: string, args: string[], cwd: string): string {
    return execFileSync(command, args, {cwd, encoding: "utf8", timeout: 120_000, env: this.environment()});
  }
  teamup(...args: string[]): string { return this.run(this.manager, args, this.project); }

  /** Builds the three binaries from this checkout and starts a room and its Web UI in a fresh scratch folder. */
  async start(): Promise<void> {
    const base = process.env.TEAMUP_REAL_BROWSER_SCRATCH_ROOT ?? process.env.TEAMUP_POLISH_SCRATCH ?? tmpdir();
    mkdirSync(base, {recursive: true});
    this.artifacts = mkdtempSync(join(base, "teamup-pagepolish-"));
    this.project = join(this.artifacts, "project");
    const bin = join(this.artifacts, "bin"); const bundle = join(this.artifacts, "webui-bundle");
    mkdirSync(this.project); mkdirSync(bin); mkdirSync(bundle);
    this.manager = join(bin, "teamup");
    const core = join(bin, "teamup-core");
    const prebuilt = process.env.TEAMUP_REAL_BROWSER_MANAGER_BIN; // the default runner builds this checkout's binaries once
    if (prebuilt) {
      copyFileSync(prebuilt, this.manager); copyFileSync(process.env.TEAMUP_REAL_BROWSER_CORE_BIN!, core); copyFileSync(process.env.TEAMUP_REAL_BROWSER_WEBUI_BIN!, join(bundle, "teamup-webui"));
      for (const path of [this.manager, core, join(bundle, "teamup-webui")]) execFileSync("chmod", ["0700", path]);
    } else {
      this.run("go", ["build", "-o", this.manager, "./cmd/teamup"], repositoryRoot);
      this.run("go", ["build", "-o", core, "./cmd/teamup-core"], repositoryRoot);
      this.run("go", ["build", "-o", join(bundle, "teamup-webui"), "./cmd/teamup-webui"], pluginRoot);
    }
    for (const name of ["manifest.json", "THIRD_PARTY_NOTICES.txt"]) copyFileSync(join(pluginRoot, name), join(bundle, name));
    for (const dir of ["schemas", "config-defaults"]) cpSync(join(pluginRoot, dir), join(bundle, dir), {recursive: true}); // the packaged settings schema and defaults
    this.teamup("init", this.project); this.teamup("install", core); this.teamup("install", bundle);
    this.teamup("start");
    this.roomID = (JSON.parse(readFileSync(join(this.project, ".teamup", "project.json"), "utf8")) as {project_id: string}).project_id;
    await this.startWebUI(bin);
  }

  private async startWebUI(bin: string): Promise<void> {
    const launchPath = join(this.artifacts, "launch-url");
    writeFileSync(join(bin, "xdg-open"), `#!/bin/sh\nprintf '%s\\n' "$1" > ${JSON.stringify(launchPath)}\n`, {mode: 0o700});
    this.browserProcess = spawn(this.manager, ["open"], {cwd: this.project, env: this.environment({PATH: `${bin}:${process.env.PATH ?? ""}`}), stdio: ["ignore", "pipe", "pipe"]});
    for (const stream of [this.browserProcess.stdout, this.browserProcess.stderr]) stream?.on("data", (data: Buffer) => appendFileSync(join(this.artifacts, "browser.log"), data));
    const deadline = Date.now() + 15_000;
    while (!existsSync(launchPath) || !readFileSync(launchPath, "utf8").trim()) {
      if (Date.now() > deadline) throw new Error(`the Web UI did not print its address: ${this.browserOutput.slice(-1500)}`);
      await new Promise(done => setTimeout(done, 50));
    }
    this.launchURL = readFileSync(launchPath, "utf8").trim();
  }

  /** Stops the Web UI and the room by their own handles and removes the scratch folder. */
  async stop(): Promise<void> {
    const child = this.browserProcess;
    if (child && child.exitCode === null && child.signalCode === null) {
      const exited = new Promise<void>(done => child.once("exit", () => done()));
      child.kill("SIGTERM");
      await Promise.race([exited, new Promise<void>(done => setTimeout(done, 3000))]);
      if (child.exitCode === null && child.signalCode === null) child.kill("SIGKILL");
    }
    if (this.manager && existsSync(join(this.project, ".teamup", "project.json"))) this.teamup("stop", "--force");
    if (this.artifacts.includes("teamup-pagepolish-")) rmSync(this.artifacts, {recursive: true, force: true});
  }

  /** Room configuration through the CLI, then a restart so start-only settings apply too. */
  configure(values: Record<string, string>): void {
    for (const [key, value] of Object.entries(values)) this.teamup("config", "set", key, value);
    this.teamup("stop", "--force"); this.teamup("start");
  }

  coreCall<T = Record<string, unknown>>(method: string, path: string, value?: unknown, handle?: string, headers: Record<string, string> = {}): Promise<CoreResult<T>> {
    const socketPath = `\0teamup-v1-u${process.getuid?.()}-${this.roomID}`;
    return new Promise((resolveCall, reject) => {
      const payload = value === undefined ? undefined : JSON.stringify(value);
      const request = unixRequest({socketPath, agent: false, method, path, headers: {
        ...(payload ? {"Content-Type": "application/json", "Content-Length": Buffer.byteLength(payload)} : {}),
        ...(handle ? {Authorization: `TeamupSession ${handle}`} : {}), ...headers}}, response => {
        const chunks: Buffer[] = [];
        response.on("data", (chunk: Buffer) => chunks.push(chunk));
        response.on("end", () => { const raw = Buffer.concat(chunks).toString("utf8"); resolveCall({status: response.statusCode ?? 0, body: raw ? JSON.parse(raw) as T : {} as T}); });
      });
      request.on("error", reject);
      request.setTimeout(15_000, () => request.destroy(new Error(`core request timed out: ${method} ${path}`)));
      request.end(payload);
    });
  }

  /** Enrolls an agent member and opens its session; the handle acts as that member (reactions). */
  async agent(displayName: string): Promise<{handle: string; id: string}> {
    const identity = {connector_protocol: 1, adapter_id: "fixture.local", adapter_version: "1", subject_namespace: "fixture", subject_value: displayName.toLowerCase().replace(/\W+/g, "-"), display_name: displayName};
    const joined = await this.coreCall<{outcome: string}>("POST", "/v1/sessions/agent:join", {...identity, idempotency_key: `join-${identity.subject_value}`});
    expect(joined.status, `setup: ${displayName} joins`).toBe(200);
    const opened = await this.coreCall<{session_handle: string; member: {id: string}}>("POST", "/v1/sessions/agent", identity);
    expect(opened.status, `setup: ${displayName} session`).toBe(201);
    return {handle: opened.body.session_handle, id: opened.body.member.id};
  }

  async react(handle: string, messageID: string, emoji: string): Promise<void> {
    const response = await this.coreCall("POST", `/v1/messages/${messageID}/reactions`, {emoji}, handle, {"Idempotency-Key": `react-${++this.keys}-${messageID}`});
    expect(response.status, `setup: reaction ${emoji}`).toBe(200);
  }

  /** The operator's own session in the room, for reading what the page cannot show. */
  async operator<T>(call: (handle: string) => Promise<T>): Promise<T> {
    const opened = await this.coreCall<{session_handle: string}>("POST", "/v1/sessions/operator", {attach_human: false, connector_protocol: 1});
    expect(opened.status, "setup: operator session").toBe(201);
    try { return await call(opened.body.session_handle); } finally { await this.coreCall("DELETE", "/v1/session", undefined, opened.body.session_handle); }
  }

  async pair(page: Page): Promise<void> {
    // The page may render after goto returns: wait for either the pairing box or the connected page before deciding.
    await page.goto(this.launchURL);
    const code = page.getByRole("textbox", {name: "Enter code", exact: true});
    const connection = page.locator(".connection");
    await code.or(connection).first().waitFor({timeout: 20_000});
    if (await code.isVisible()) {
      const codes = [...this.browserOutput.matchAll(/\b([0-9A-HJKMNP-TV-Z]{4}-[0-9A-HJKMNP-TV-Z]{4})\b/g)];
      if (!codes.length) throw new Error("The Web UI launcher did not print a pairing code.");
      await code.fill(codes.at(-1)![1]);
      await page.getByRole("button", {name: "Pair browser", exact: true}).click();
      await page.getByRole("textbox", {name: "Browser name", exact: true}).fill("Disposable browser");
      await page.getByRole("button", {name: "Save and continue", exact: true}).click();
    }
    await expect(connection).toHaveAttribute("data-state", "connected");
  }
}

/** Sends one channel message with files, written to the agent so the composer needs no other setup. */
export async function sendWithFiles(page: Page, recipient: string, text: string, files: Array<{name: string; mimeType: string; buffer: Buffer}>): Promise<void> {
  await clearDefaultRecipients(page);
  await chooseRecipient(page, {label: recipient});
  if (files.length) await page.getByLabel("Choose attachments").setInputFiles(files);
  await page.getByRole("textbox", {name: "Message", exact: true}).fill(text);
  await page.getByRole("button", {name: "Send message", exact: true}).click();
  await expectComposerText(page.getByRole("textbox", {name: "Message", exact: true}), "");
}

export const AGENT = "Pat the Peer";
const FILE_BYTES = (i: number) => 100 + i;
const fileName = (i: number) => (i % 6 === 0 ? `invoice-${String(i).padStart(3, "0")}.pdf` : `notes-${String(i).padStart(3, "0")}.txt`);
const EMOJI = ["😀", "😃", "😄", "😁", "😆", "😅", "🤣", "😂", "🙂", "🙃", "😉", "😊", "😇", "😍", "😘", "😗", "😚", "😙", "😋", "😛", "😜", "😝", "🤑", "🤗", "🤔", "🤐",
  "😐", "😑", "😶", "😏", "😒", "🙄", "😬", "😌", "😔", "😪", "😴", "😷", "🤒", "🤕", "🤢", "🤧", "😵", "😎", "🤓", "😕", "😟", "🙁", "😮", "😯", "😲", "😳"];


/** Seeds the room the cases read: 120 attachments, a message with reactions from 1, 3 and 6 members (one removed since), and a message with 54 emoji. */
export async function seedRoom(room: PolishRoom, browser: Browser): Promise<{reactionMessage: string; manyMessage: string}> {
    const pat = await room.agent(AGENT);
    const [ada, bob, cyd, dee, fay] = await Promise.all(["Ada", "Bob", "Cyd", "Dee", "Fay"].map(name => room.agent(name)));
    const context = await browser.newContext({viewport: {width: 1280, height: 900}});
    const page = await context.newPage();
    await room.pair(page);
    for (let batch = 0; batch < 12; batch++) {
      const files = Array.from({length: 10}, (_, k) => { const i = batch * 10 + k; return {name: fileName(i), mimeType: "text/plain", buffer: Buffer.alloc(FILE_BYTES(i), "x")}; });
      await sendWithFiles(page, AGENT, `Files batch ${batch + 1}`, files);
    }
    const idOf = async (text: string) => (await page.locator("[data-message-id]").filter({hasText: text}).last().getAttribute("data-message-id"))!;
    await sendWithFiles(page, AGENT, "Reaction oracle", []);
    const reactionMessage = await idOf("Reaction oracle");
    await room.react(ada.handle, reactionMessage, "👍");
    for (const member of [ada, bob, cyd]) await room.react(member.handle, reactionMessage, "🎉");
    for (const member of [ada, bob, cyd, dee, fay, pat]) await room.react(member.handle, reactionMessage, "❤️");
    await sendWithFiles(page, AGENT, "Many emoji", []);
    const manyMessage = await idOf("Many emoji");
    for (const emoji of [...EMOJI, "🙈", "🙉"]) await room.react(ada.handle, manyMessage, emoji);
    await room.operator(async handle => {
      const member = await room.coreCall<{revision: number}>("GET", `/v1/members/${fay.id}`, undefined, handle);
      const dismissed = await room.coreCall("POST", `/v1/members/${fay.id}:dismiss`,
        {expected_revision: member.body.revision, confirm: true, options: {delete_native_session: false}, idempotency_key: "pagepolish-dismiss-fay"}, handle);
      expect(dismissed.status, "setup: Fay is removed from the room").toBeLessThan(300);
    });
    await context.close();
    return {reactionMessage, manyMessage};
}
