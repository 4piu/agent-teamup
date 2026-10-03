import {expect, test, type Page} from "@playwright/test";
import {execFileSync, spawn, type ChildProcess} from "node:child_process";
import {copyFileSync, existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync} from "node:fs";
import {tmpdir} from "node:os";
import {delimiter, dirname, join, resolve} from "node:path";
import {fileURLToPath} from "node:url";
import {createInterface} from "node:readline";

const pluginRoot = resolve(dirname(fileURLToPath(import.meta.url)), "..");
const repositoryRoot = resolve(pluginRoot, "../..");
const managerRoot = resolve(pluginRoot, "../session-manager");
const enabled = process.env.TEAMUP_RUN_MANAGED_WEBUI_LIVE === "1";
test.skip(!enabled || process.platform !== "linux", "opt in with TEAMUP_RUN_MANAGED_WEBUI_LIVE=1 on Linux; this creates one disposable Codex conversation and one low-cost turn");

let artifacts = "";
let project = "";
let manager = "";
let launchURL = "";
let browserProcess: ChildProcess | undefined;
let browserOutput = "";
let createdBindingID = "";
const createdNativeThreadIDs: string[] = [];
let nativeCreationAttempted = false;

function run(command: string, args: string[], cwd: string): string {
  return execFileSync(command, args, {cwd, encoding: "utf8", timeout: 90_000,
    env: {...process.env, GOWORK: "off", GOTOOLCHAIN: "local", GOPROXY: "off", GOSUMDB: "off"}});
}
function teamup(...args: string[]): string { return run(manager, args, project); }
async function until<T>(probe: () => T | undefined, milliseconds = 20_000): Promise<T> {
  const deadline = Date.now() + milliseconds;
  while (Date.now() < deadline) {
    const value = probe();
    if (value !== undefined) return value;
    await new Promise((done) => setTimeout(done, 100));
  }
  throw new Error(`timed out waiting for disposable WebUI; output=${browserOutput.slice(-2000)}`);
}

async function browserGetJSON<T>(page: Page, path: string): Promise<{status: number; body: T}> {
  return await page.evaluate(async (relativePath) => {
    const url = new URL(relativePath.replace(/^\//, ""), new URL("./", document.baseURI));
    const response = await fetch(url, {credentials: "same-origin"});
    return {status: response.status, body: await response.json() as T};
  }, path);
}

async function trustDisposableCodexHook(codexHome: string, workspace: string): Promise<void> {
  // The real provider requires a human to trust a project hook. This test
  // grants trust only inside its copied, disposable CODEX_HOME; production
  // managed launch must never silently approve a user's native hook.
  const projectTrust = `[projects.${JSON.stringify(workspace)}]\ntrust_level = "trusted"\n`;
  const configPath = join(codexHome, "config.toml");
  writeFileSync(configPath, projectTrust, {mode: 0o600});
  const codex = spawn("codex", ["app-server"], {cwd: workspace, env: process.env, stdio: ["pipe", "pipe", "pipe"]});
  const lines = createInterface({input: codex.stdout!});
  const pending = new Map<number, (value: Record<string, unknown>) => void>();
  lines.on("line", (line) => {
    try {
      const response = JSON.parse(line) as {id?: number; result?: Record<string, unknown>; error?: unknown};
      if (typeof response.id === "number") pending.get(response.id)?.(response);
    } catch { /* Other native notifications are irrelevant to this probe. */ }
  });
  let sequence = 0;
  const call = (method: string, params: unknown) => new Promise<Record<string, unknown>>((resolveCall, reject) => {
    const id = ++sequence;
    const timeout = setTimeout(() => { pending.delete(id); reject(new Error(`Codex ${method} timed out`)); }, 15_000);
    pending.set(id, (response) => {
      clearTimeout(timeout); pending.delete(id);
      if (response.error) reject(new Error(`Codex ${method} failed: ${JSON.stringify(response.error)}`));
      else resolveCall(response.result ?? {});
    });
    codex.stdin?.write(JSON.stringify({id, method, params}) + "\n");
  });
  try {
    await call("initialize", {clientInfo: {name: "teamup-managed-webui-live-test", version: "1"}, capabilities: {experimentalApi: true}});
    codex.stdin?.write(JSON.stringify({method: "initialized", params: {}}) + "\n");
    const hooks = await call("hooks/list", {cwds: [workspace]});
    const rows = Array.isArray(hooks.data) ? hooks.data as Array<{cwd?: string; hooks?: Array<Record<string, unknown>>}> : [];
    const matches = rows.filter((row) => row.cwd === workspace).flatMap((row) => row.hooks ?? [])
      .filter((hook) => hook.eventName === "sessionStart" && hook.handlerType === "mcpTool" && hook.server === "teamup" && hook.tool === "attach" && hook.source === "project");
    if (matches.length !== 1 || typeof matches[0].key !== "string" || typeof matches[0].currentHash !== "string") {
      throw new Error(`expected one disposable Teamup SessionStart hook; found ${matches.length}`);
    }
    writeFileSync(configPath, projectTrust + `\n[hooks.state.${JSON.stringify(matches[0].key)}]\ntrusted_hash = ${JSON.stringify(matches[0].currentHash)}\n`, {mode: 0o600});
  } finally {
    codex.stdin?.end();
    codex.kill("SIGTERM");
    lines.close();
    if (codex.exitCode === null && codex.signalCode === null) {
      const exited = new Promise<void>((done) => codex.once("exit", () => done()));
      await Promise.race([exited, new Promise<void>((done) => setTimeout(done, 3000))]);
      if (codex.exitCode === null && codex.signalCode === null) codex.kill("SIGKILL");
    }
  }
}

test.beforeAll(async () => {
  test.setTimeout(300_000);
  artifacts = mkdtempSync(join(tmpdir(), "teamup-managed-webui-live-"));
  project = join(artifacts, "project");
  const binaries = join(artifacts, "bin");
  const codexHome = join(artifacts, "codex-home");
  const managerBundle = join(artifacts, "manager-bundle");
  const webuiBundle = join(artifacts, "webui-bundle");
  for (const directory of [project, binaries, codexHome, managerBundle, webuiBundle]) mkdirSync(directory);
  const sourceCodexHome = process.env.CODEX_HOME ?? join(process.env.HOME ?? "", ".codex");
  copyFileSync(join(sourceCodexHome, "auth.json"), join(codexHome, "auth.json"));
  process.env.CODEX_HOME = codexHome;
  for (const part of ["config", "data", "state"]) {
    const path = join(artifacts, part);
    mkdirSync(path);
    process.env[`XDG_${part.toUpperCase()}_HOME`] = path;
  }
  const runtimeDirectory = join(artifacts, "run");
  mkdirSync(runtimeDirectory);
  process.env.XDG_RUNTIME_DIR = runtimeDirectory;
  manager = join(binaries, "teamup");
  const core = join(binaries, "teamup-core");
  run("go", ["build", "-o", manager, "./cmd/teamup"], repositoryRoot);
  run("go", ["build", "-o", core, "./cmd/teamup-core"], repositoryRoot);
  run("go", ["build", "-o", join(managerBundle, "teamup-session-manager"), "./cmd/teamup-session-manager"], managerRoot);
  run("go", ["build", "-o", join(webuiBundle, "teamup-webui"), "./cmd/teamup-webui"], pluginRoot);
  // The production manager is user-installed and discoverable by the owned
  // service. Keep the disposable manager on PATH before starting the daemon.
  process.env.PATH = `${binaries}${delimiter}${process.env.PATH ?? ""}`;
  for (const [root, bundle] of [[managerRoot, managerBundle], [pluginRoot, webuiBundle]]) {
    for (const name of ["manifest.json", "THIRD_PARTY_NOTICES.txt"]) copyFileSync(join(root, name), join(bundle, name));
  }
  teamup("init", project);
  teamup("install", core);
  teamup("install", managerBundle);
  teamup("install", webuiBundle);
  teamup("enable", "teamup.session-manager");
  // The test simulates the user's one-time project hook trust in its private
  // Codex home. It does not weaken the managed product's trust requirement.
  teamup("connector", "codex", "install");
  await trustDisposableCodexHook(codexHome, project);
  teamup("server", "up", "-d");
  const openPath = join(artifacts, "open-url");
  const opener = join(binaries, "xdg-open");
  writeFileSync(opener, `#!/bin/sh\nprintf '%s\\n' "$1" > ${JSON.stringify(openPath)}\n`, {mode: 0o700});
  browserProcess = spawn(manager, ["webui"], {cwd: project, env: {...process.env, PATH: `${binaries}${delimiter}${process.env.PATH ?? ""}`}, stdio: ["ignore", "pipe", "pipe"]});
  browserProcess.stdout?.on("data", (data: Buffer) => { browserOutput += data.toString("utf8"); });
  browserProcess.stderr?.on("data", (data: Buffer) => { browserOutput += data.toString("utf8"); });
  launchURL = await until(() => existsSync(openPath) ? readFileSync(openPath, "utf8").trim() || undefined : undefined);
});

test.afterAll(async () => {
  const cleanupFailures: string[] = [];
  if (browserProcess && browserProcess.exitCode === null && browserProcess.signalCode === null) {
    const exited = new Promise<void>((done) => browserProcess?.once("exit", () => done()));
    browserProcess.kill("SIGTERM");
    await Promise.race([exited, new Promise<void>((done) => setTimeout(done, 3000))]);
    if (browserProcess.exitCode === null && browserProcess.signalCode === null) {
      const killed = new Promise<void>((done) => browserProcess?.once("exit", () => done()));
      browserProcess.kill("SIGKILL");
      await Promise.race([killed, new Promise<void>((done) => setTimeout(done, 3000))]);
    }
  }
  if (browserProcess && browserProcess.exitCode === null && browserProcess.signalCode === null) {
    cleanupFailures.push("WebUI client did not exit");
  }
  if (nativeCreationAttempted && createdNativeThreadIDs.length === 0 && createdBindingID) {
    try {
      const inspected = JSON.parse(teamup("worker", "show", createdBindingID, "--json")) as {
        binding?: {native_conversation_id?: string};
      };
      const recovered = inspected.binding?.native_conversation_id;
      if (recovered?.match(/^[0-9a-f-]{36}$/)) createdNativeThreadIDs.push(recovered);
    } catch { /* The retained binding/scratch remains the recovery evidence. */ }
  }
  if (manager && project && existsSync(join(project, ".teamup", "project.json"))) {
    try { teamup("server", "down", "--force"); }
    catch { cleanupFailures.push("Teamup server teardown failed"); }
  }
  if (nativeCreationAttempted && createdNativeThreadIDs.length === 0) {
    cleanupFailures.push(`a spawn attempt${createdBindingID ? ` for binding ${createdBindingID}` : ""} did not yield a recorded exact native conversation ID`);
  }
  for (const nativeThreadID of new Set(createdNativeThreadIDs)) {
    try { run("codex", ["delete", "--force", nativeThreadID], project); }
    catch { cleanupFailures.push(`exact Codex conversation ${nativeThreadID} could not be deleted`); }
  }
  if (cleanupFailures.length > 0) {
    throw new Error(`managed WebUI live cleanup failed; retained ${artifacts}: ${cleanupFailures.join("; ")}`);
  }
  if (artifacts && artifacts.startsWith(join(tmpdir(), "teamup-managed-webui-live-"))) rmSync(artifacts, {recursive: true, force: true});
});

test("WebUI starts a task on the exact managed Codex conversation, then pauses", async ({page}) => {
  test.setTimeout(300_000);
  await page.goto(launchURL);
  await expect(page.getByRole("status").filter({hasText: "Connected"})).toBeVisible();
  await page.getByRole("button", {name: "Runtime / Workers"}).click();
  const panel = page.getByRole("dialog", {name: "Runtime and workers"});
  await expect(panel.getByText("Catalog is fresh and ready.")).toBeVisible();
  await panel.getByRole("button", {name: "Load worker launch choices"}).click();
  const spawnForm = panel.getByRole("group", {name: "Spawn worker"});
  await expect(spawnForm.getByRole("option", {name: /^codex/})).toBeAttached();
  await spawnForm.getByLabel("Harness").selectOption("codex");
  await spawnForm.getByRole("combobox").nth(1).selectOption("gpt-5.6-luna");
  await spawnForm.getByLabel("Reasoning effort").selectOption("low");
  page.once("dialog", (dialog) => void dialog.accept());
  nativeCreationAttempted = true;
  await spawnForm.getByRole("button", {name: "Spawn worker"}).click();
  const binding = panel.locator(".binding");
  await expect(binding).toBeVisible({timeout: 60_000});
  const bindingText = await binding.innerText();
  const bindingID = bindingText.match(/bnd_[0-9a-z]+/)?.[0];
  expect(bindingID).toBeTruthy();
  createdBindingID = bindingID!;
  await binding.getByRole("button", {name: "Inspect binding"}).click();
  await expect(binding.getByRole("button", {name: "Pause worker"})).toBeVisible();
  await panel.locator(".command-list li").filter({hasText: "worker.inspect@1"}).last().getByText("Result", {exact: true}).click();
  const inspection = panel.getByRole("heading", {name: "Inspected managed binding"}).locator("xpath=..");
  await expect(inspection).toBeVisible();
  const nativeThreadID = (await inspection.locator("dt:has-text('Native conversation ID') + dd").textContent())?.trim();
  const memberID = (await inspection.locator("dt:has-text('Room member') + dd").textContent())?.trim();
  expect(nativeThreadID).toMatch(/^[0-9a-f-]{36}$/);
  createdNativeThreadIDs.push(nativeThreadID!);
  expect(memberID).toMatch(/^mem_/);
  await panel.getByRole("button", {name: "Close"}).click();

  const snapshotResponse = await browserGetJSON<{members: Array<{id: string; display_name: string}>}>(page, "api/v1/snapshot");
  expect(snapshotResponse.status).toBe(200);
  const recipient = snapshotResponse.body.members.find((member) => member.id === memberID);
  expect(recipient).toBeTruthy();
  await page.getByRole("checkbox", {name: new RegExp(recipient!.display_name.replace(/[.*+?^${}()|[\]\\]/g, "\\$&"))}).check();
  await page.getByRole("combobox", {name:"Priority",exact:true}).selectOption("normal");
  const taskText = `Reply with READY only. Teamup live gate ${bindingID}.`;
  await page.getByRole("textbox", {name: "Plain-text message"}).fill(taskText);
  const admitted = page.waitForResponse((response) => response.url().endsWith("/api/v1/messages") && response.request().method() === "POST");
  await page.getByRole("button", {name: "Send message"}).click();
  const admittedResponse = await admitted;
  expect(admittedResponse.ok()).toBe(true);
  const admission = await admittedResponse.json() as {
    message: {id: string};
    recipient_results: Array<{recipient_member_id: string; delivery_id?: string; disposition: string; queue_location?: string}>;
  };
  expect(admission.message.id).toMatch(/^msg_/);
  expect(admission.recipient_results).toHaveLength(1);
  const nativeReceipt = admission.recipient_results[0];
  expect(nativeReceipt.recipient_member_id).toBe(memberID);
  expect(nativeReceipt.delivery_id).toMatch(/^del_/);
  // An idle managed Codex normal send must retain its turn/start acceptance
  // boundary. A later succeeded delivery alone would not identify that route.
  expect(nativeReceipt.disposition).toBe("accepted");
  let delivery: {id: string; state: string; priority: string; recipient_member_id: string} | undefined;
  await expect.poll(async () => {
    const response = await browserGetJSON<{deliveries: typeof delivery[]}>(page, `api/v1/deliveries?message_id=${encodeURIComponent(admission.message.id)}`);
    if (response.status !== 200) return `HTTP ${response.status}`;
    delivery = response.body.deliveries?.[0];
    return delivery?.state ?? "missing";
  }, {timeout: 60_000}).toBe("succeeded");
  expect(delivery).toMatchObject({id: nativeReceipt.delivery_id});
  expect(delivery?.priority).toBe("normal");
  expect(delivery?.recipient_member_id).toBe(memberID);

  await page.getByRole("button", {name: "Runtime / Workers"}).click();
  await binding.getByRole("button", {name: "Inspect binding"}).click();
  await expect(binding.getByRole("button", {name: "Pause worker"})).toBeVisible();
  page.once("dialog", (dialog) => void dialog.accept());
  await binding.getByRole("button", {name: "Pause worker"}).click();
  await expect(binding.getByText("Paused — native input is paused; new messages queue in Teamup and the managed controller is released", {exact: false})).toBeVisible({timeout: 45_000});
  expect(bindingID).toMatch(/^bnd_/);
});
