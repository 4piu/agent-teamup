import {pairFromTerminal} from "./auth-helpers";
import {expect, test} from "./csp-test";
import {execFileSync, spawn, type ChildProcess} from "node:child_process";
import {cpSync, copyFileSync, existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync} from "node:fs";
import {request as unixRequest} from "node:http";
import {tmpdir} from "node:os";
import {dirname, join, resolve} from "node:path";
import {fileURLToPath} from "node:url";
import type {Member, Message, MessageAdmissionResponse, MessagePage, RoomSnapshot} from "../frontend/src/types";

// the page half: the Questions page lists answered batches although the answered list carries total null. Built on the Q&A real-core check: an
// agent asks the human a batch through the core API (the CLI cannot send
// one), the human answers in the browser, and the real core produces the one
// generated reply. Decision: a disposable core and Web UI, no model or
// provider. Serves: proof that submit, the reply and the state agree with
// the real server, which the mock cannot show. Evidence: the mock keeps no
// rules of its own. Alternative: extending real-room.spec.ts, a file other
// work owns. Cost: it builds binaries and needs its own run grant.
const pluginRoot = resolve(dirname(fileURLToPath(import.meta.url)), "..");
const repositoryRoot = resolve(pluginRoot, "../..");
test.skip(process.platform !== "linux" || process.env.TEAMUP_RUN_ROOMSCALE_REAL !== "1", "opt in with TEAMUP_RUN_ROOMSCALE_REAL=1 on Linux: a disposable core and Web UI, no providers or models; uses a Linux abstract Unix socket");
let artifacts = "";
let project = "";
let manager = "";
let launchURL = "";
let browserProcess: ChildProcess | undefined;
let browserOutput = "";
let roomID = "";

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

function coreCall<T = Record<string, unknown>>(roomID: string, method: string, path: string, value?: unknown, handle?: string,
  headers: Record<string, string> = {}): Promise<{status: number; body: T}> {
  const socketPath = `\0teamup-v1-u${process.getuid?.()}-${roomID}`;
  return new Promise((resolveCall, reject) => {
    const payload = value === undefined ? undefined : JSON.stringify(value);
    const request = unixRequest({socketPath, method, path, headers: {
      ...(payload ? {"Content-Type": "application/json", "Content-Length": Buffer.byteLength(payload)} : {}),
      ...(handle ? {Authorization: `TeamupSession ${handle}`} : {}), ...headers
    }}, (response) => {
      const chunks: Buffer[] = [];
      response.on("data", (chunk: Buffer) => chunks.push(chunk));
      response.on("end", () => {
        const raw = Buffer.concat(chunks).toString("utf8");
        resolveCall({status: response.statusCode ?? 0, body: raw ? JSON.parse(raw) as T : {} as T});
      });
    });
    request.on("error", reject);
    request.setTimeout(15_000, () => request.destroy(new Error("protocol fixture request timed out")));
    request.end(payload);
  });
}

// An agent attach is an explicit join (enrollment only), then the
// reattach-only bootstrap.
async function joinAgent(roomID: string, subject: string, displayName: string) {
  const identity = {connector_protocol: 1, adapter_id: "fixture.local", adapter_version: "1", subject_namespace: "fixture", subject_value: subject, display_name: displayName};
  const joined = await coreCall<{outcome: string}>(roomID, "POST", "/v1/sessions/agent:join", {...identity, idempotency_key: `join-${subject}`});
  if (joined.status !== 200 || joined.body.outcome !== "enrolled") throw new Error(`agent join failed: ${JSON.stringify(joined)}`);
  return coreCall<{session_handle: string; member: Member}>(roomID, "POST", "/v1/sessions/agent", identity);
}

test.beforeAll(async () => {
  test.setTimeout(300_000);
  artifacts = mkdtempSync(join(tmpdir(), "teamup-roomscale-real-"));
  project = join(artifacts, "project");
  const binaryDirectory = join(artifacts, "bin");
  const bundle = join(artifacts, "webui-bundle");
  mkdirSync(project); mkdirSync(binaryDirectory); mkdirSync(bundle);
  manager = join(binaryDirectory, "teamup");
  const core = join(binaryDirectory, "teamup-core");
  const build = (name: string, target: string, packagePath: string, cwd: string) => {
    const binary = process.env[`TEAMUP_REAL_BROWSER_${name}_BIN`];
    if (binary) copyFileSync(binary, target);
    else run("go", ["build", "-o", target, packagePath], cwd);
  };
  build("MANAGER", manager, "./cmd/teamup", repositoryRoot);
  build("CORE", core, "./cmd/teamup-core", repositoryRoot);
  build("WEBUI", join(bundle, "teamup-webui"), "./cmd/teamup-webui", pluginRoot);
  copyFileSync(join(pluginRoot, "manifest.json"), join(bundle, "manifest.json"));
  copyFileSync(join(pluginRoot, "THIRD_PARTY_NOTICES.txt"), join(bundle, "THIRD_PARTY_NOTICES.txt"));
  for (const dir of ["schemas", "config-defaults"]) cpSync(join(pluginRoot, dir), join(bundle, dir), {recursive: true}); // the packaged settings schema and defaults
  teamup("init", project);
  teamup("install", core);
  teamup("install", bundle);
  teamup("start");
  const binding = JSON.parse(readFileSync(join(project, ".teamup", "project.json"), "utf8")) as {project_id: string};
  roomID = binding.project_id;

  const launchPath = join(artifacts, "launch-url");
  const opener = join(binaryDirectory, "xdg-open");
  writeFileSync(opener, `#!/bin/sh\nprintf '%s\\n' "$1" > ${JSON.stringify(launchPath)}\n`, {mode: 0o700});
  browserProcess = spawn(manager, ["open"], {cwd: project, env: {...process.env,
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
    try { teamup("stop", "--force"); }
    catch (error) { throw new Error(`could not stop real test room at ${project}; retained for inspection`, {cause: error}); }
  }
  if (artifacts && artifacts.startsWith(join(tmpdir(), "teamup-roomscale-real-"))) rmSync(artifacts, {recursive: true, force: true});
});


test("the Questions page's Answered tab lists an answered batch although the answered list has no total", async ({page}, testInfo) => {
  await pairFromTerminal(page, launchURL, () => browserOutput);
  await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
  let snapshotURL: string | undefined;
  await expect.poll(async () => snapshotURL = await page.evaluate(() =>
    performance.getEntriesByType("resource").map(r => r.name).find(n => new URL(n).pathname.endsWith("/api/v1/snapshot")))).toBeTruthy();
  const snapshotResponse = await page.request.get(snapshotURL!);
  expect(snapshotResponse.status()).toBe(200);
  const snapshot = await snapshotResponse.json() as RoomSnapshot;
  const human = snapshot.caller.member_id!;
  const global = snapshot.channels.find((channel) => channel.global)!.id;
  const asker = await joinAgent(roomID, "roomscale-asker", "Questioner");
  expect(asker.status).toBe(201);
  try {
    const sent = await coreCall<MessageAdmissionResponse>(roomID, "POST", "/v1/messages", {channel_id: global, recipient_member_ids: [human], priority: "normal",
      content: {format: "text/plain", text: "Please decide"}, reply_to_message_id: null, selector_provenance: null,
      question_batch: {answerer_member_id: human, questions: [{id: "q1", prompt: "Which default?", choices: [{id: "a", label: "last_state", recommended: true}, {id: "b", label: "off"}], multi_select: false}]}},
      asker.body.session_handle, {"Idempotency-Key": `roomscale-${Date.now()}`});
    expect(sent.status).toBe(201);
    if (page.viewportSize()!.width < 640) await page.getByRole("button", {name: "Channels", exact: true}).click();
    const questions = page.getByRole("button", {name: /^Questions/});
    await expect(questions.getByRole("img", {name: "1 question waiting for your answer"})).toBeVisible();
    await questions.click();
    await expect(page.locator("#messages-heading")).toHaveText("Questions");
    await page.locator(".question-row .question-row-header").filter({hasText: "Questioner"}).click();
    const form = page.getByRole("region", {name: "Questions for you"});
    await form.getByRole("radio", {name: /last_state/}).check();
    await form.getByRole("button", {name: "Submit answers", exact: true}).click();
    await expect(page.getByRole("status").filter({hasText: "Answers sent to Questioner."})).toBeVisible();
    await expect(page.locator(".question-row-panel")).toHaveCount(0);
    // the open list has total 3 style counts in the badge; the Answered tab's list has none
    await page.screenshot({path: testInfo.outputPath("before-answered-tab.png")});
    await expect(page.getByRole("button", {name: "Answered", exact: true})).toBeVisible();
    await page.getByRole("button", {name: "Answered", exact: true}).click();
    await expect(page.getByRole("button", {name: "Answered", exact: true})).toHaveAttribute("aria-pressed", "true");
    await expect(page.locator(".question-row .question-row-header").filter({hasText: "Questioner"})).toBeVisible();
    await expect(page.locator(".list-page-header ~ [role=alert], .list-page [role=alert]")).toHaveCount(0);
    await expect(page.getByText("No answered questions yet.")).toHaveCount(0);
  } finally {
    const closed = await coreCall(roomID, "DELETE", "/v1/session", undefined, asker.body.session_handle);
    expect(closed.status).toBe(204);
  }
});
