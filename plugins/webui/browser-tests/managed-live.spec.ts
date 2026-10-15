import {pairFromTerminal} from "./auth-helpers";
import {expect, test, type Page} from "@playwright/test";
import {clearDefaultRecipients} from "./composer-helpers";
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
test.skip(!enabled || process.platform !== "linux", "opt in with TEAMUP_RUN_MANAGED_WEBUI_LIVE=1 on Linux; this creates one disposable Codex conversation and two low-cost turns");
const liveGateStartedAt = Date.now();

let artifacts = "";
let project = "";
let manager = "";
let launchURL = "";
let browserProcess: ChildProcess | undefined;
let browserOutput = "";
let createdBindingID = "";
const createdNativeThreadIDs: string[] = [];
let nativeCreationAttempted = false;
let nativeCommandPID: number | undefined;
let nativeCommandPIDPath = "";
let nativeCommandStartTicks = "";

function recordPhase(name: string, detail = ""): void {
  console.log(`[managed-live ${new Date().toISOString()} +${Date.now() - liveGateStartedAt}ms] ${name}${detail ? ` ${detail}` : ""}`);
}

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

type NativeCommandState = "owned" | "exited" | "uncertain";

function nativeCommandState(pid: number, expectedStartTicks: string): NativeCommandState {
  try {
    const stat = readFileSync(`/proc/${pid}/stat`, "utf8");
    const fields = stat.slice(stat.lastIndexOf(") ") + 2).trim().split(/\s+/);
    if (fields.length < 20) return "uncertain";
    if (fields[19] !== expectedStartTicks) return "exited";
    if (fields[0] === "Z" || fields[0] === "X") return "exited";
    const command = readFileSync(`/proc/${pid}/cmdline`, "utf8").split("\0").filter(Boolean);
    return command.length === 2 && (command[0] === "sleep" || command[0].endsWith("/sleep")) && command[1] === "180"
      ? "owned" : "uncertain";
  } catch (error) {
    return (error as {code?: string}).code === "ENOENT" ? "exited" : "uncertain";
  }
}

function readNativeCommandMarker(): {pid: number; startTicks: string} | undefined {
  if (!nativeCommandPIDPath || !existsSync(nativeCommandPIDPath)) return undefined;
  const match = readFileSync(nativeCommandPIDPath, "utf8").trim().match(/^([1-9][0-9]*) ([1-9][0-9]*)$/);
  if (!match) return undefined;
  const pid = Number(match[1]);
  return Number.isSafeInteger(pid) && pid > 1 ? {pid, startTicks: match[2]} : undefined;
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
  recordPhase("setup-start");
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
  recordPhase("setup-ready");
});

test.afterAll(async () => {
  recordPhase("cleanup-start", `native_threads=${createdNativeThreadIDs.length}`);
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
  if ((!nativeCommandPID || !nativeCommandStartTicks) && nativeCommandPIDPath && existsSync(nativeCommandPIDPath)) {
    const recovered = readNativeCommandMarker();
    if (recovered) {
      nativeCommandPID = recovered.pid;
      nativeCommandStartTicks = recovered.startTicks;
    } else {
      cleanupFailures.push("native command marker did not contain an exact PID and process start time");
    }
  }
  if (nativeCommandPID && nativeCommandStartTicks && nativeCommandState(nativeCommandPID, nativeCommandStartTicks) === "owned") {
    try {
      process.kill(nativeCommandPID, "SIGTERM");
      await until(() => nativeCommandPID && nativeCommandState(nativeCommandPID, nativeCommandStartTicks) === "exited" ? true : undefined, 3000);
    } catch {
      try {
        if (nativeCommandState(nativeCommandPID, nativeCommandStartTicks) === "owned") {
          process.kill(nativeCommandPID, "SIGKILL");
          await until(() => nativeCommandPID && nativeCommandState(nativeCommandPID, nativeCommandStartTicks) === "exited" ? true : undefined, 3000);
        }
      }
      catch { /* The check below records whether exact cleanup remains uncertain. */ }
    }
  }
  if (nativeCommandPID && nativeCommandStartTicks) {
    const commandState = nativeCommandState(nativeCommandPID, nativeCommandStartTicks);
    if (commandState !== "exited") cleanupFailures.push(`native command process ${nativeCommandPID} cleanup is ${commandState}`);
  }
  if (nativeCreationAttempted && createdNativeThreadIDs.length === 0) {
    cleanupFailures.push(`a spawn attempt${createdBindingID ? ` for binding ${createdBindingID}` : ""} did not yield a recorded exact native conversation ID`);
  }
  for (const nativeThreadID of new Set(createdNativeThreadIDs)) {
    try { run("codex", ["delete", "--force", nativeThreadID], project); }
    catch { cleanupFailures.push(`exact Codex conversation ${nativeThreadID} could not be deleted`); }
  }
  if (cleanupFailures.length > 0) {
    recordPhase("cleanup-failed", cleanupFailures.join("; "));
    throw new Error(`managed WebUI live cleanup failed; retained ${artifacts}: ${cleanupFailures.join("; ")}`);
  }
  if (artifacts && artifacts.startsWith(join(tmpdir(), "teamup-managed-webui-live-"))) rmSync(artifacts, {recursive: true, force: true});
  recordPhase("cleanup-complete");
});

test("WebUI starts and stops a busy task on the exact managed Codex conversation, then releases it paused", async ({page}) => {
  test.setTimeout(300_000);
  await pairFromTerminal(page, launchURL, () => browserOutput);
  await expect(page.getByRole("status").filter({hasText: "Connected"})).toBeVisible();
  recordPhase("webui-connected");
  await page.getByRole("button", {name: "Settings"}).click(); await page.getByRole("dialog", {name: "Settings"}).getByRole("tab", {name: "Diagnostics", exact: true}).click();
  const panel = page.getByRole("dialog", {name: "Settings"});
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
  recordPhase("spawn-inspected", `binding=${bindingID} member=${memberID} native=${nativeThreadID}`);
  await panel.getByRole("button", {name: "Close"}).click();

  const snapshotResponse = await browserGetJSON<{members: Array<{id: string; display_name: string; status: string; delivery_paused: boolean; control_mode: string | null}>}>(page, "api/v1/snapshot");
  expect(snapshotResponse.status).toBe(200);
  const recipient = snapshotResponse.body.members.find((member) => member.id === memberID);
  expect(recipient).toBeTruthy();
  recordPhase("startup-state-observed", `member=${memberID} status=${recipient!.status} paused=${recipient!.delivery_paused} control=${recipient!.control_mode ?? "none"}`);
  recordPhase("startup-idle-wait", `member=${memberID}`);
  await expect.poll(async () => {
    const response = await browserGetJSON<{members: Array<{id: string; status: string; delivery_paused: boolean; control_mode: string | null}>}>(page, "api/v1/snapshot");
    return response.status === 200 ? response.body.members.find((member) => member.id === memberID) : undefined;
  }, {timeout: 60_000}).toMatchObject({id: memberID, status: "idle", delivery_paused: false, control_mode: "managed"});
  recordPhase("startup-idle-confirmed", `member=${memberID}`);
  await clearDefaultRecipients(page);
  await page.getByRole("combobox", {name: "Add recipient"}).selectOption({label: recipient!.display_name});
  await page.getByRole("checkbox", {name: "Priority", exact: true}).uncheck();
  const taskText = `Acknowledge this Teamup message with the acknowledge tool, then reply with READY only. Teamup live gate ${bindingID}.`;
  await page.getByRole("textbox", {name: "Message"}).fill(taskText);
  const admitted = page.waitForResponse((response) => response.url().endsWith("/api/v1/messages") && response.request().method() === "POST");
  await page.getByRole("button", {name: "Send message"}).click();
  const admittedResponse = await admitted;
  expect(admittedResponse.ok()).toBe(true);
  // Send returns at admission: one unread entry for the recipient and no
  // per-recipient delivery result.
  const admission = await admittedResponse.json() as {
    message: {id: string; created_at: string; read_state: Array<{member_id: string; state: string}> | null};
    recipient_results?: unknown;
  };
  expect(admission.message.id).toMatch(/^msg_/);
  const readyMessageCreatedAt = Date.parse(admission.message.created_at);
  expect(Number.isFinite(readyMessageCreatedAt)).toBe(true);
  expect(admission.recipient_results).toBeUndefined();
  expect(admission.message.read_state).toEqual([{member_id: memberID, state: "unread"}]);
  recordPhase("ready-admission", `message=${admission.message.id} read_state=unread`);
  // The content-free wake-up starts a turn on the idle managed Codex. Only the
  // agent acknowledging this exact entry proves that turn read it; status
  // polling refreshes observations whether or not a wake ever ran.
  await expect.poll(async () => {
    const response = await browserGetJSON<{read_state: Array<{member_id: string; state: string}> | null}>(page,
      `api/v1/messages/${encodeURIComponent(admission.message.id)}`);
    return response.status === 200 ? response.body.read_state : undefined;
  }, {timeout: 120_000}).toMatchObject([{member_id: memberID, state: "acknowledged"}]);
  recordPhase("ready-acknowledged", `message=${admission.message.id} read_state=acknowledged`);
  // Readiness for the next task: a fresh idle observation after the admission.
  let readyIdleObservedAt = "";
  await expect.poll(async () => {
    const response = await browserGetJSON<{members: Array<{id: string; status: string; observed_at: string | null; delivery_paused: boolean; control_mode: string | null}>}>(page, "api/v1/snapshot");
    const member = response.status === 200 ? response.body.members.find((candidate) => candidate.id === memberID) : undefined;
    const observedAt = member?.observed_at ? Date.parse(member.observed_at) : Number.NaN;
    if (!member || member.status !== "idle" || !Number.isFinite(observedAt) || observedAt <= readyMessageCreatedAt) return undefined;
    readyIdleObservedAt = member.observed_at;
    return member;
  }, {timeout: 60_000}).toMatchObject({id: memberID, status: "idle", delivery_paused: false, control_mode: "managed"});
  recordPhase("ready-turn-idle-confirmed", `member=${memberID} message_created_at=${admission.message.created_at} observed_at=${readyIdleObservedAt}`);

  nativeCommandPIDPath = join(project, "managed-live-command.pid");
  const longCommand = `/bin/sh -c 'awk "{print \\$1, \\$22}" /proc/$$/stat > ${nativeCommandPIDPath}; exec sleep 180'`;
  const longTaskText = [
    "Run this exact shell command with the shell tool and wait for it to finish before replying:",
    "```sh",
    longCommand,
    "```",
    "Do not shorten, replace, or background the command."
  ].join("\n");
  await clearDefaultRecipients(page);
  await page.getByRole("combobox", {name: "Add recipient"}).selectOption({label: recipient!.display_name});
  await page.getByRole("textbox", {name: "Message"}).fill(longTaskText);
  const longAdmitted = page.waitForResponse((response) => response.url().endsWith("/api/v1/messages") && response.request().method() === "POST");
  await page.getByRole("button", {name: "Send message"}).click();
  const longAdmittedResponse = await longAdmitted;
  expect(longAdmittedResponse.ok()).toBe(true);
  const longAdmission = await longAdmittedResponse.json() as typeof admission;
  expect(longAdmission.recipient_results).toBeUndefined();
  expect(longAdmission.message.read_state).toEqual([{member_id: memberID, state: "unread"}]);
  recordPhase("long-task-admission", `message=${longAdmission.message.id} read_state=unread`);
  // The wake-up starts a turn; the agent reads the task from its inbox and
  // runs the command, so allow for the extra inbox read.
  const nativeCommandMarker = await until(() => readNativeCommandMarker(), 120_000);
  nativeCommandPID = nativeCommandMarker.pid;
  nativeCommandStartTicks = nativeCommandMarker.startTicks;
  expect(nativeCommandState(nativeCommandPID, nativeCommandStartTicks)).toBe("owned");
  await expect.poll(async () => {
    const response = await browserGetJSON<{members: Array<{id: string; status: string; delivery_paused: boolean; control_mode: string | null}>}>(page, "api/v1/snapshot");
    return response.status === 200 ? response.body.members.find((member) => member.id === memberID) : undefined;
  }, {timeout: 15_000}).toMatchObject({id: memberID, status: "busy", delivery_paused: false, control_mode: "managed"});
  recordPhase("long-task-running", `pid=${nativeCommandPID} start_ticks=${nativeCommandStartTicks}`);

  await page.getByRole("button", {name: "Settings"}).click(); await page.getByRole("dialog", {name: "Settings"}).getByRole("tab", {name: "Diagnostics", exact: true}).click();
  await expect(binding.locator("dt:has-text('Turn') + dd")).toHaveText("working", {timeout: 20_000});
  await binding.getByRole("button", {name: "Inspect binding"}).click();
  await expect(binding.getByRole("button", {name: "Pause worker"})).toBeVisible();
  page.once("dialog", (dialog) => void dialog.accept());
  await binding.getByRole("button", {name: "Pause worker"}).click();
  await expect(binding.getByText("Pausing — wake-ups are paused; new messages stay unread in Teamup", {exact: false})).toBeVisible({timeout: 30_000});
  const pauseCommand = panel.locator(".command-list li").filter({hasText: "controller.pause@1"}).last();
  await expect(pauseCommand).toContainText("succeeded");
  recordPhase("pause-pausing-confirmed", `binding=${bindingID}`);

  await panel.getByRole("button", {name: "Close"}).click();
  const deferredText = `This must remain deferred while Pause releases ${bindingID}.`;
  await clearDefaultRecipients(page);
  await page.getByRole("combobox", {name: "Add recipient"}).selectOption({label: recipient!.display_name});
  await page.getByRole("textbox", {name: "Message"}).fill(deferredText);
  const deferredAdmitted = page.waitForResponse((response) => response.url().endsWith("/api/v1/messages") && response.request().method() === "POST");
  await page.getByRole("button", {name: "Send message"}).click();
  const deferredResponse = await deferredAdmitted;
  expect(deferredResponse.ok()).toBe(true);
  // Pause gates wake-ups, not admission: the message is admitted and stays
  // unread for the paused worker.
  const deferredAdmission = await deferredResponse.json() as typeof admission;
  expect(deferredAdmission.recipient_results).toBeUndefined();
  expect(deferredAdmission.message.read_state).toEqual([{member_id: memberID, state: "unread"}]);
  recordPhase("deferred-admission", `message=${deferredAdmission.message.id} read_state=unread`);

  await page.getByRole("button", {name: "Settings"}).click(); await page.getByRole("dialog", {name: "Settings"}).getByRole("tab", {name: "Diagnostics", exact: true}).click();
  await expect(binding.getByText("Pausing — wake-ups are paused; new messages stay unread in Teamup", {exact: false})).toBeVisible();
  await binding.getByRole("button", {name: "Inspect binding"}).click();
  await expect(binding.getByRole("button", {name: "Stop task"})).toBeVisible();
  page.once("dialog", (dialog) => void dialog.accept());
  await binding.getByRole("button", {name: "Stop task"}).click();
  const stopCommand = panel.locator(".command-list li").filter({hasText: "controller.stop-task@1"}).last();
  await expect(stopCommand).toContainText("succeeded", {timeout: 30_000});
  await expect(stopCommand.getByText("Codex confirmed the exact task ended as interrupted.", {exact: false})).toBeVisible();
  recordPhase("stop-task-interrupted-confirmed", `binding=${bindingID}`);
  await expect.poll(() => nativeCommandState(nativeCommandPID!, nativeCommandStartTicks), {timeout: 15_000}).toBe("exited");
  recordPhase("native-command-exited", `pid=${nativeCommandPID}`);

  await expect(binding.getByText("Paused — wake-ups are paused; new messages stay unread in Teamup and the managed controller is released", {exact: false})).toBeVisible({timeout: 45_000});
  await expect(binding.locator("dt:has-text('Controller') + dd")).toHaveText("none");
  await expect(binding.locator("dt:has-text('Turn') + dd")).toHaveText("idle");
  const inspectCommands = panel.locator(".command-list li").filter({hasText: "worker.inspect@1"});
  const inspectCount = await inspectCommands.count();
  await binding.getByRole("button", {name: "Inspect binding"}).click();
  await expect(inspectCommands).toHaveCount(inspectCount + 1);
  const finalInspectCommand = inspectCommands.first();
  await expect(finalInspectCommand).toContainText("succeeded");
  await finalInspectCommand.getByText("Result", {exact: true}).click();
  const finalInspection = finalInspectCommand.getByRole("heading", {name: "Inspected managed binding"}).locator("xpath=..");
  await expect(finalInspection.locator("dt:has-text('Native conversation ID') + dd")).toHaveText(nativeThreadID!);
  await expect(finalInspection.locator("dt:has-text('Room member') + dd")).toHaveText(memberID!);
  await expect(finalInspection.locator("dt:has-text('Binding / revision') + dd")).toContainText(bindingID!);
  await expect(finalInspection.locator("dt:has-text('Binding state') + dd")).toHaveText("managed");
  await expect(finalInspection.locator("dt:has-text('Pause state') + dd")).toHaveText("paused");
  recordPhase("pause-release-inspected", `binding=${bindingID} member=${memberID} native=${nativeThreadID}`);

  await expect.poll(async () => {
    const response = await browserGetJSON<{members: Array<{id: string; membership: string; delivery_paused: boolean; control_mode: string | null}>}>(page, "api/v1/snapshot");
    return response.status === 200 ? response.body.members.find((member) => member.id === memberID) : undefined;
  }, {timeout: 15_000}).toMatchObject({id: memberID, membership: "active", delivery_paused: true, control_mode: "byoc"});
  // Released while paused, the worker was never woken for the deferred
  // message: it is still unread, not cancelled.
  const finalDeferred = await browserGetJSON<{read_state: Array<{member_id: string; state: string}> | null}>(page,
    `api/v1/messages/${encodeURIComponent(deferredAdmission.message.id)}`);
  expect(finalDeferred.status).toBe(200);
  expect(finalDeferred.body.read_state).toEqual([{member_id: memberID, state: "unread"}]);
});
