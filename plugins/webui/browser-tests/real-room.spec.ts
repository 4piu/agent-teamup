import {expect, test} from "@playwright/test";
import {execFileSync, spawn, type ChildProcess} from "node:child_process";
import {copyFileSync, existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync} from "node:fs";
import {request as unixRequest} from "node:http";
import {tmpdir} from "node:os";
import {dirname, join, resolve} from "node:path";
import {fileURLToPath} from "node:url";
import type {Delivery, Member, MessageAdmissionResponse, RoomSnapshot} from "../frontend/src/types";

const pluginRoot = resolve(dirname(fileURLToPath(import.meta.url)), "..");
const repositoryRoot = resolve(pluginRoot, "../..");
test.skip(process.platform !== "linux", "the real-room gate uses a Linux abstract Unix socket");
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

async function attachDisposableAgent(roomID: string): Promise<void> {
  const created = await coreCall<{session_handle: string; member: Member}>(roomID, "POST", "/v1/sessions/agent", {
    adapter_id: "fixture.local", adapter_version: "1", subject_namespace: "fixture",
    subject_value: "real-webui-retry", display_name: "Disposable Worker"
  });
  if (created.status !== 201 || typeof created.body.session_handle !== "string") {
    throw new Error(`disposable agent bootstrap failed: ${JSON.stringify(created)}`);
  }
  const closed = await coreCall(roomID, "DELETE", "/v1/session", undefined, created.body.session_handle);
  if (closed.status !== 204) throw new Error(`disposable agent close failed: ${JSON.stringify(closed)}`);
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
  roomID = binding.project_id;
  await attachDisposableAgent(roomID);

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

test("real core preserves exact browser admission and canonical queue/priority receipts", async ({page}) => {
  await page.goto(launchURL);
  await expect(page.getByRole("status").filter({hasText: "Connected"})).toBeVisible();
  await page.getByRole("checkbox", {name: /Disposable Worker/}).check();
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
  const originalArticle = page.getByRole("article", {name: /Message from/}).filter({hasText: text});
  await expect(originalArticle.getByText("Queued in Teamup", {exact: true})).toBeVisible();
  await page.unroute("**/api/v1/messages");

  // This is a protocol receipt fixture, not evidence of native harness support.
  const created = await coreCall<{session_handle: string; member: Member}>(roomID, "POST", "/v1/sessions/agent", {
    adapter_id: "fixture.local", adapter_version: "1", subject_namespace: "fixture",
    subject_value: "real-webui-priority", display_name: "Protocol Worker"
  });
  expect(created.status).toBe(201);
  const handle = created.body.session_handle;
  const memberID = created.body.member.id;
  expect(typeof handle).toBe("string");
  expect(typeof memberID).toBe("string");
  try {
    const published = await coreCall(roomID, "PUT", "/v1/session/agent-status", {
      status: "busy", reason: null, observed_at: new Date().toISOString(),
      native_support: {start: true, queue: false, steer: true, interrupt: false}
    }, handle);
    expect(published.status).toBe(200);
    await expect(page.getByRole("checkbox", {name: /Protocol Worker/})).toBeVisible();
    const person = page.locator("#roster-panel .person").filter({hasText: "Protocol Worker"});
    await expect(person.getByText("Busy", {exact: true})).toBeVisible();
    const proxyURL = (path: string) => new URL(`api${path}`, page.url()).href;
    const memberResponse = await page.request.get(proxyURL(`/v1/members/${memberID}`));
    expect(memberResponse.status()).toBe(200);
    const member = await memberResponse.json() as Member;
    const snapshotResponse = await page.request.get(proxyURL("/v1/snapshot"));
    expect(snapshotResponse.status()).toBe(200);
    const snapshot = await snapshotResponse.json() as RoomSnapshot;
    expect(snapshot.members.find(value => value.id === memberID)).toEqual(member);
    expect(snapshot.live.members.find(value => value.id === memberID)).toEqual(member);
    expect(member).toMatchObject({membership: "active", status: "busy", delivery_paused: false, control_mode: "byoc", reason: null});
    for (const field of ["online", "work_state", "agent_status", "delivery_methods", "native_support"]) expect(member).not.toHaveProperty(field);

    await page.getByRole("checkbox", {name: /Protocol Worker/}).check();
    const normalText = "Busy normal input stays durably queued";
    await page.getByRole("textbox", {name: "Plain-text message"}).fill(normalText);
    const normalResponse = page.waitForResponse(response => response.request().method() === "POST" && response.url().endsWith("/api/v1/messages"));
    await page.getByRole("button", {name: "Send message"}).click();
    const queuedResponse = await normalResponse;
    expect(queuedResponse.status()).toBe(201);
    const queued = await queuedResponse.json() as MessageAdmissionResponse;
    expect(queued.message.priority).toBe("normal");
    expect(queued.recipient_results).toHaveLength(1);
    expect(queued.recipient_results[0]).toMatchObject({recipient_member_id: memberID, disposition: "queued", queue_location: "teamup", priority_result: null});
    const retained = await coreCall<Delivery>(roomID, "GET", `/v1/deliveries/${queued.recipient_results[0].delivery_id}`, undefined, handle);
    expect(retained.status).toBe(200);
    expect(retained.body).toMatchObject({message_id: queued.message.id, priority: "normal", state: "pending"});
    const normalArticle = page.getByRole("article", {name: /Message from/}).filter({hasText: normalText});
    await expect(normalArticle.getByText("Queued in Teamup", {exact: true})).toBeVisible();

    await page.getByRole("checkbox", {name: /Protocol Worker/}).check();
    await page.getByRole("combobox", {name: "Priority", exact: true}).selectOption("priority");
    const priorityText = "Exact priority receipt is shown as steered";
    await page.getByRole("textbox", {name: "Plain-text message"}).fill(priorityText);
    const priorityResponse = page.waitForResponse(response => response.request().method() === "POST" && response.url().endsWith("/api/v1/messages"));
    await page.getByRole("button", {name: "Send message"}).click();
    let priorityDelivery: Delivery | undefined;
    // Native submission permission comes only after durable input start. This
    // barrier observes admission; it does not guess arrival from a sleep.
    await expect.poll(async () => {
      const pageResult = await coreCall<{deliveries: Delivery[]}>(roomID, "GET", `/v1/deliveries?recipient_member_id=${memberID}&state=pending`, undefined, handle);
      expect(pageResult.status).toBe(200);
      priorityDelivery = pageResult.body.deliveries.find(value => value.priority === "priority");
      return Boolean(priorityDelivery);
    }).toBe(true);
    const started = await coreCall<{input: {id: string; revision: number; delivery_count: number}}>(roomID, "POST", "/v1/session/delivery-inputs:start", {
      kind: "live", delivery_id: priorityDelivery!.id, expected_revision: priorityDelivery!.revision
    }, handle, {"Idempotency-Key": "webui-priority-input"});
    expect(started.status).toBe(200);
    expect(started.body.input.delivery_count).toBe(1);
    const input = started.body.input;
    const inputPage = await coreCall<{messages: Array<{delivery_id: string; message: MessageAdmissionResponse["message"]}>}>(roomID, "GET", `/v1/delivery-inputs/${input.id}/messages`, undefined, handle);
    expect(inputPage.status).toBe(200);
    expect(inputPage.body.messages).toHaveLength(1);
    expect(inputPage.body.messages[0]).toMatchObject({delivery_id: priorityDelivery!.id, message: {content: {text: priorityText}, priority: "priority"}});
    const proof = {expected_revision: input.revision, outcome: "succeeded", boundary: "steered", reason: null,
      priority_result: {action: "steer", outcome: "applied", reason: null}, native_correlation: "webui-protocol-fixture"};
    const finished = await coreCall(roomID, "POST", `/v1/delivery-inputs/${input.id}:finish`, proof, handle);
    expect(finished.status).toBe(200);
    const replayedFinish = await coreCall(roomID, "POST", `/v1/delivery-inputs/${input.id}:finish`, proof, handle);
    expect(replayedFinish.status).toBe(200);
    expect(replayedFinish.body.idempotency_replayed).toBe(true);
    expect(replayedFinish.body.input).toEqual(finished.body.input);
    const steeredResponse = await priorityResponse;
    expect(steeredResponse.status()).toBe(201);
    const steered = await steeredResponse.json() as MessageAdmissionResponse;
    expect(steered.recipient_results).toHaveLength(1);
    expect(steered.recipient_results[0]).toMatchObject({recipient_member_id: memberID, disposition: "steered", queue_location: null,
      priority_result: {action: "steer", outcome: "applied", reason: null}});
    expect(inputPage.body.messages[0].message).toEqual(steered.message);
    const priorityArticle = page.getByRole("article", {name: /Message from/}).filter({hasText: priorityText});
    await expect(priorityArticle.getByText("Steered", {exact: true})).toBeVisible();
    await expect(priorityArticle.getByText("Priority action: steer · applied", {exact: true})).toBeVisible();
    const stillRetained = await coreCall<Delivery>(roomID, "GET", `/v1/deliveries/${retained.body.id}`, undefined, handle);
    expect(stillRetained.body.state).toBe("pending");
  } finally {
    const closed = await coreCall(roomID, "DELETE", "/v1/session", undefined, handle);
    expect(closed.status).toBe(204);
  }
});
