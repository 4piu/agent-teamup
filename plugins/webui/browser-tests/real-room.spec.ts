import {expect, test} from "@playwright/test";
import {execFileSync, spawn, type ChildProcess} from "node:child_process";
import {copyFileSync, existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync} from "node:fs";
import {request as unixRequest} from "node:http";
import {tmpdir} from "node:os";
import {dirname, join, resolve} from "node:path";
import {fileURLToPath} from "node:url";

const pluginRoot = resolve(dirname(fileURLToPath(import.meta.url)), "..");
const repositoryRoot = resolve(pluginRoot, "../..");
test.skip(process.platform !== "linux", "the real-room gate uses a Linux abstract Unix socket");
let artifacts = "";
let project = "";
let manager = "";
let launchURL = "";
let browserProcess: ChildProcess | undefined;
let browserOutput = "";

function run(command: string, args: string[], cwd: string): string {
  return execFileSync(command, args, {cwd, encoding: "utf8", timeout: 90_000,
    env: {...process.env, GOWORK: "off", GOTOOLCHAIN: "local", GOPROXY: "off", GOSUMDB: "off"}});
}

function teamup(...args: string[]): string { return run(manager, args, project); }

async function until<T>(probe: () => T | undefined, milliseconds = 10_000): Promise<T> {
  const deadline = Date.now() + milliseconds;
  while (Date.now() < deadline) {
    const value = probe();
    if (value !== undefined) return value;
    await new Promise((done) => setTimeout(done, 50));
  }
  throw new Error(`timed out waiting for real WebUI launch; output=${browserOutput.slice(-2000)}`);
}

function attachDisposableAgent(roomID: string): Promise<void> {
  const socketPath = `\0teamup-v1-u${process.getuid?.()}-${roomID}`;
  const call = (method: string, path: string, value?: unknown, handle?: string) => new Promise<{status: number; body: Record<string, unknown>}>((resolveCall, reject) => {
    const payload = value === undefined ? undefined : JSON.stringify(value);
    const request = unixRequest({socketPath, method, path, headers: {
      ...(payload ? {"Content-Type": "application/json", "Content-Length": Buffer.byteLength(payload)} : {}),
      ...(handle ? {Authorization: `TeamupSession ${handle}`} : {})
    }}, (response) => {
      const chunks: Buffer[] = [];
      response.on("data", (chunk: Buffer) => chunks.push(chunk));
      response.on("end", () => {
        const raw = Buffer.concat(chunks).toString("utf8");
        resolveCall({status: response.statusCode ?? 0, body: raw ? JSON.parse(raw) as Record<string, unknown> : {}});
      });
    });
    request.on("error", reject);
    request.end(payload);
  });
  return call("POST", "/v1/sessions/agent", {
    adapter_id: "fixture.local", adapter_version: "1", subject_namespace: "fixture",
    subject_value: "real-webui-retry", display_name: "Disposable Worker"
  }).then(async (created) => {
    if (created.status !== 201 || typeof created.body.session_handle !== "string") {
      throw new Error(`disposable agent bootstrap failed: ${JSON.stringify(created)}`);
    }
    const closed = await call("DELETE", "/v1/session", undefined, created.body.session_handle);
    if (closed.status !== 204) throw new Error(`disposable agent close failed: ${JSON.stringify(closed)}`);
  });
}

test.beforeAll(async () => {
  test.setTimeout(300_000);
  artifacts = mkdtempSync(join(tmpdir(), "teamup-real-webui-"));
  project = join(artifacts, "project");
  const binaryDirectory = join(artifacts, "bin");
  const bundle = join(artifacts, "webui-bundle");
  mkdirSync(project); mkdirSync(binaryDirectory); mkdirSync(bundle);
  manager = join(binaryDirectory, "teamup");
  const core = join(binaryDirectory, "teamup-core");
  run("go", ["build", "-o", manager, "./cmd/teamup"], repositoryRoot);
  run("go", ["build", "-o", core, "./cmd/teamup-core"], repositoryRoot);
  run("go", ["build", "-o", join(bundle, "teamup-webui"), "./cmd/teamup-webui"], pluginRoot);
  copyFileSync(join(pluginRoot, "manifest.json"), join(bundle, "manifest.json"));
  copyFileSync(join(pluginRoot, "THIRD_PARTY_NOTICES.txt"), join(bundle, "THIRD_PARTY_NOTICES.txt"));
  teamup("init", project);
  teamup("install", core);
  teamup("install", bundle);
  teamup("server", "up", "-d");
  const binding = JSON.parse(readFileSync(join(project, ".teamup", "project.json"), "utf8")) as {project_id: string};
  await attachDisposableAgent(binding.project_id);

  const launchPath = join(artifacts, "launch-url");
  const opener = join(binaryDirectory, "xdg-open");
  writeFileSync(opener, `#!/bin/sh\nprintf '%s\\n' "$1" > ${JSON.stringify(launchPath)}\n`, {mode: 0o700});
  browserProcess = spawn(manager, ["webui"], {cwd: project, env: {...process.env,
    PATH: `${binaryDirectory}:${process.env.PATH ?? ""}`}, stdio: ["ignore", "pipe", "pipe"]});
  browserProcess.stdout?.on("data", (data: Buffer) => { browserOutput += data.toString("utf8"); });
  browserProcess.stderr?.on("data", (data: Buffer) => { browserOutput += data.toString("utf8"); });
  launchURL = await until(() => existsSync(launchPath) ? readFileSync(launchPath, "utf8").trim() || undefined : undefined);
});

test.afterAll(async () => {
  if (browserProcess && browserProcess.exitCode === null && browserProcess.signalCode === null) {
    const exited = new Promise<void>((done) => browserProcess?.once("exit", () => done()));
    browserProcess.kill("SIGTERM");
    await Promise.race([exited, new Promise<void>((done) => setTimeout(done, 3000))]);
    if (browserProcess.exitCode === null && browserProcess.signalCode === null) {
      browserProcess.kill("SIGKILL");
      await Promise.race([exited, new Promise<void>((done) => setTimeout(done, 3000))]);
    }
  }
  if (browserProcess && browserProcess.exitCode === null && browserProcess.signalCode === null) {
    throw new Error(`real WebUI client did not exit; isolated room retained at ${project}`);
  }
  if (manager && project && existsSync(join(project, ".teamup", "project.json"))) {
    try { teamup("server", "down", "--force"); }
    catch (error) { throw new Error(`could not stop real test room at ${project}; retained for inspection`, {cause: error}); }
  }
  if (artifacts && artifacts.startsWith(join(tmpdir(), "teamup-real-webui-"))) rmSync(artifacts, {recursive: true, force: true});
});

test("real core stores one message when the browser loses the post-commit reply", async ({page}) => {
  await page.goto(launchURL);
  await expect(page.getByRole("status").filter({hasText: "Connected"})).toBeVisible();
  await page.getByRole("checkbox", {name: /Disposable Worker/}).check();
  await page.getByRole("checkbox", {name: "Address as inbox history only"}).check();
  const text = `real-core-retry-${Date.now()}`;
  await page.getByRole("textbox", {name: "Plain-text message"}).fill(text);
  const attempts: Array<{key: string | undefined; body: string | null}> = [];
  await page.route("**/api/v1/messages", async (route) => {
    attempts.push({key: route.request().headers()["idempotency-key"], body: route.request().postData()});
    if (attempts.length === 1) {
      const committed = await route.fetch();
      expect(committed.status()).toBe(201);
      await route.abort("failed");
    } else {
      await route.continue();
    }
  });
  const refresh = page.waitForResponse((response) => response.url().endsWith("/api/v1/snapshot") && response.status() === 200);
  await page.getByRole("button", {name: "Send message"}).click();
  await expect(page.getByRole("button", {name: "Retry exact request"})).toBeVisible();
  await refresh;
  await expect(page.getByRole("textbox", {name: "Plain-text message"})).toHaveValue(text);
  await expect(page.getByRole("checkbox", {name: /Disposable Worker/})).toBeChecked();
  const beforeRetry = JSON.parse(teamup("chat", "history", "--limit", "100", "--json")) as {messages: Array<{content: {text: string}}>};
  expect(beforeRetry.messages.filter((message) => message.content.text === text)).toHaveLength(1);

  await page.getByRole("button", {name: "Retry exact request"}).click();
  await expect(page.getByRole("article", {name: /Message from/}).getByText(text)).toBeVisible();
  expect(attempts).toHaveLength(2);
  expect(attempts[0].key).toMatch(/^[0-9a-f-]{36}$/);
  expect(attempts[1]).toEqual(attempts[0]);
  const afterRetry = JSON.parse(teamup("chat", "history", "--limit", "100", "--json")) as {messages: Array<{content: {text: string}}>};
  expect(afterRetry.messages.filter((message) => message.content.text === text)).toHaveLength(1);
});
