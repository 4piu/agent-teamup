import {pairFromTerminal} from "./auth-helpers";
import {expect, test} from "./csp-test";
import {execFileSync, spawn, type ChildProcess} from "node:child_process";
import {cpSync, copyFileSync, existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync} from "node:fs";
import {request as unixRequest} from "node:http";
import {tmpdir} from "node:os";
import {dirname, join, resolve} from "node:path";
import {fileURLToPath} from "node:url";
import type {Member, Message, MessageAdmissionResponse, MessagePage, RoomSnapshot} from "../frontend/src/types";

// One end-to-end check of Q&A against the real core : an
// agent asks the human a batch through the core API (the CLI cannot send
// one), the human answers in the browser, and the real core produces the one
// generated reply. Decision: a disposable core and Web UI, no model or
// provider. Serves: proof that submit, the reply and the state agree with
// the real server, which the mock cannot show. Evidence: the mock keeps no
// rules of its own. Alternative: extending real-room.spec.ts, a file other
// work owns. Cost: it builds binaries and needs its own run grant.
const pluginRoot = resolve(dirname(fileURLToPath(import.meta.url)), "..");
const repositoryRoot = resolve(pluginRoot, "../..");
test.skip(process.platform !== "linux" || process.env.TEAMUP_RUN_QA_REAL !== "1", "opt in with TEAMUP_RUN_QA_REAL=1 on Linux: a disposable core and Web UI, no providers or models; uses a Linux abstract Unix socket");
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

test.beforeEach(async () => {
  test.setTimeout(300_000);
  browserProcess = undefined;
  browserOutput = "";
  artifacts = mkdtempSync(join(tmpdir(), "teamup-qa-real-"));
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

test.afterEach(async () => {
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
  if (artifacts && artifacts.startsWith(join(tmpdir(), "teamup-qa-real-"))) rmSync(artifacts, {recursive: true, force: true});
});


async function pairedSnapshot(page: import("@playwright/test").Page) {
  // a healthy connection has no success banner.
  await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
  // Use the real transport's authenticated path and current tab/load identity.
  let snapshotURL: string | undefined;
  await expect.poll(async () => snapshotURL = await page.evaluate(() =>
    performance.getEntriesByType("resource").map(r => r.name).find(n => new URL(n).pathname.endsWith("/api/v1/snapshot")))).toBeTruthy();
  const api = (path: string) => {
    const url = new URL(snapshotURL!), requested = new URL(path, "http://fixture/");
    url.pathname = url.pathname.replace(/\/snapshot$/, requested.pathname);
    for (const [key, value] of requested.searchParams) url.searchParams.set(key, value);
    return url.href;
  };
  const snapshotResponse = await page.request.get(api("snapshot"));
  expect(snapshotResponse.status()).toBe(200);
  const snapshot = await snapshotResponse.json() as RoomSnapshot;
  return {api, snapshot};
}

test("a human answers an agent's question batch and the real core sends exactly one reply", async ({page}) => {
  await pairFromTerminal(page, launchURL, () => browserOutput);
  const {api, snapshot} = await pairedSnapshot(page);
  const human = snapshot.caller.member_id!;
  const global = snapshot.channels.find((channel) => channel.global)!.id;
  const asker = await joinAgent(roomID, "real-qa-asker", "Questioner");
  expect(asker.status).toBe(201);
  try {
    const sent = await coreCall<MessageAdmissionResponse>(roomID, "POST", "/v1/messages", {channel_id: global, recipient_member_ids: [human], priority: "normal",
      content: {format: "text/plain", text: "Please decide"}, reply_to_message_id: null, selector_provenance: null,
      question_batch: {answerer_member_id: human, questions: [
        {id: "q1", prompt: "Which default?", choices: [{id: "a", label: "last_state", recommended: true}, {id: "b", label: "off"}], multi_select: false},
        {id: "q2", prompt: "Anything else?", choices: [], multi_select: false}]}},
      asker.body.session_handle, {"Idempotency-Key": `real-qa-${Date.now()}`});
    expect(sent.status).toBe(201);
    const sourceID = sent.body.message.id;

    // Open the phone navigation before checking its Questions entry.
    if (page.viewportSize()!.width < 640) await page.getByRole("button", {name: "Channels", exact: true}).click();
    // The count appears on the Questions entry, with its own accessible name.
    const questions = page.getByRole("button", {name: /^Questions/});
    await expect(questions.getByRole("img", {name: "1 question waiting for your answer"})).toBeVisible();
    await questions.click();
    await expect(page.locator("#messages-heading")).toHaveText("Questions");
    await page.locator(".question-row .question-row-header").filter({hasText: "Questioner"}).click();
    const form = page.getByRole("region", {name: "Questions for you"});
    await form.getByRole("radio", {name: /last_state/}).check();
    await form.getByRole("textbox", {name: "Answer to question 2"}).fill("Keep the CLI wording.");
    await form.getByRole("button", {name: "Submit answers", exact: true}).click();
    await expect(page.getByRole("status").filter({hasText: "Answers sent to Questioner."})).toBeVisible();
    await expect(page.locator(".question-row-panel")).toHaveCount(0);

    const source = await (await page.request.get(api(`messages/${sourceID}`))).json() as Message;
    expect(source.question_batch).toMatchObject({state: "answered", reply_status: "sent", answers: [
      {question_id: "q1", choice_ids: ["a"], text: ""}, {question_id: "q2", choice_ids: [], text: "Keep the CLI wording."}]});
    const replyID = source.question_batch!.reply_message_id!;
    const reply = await (await page.request.get(api(`messages/${replyID}`))).json() as Message;
    expect(reply).toMatchObject({sender_member_id: human, recipient_member_ids: [asker.body.member.id], reply_to_message_id: sourceID});
    expect(reply.content.text).toContain("Choice: last_state");
    expect(reply.content.text).toContain("Keep the CLI wording.");
    // Exactly one reply to the source, however many times the page refreshed.
    const history = await (await page.request.get(api(`messages?channel_id=${global}&at_or_before_sequence=${snapshot.through_sequence + 100}&limit=100`))).json() as MessagePage;
    expect(history.messages.filter((message) => message.reply_to_message_id === sourceID)).toHaveLength(1);
  } finally {
    const closed = await coreCall(roomID, "DELETE", "/v1/session", undefined, asker.body.session_handle);
    expect(closed.status).toBe(204);
  }
});

test("a withdrawn question stays expanded until its header is closed", async ({page}) => {
  await pairFromTerminal(page, launchURL, () => browserOutput);
  const {snapshot} = await pairedSnapshot(page);
  const human = snapshot.caller.member_id!;
  const global = snapshot.channels.find(channel => channel.global)!.id;
  const name = "Withdrawing Asker";
  const asker = await joinAgent(roomID, "real-withdrawing-asker", name);
  expect(asker.status).toBe(201);
  const handle = asker.body.session_handle;
  try {
    const sent = await coreCall<MessageAdmissionResponse>(roomID, "POST", "/v1/messages", {
      channel_id: global, recipient_member_ids: [human], priority: "normal",
      content: {format: "text/plain", text: "A question I will withdraw"},
      question_batch: {answerer_member_id: human, questions: [
        {id: "q1", prompt: "What do you think?", choices: [], multi_select: false},
      ]},
    }, handle, {"Idempotency-Key": "withdrawal-source"});
    expect(sent.status).toBe(201);
    if (page.viewportSize()!.width < 640) await page.getByRole("button", {name: "Channels", exact: true}).click();
    await page.getByRole("button", {name: /^Questions/}).click();
    const id = sent.body.message.id;
    const row = page.locator(`[data-question-id="${id}"]`);
    const header = row.locator(".question-row-header");
    await header.click();
    const panel = row.locator(".question-row-panel");
    await expect(panel.getByRole("button", {name: "Submit answers"})).toBeVisible();
    const withdrawn = await coreCall(roomID, "POST", `/v1/messages/${id}/question-batch:withdraw`,
      {}, handle, {"Idempotency-Key": "withdrawal-action"});
    expect(withdrawn.status).toBe(200);
    await expect(panel).toContainText(`Withdrawn by ${name}.`);
    await expect(header).toHaveAttribute("aria-expanded", "true");
    await header.click();
    await expect(row).toHaveCount(0);
  } finally {
    expect((await coreCall(roomID, "DELETE", "/v1/session", undefined, handle)).status).toBe(204);
  }
});
