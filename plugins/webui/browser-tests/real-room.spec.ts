import {openMemberCard,closeMemberCard} from "./member-card-helpers";
import {pairW1W2FromTerminal as pairFromTerminal} from "./w1w2-helpers";
import {expect, test, type Page} from "@playwright/test";
import {chooseRecipient,clearDefaultRecipients} from "./composer-helpers";
import {chooseStatus, openProjectRename} from "./preference-controls";
import {execFileSync, spawn, type ChildProcess} from "node:child_process";
import {createHash} from "node:crypto";
import {copyFileSync, existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync} from "node:fs";
import {request as unixRequest} from "node:http";
import {tmpdir} from "node:os";
import {dirname, join, resolve} from "node:path";
import {fileURLToPath} from "node:url";
import type {SeenResponse, Member, MessageAdmissionResponse, RoomSnapshot} from "../frontend/src/types";

const pluginRoot = resolve(dirname(fileURLToPath(import.meta.url)), "..");
const repositoryRoot = resolve(pluginRoot, "../..");
const apiMatchers = new Map<string, (url: URL) => boolean>();
function apiPath(path: string) {
  if (!apiMatchers.has(path)) apiMatchers.set(path, url => url.pathname.endsWith(path));
  return apiMatchers.get(path)!;
}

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
// The visible address is the public project path after pairing. Use the actual
// authenticated API locator already issued by this tab, including tab/load.
async function browserAPI(page: Page, path: string) {
  let snapshot: string | undefined;
  await expect.poll(async () => snapshot=await page.evaluate(()=>performance.getEntriesByType("resource").map(r=>r.name).find(n=>new URL(n).pathname.endsWith("/api/v1/snapshot")))).toBeTruthy();
  if(!snapshot)throw new Error("No authenticated snapshot request was observed.");
  const url=new URL(snapshot);url.pathname=url.pathname.replace(/\/snapshot$/,path);return url.href;
}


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

async function attachDisposableAgent(roomID: string): Promise<void> {
  const created = await joinAgent(roomID, "real-webui-retry", "Disposable Worker");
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

test("P6 R-30/R-35: real core BYOC Pause and Resume use worker commands and preserve identity", async ({page}) => {
  const attached = await joinAgent(roomID, "real-webui-pause", "Pause Probe");
  expect(attached.status).toBe(201);
  const memberID = attached.body.member.id;
  try {
    await pairFromTerminal(page, launchURL, () => browserOutput);
    await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
    if(page.viewportSize()!.width<640)await page.getByRole("button",{name:"Members",exact:true}).click();
    const person = page.locator("#roster-panel .person").filter({hasText:"Pause Probe"});
    const memberURL = await browserAPI(page,`/members/${memberID}`);
    const commands:Array<{kind:string;args:unknown;idempotency_key:string}>=[];
    for(const kind of ["pause","resume"]) {
      const label=kind==="pause"?"Pause room delivery":"Resume room delivery";
      await person.getByRole("button",{name:"Actions for Pause Probe"}).click();
      await page.getByRole("menuitem",{name:label,exact:true}).click();
      const response=page.waitForResponse(response=>response.request().method()==="POST" && new URL(response.url()).pathname.endsWith(`/workers/${memberID}/commands`));
      await page.getByRole("dialog",{name:`${label} for Pause Probe?`,exact:true}).getByRole("button",{name:label,exact:true}).click();
      const admission=await response;
      expect(admission.status()).toBe(201);
      const body=admission.request().postDataJSON();commands.push(body);
      expect(body).toEqual({kind,args:{},idempotency_key:expect.any(String)});
      expect(body.idempotency_key).toMatch(/^[0-9a-f-]{36}$/);
      expect(await admission.json()).toMatchObject({member_id:memberID,kind,state:"done"});
      await expect.poll(async()=>(await(await page.request.get(memberURL)).json()).mail_paused).toBe(kind==="pause");
      const member=await(await page.request.get(memberURL)).json();expect(member.id).toBe(memberID);expect(member.control_mode).toBe("byoc");
      const card=await openMemberCard(page,person);await expect(card.locator(".fact").filter({has:page.locator("dt",{hasText:/^Delivery$/})})).toContainText(kind==="pause"?"Paused":"Active");await closeMemberCard(page);
    }
    expect(commands[1].idempotency_key).not.toBe(commands[0].idempotency_key);
  } finally {
    const closed = await coreCall(roomID,"DELETE","/v1/session",undefined,attached.body.session_handle);
    expect(closed.status).toBe(204);
  }
});

test("real core manual status remains usable with native browser timers", async ({page}) => {
  const errors: string[] = []; page.on("pageerror", (error) => errors.push(error.message));
  await pairFromTerminal(page, launchURL, () => browserOutput);
  await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
  const picker = page.getByRole("button", {name: "Your status", exact: true});
  await chooseStatus(page, picker, "busy");
  await chooseStatus(page, picker, "available");
  await page.getByRole("textbox", {name: "Message", exact: true}).fill("Native timer activity");
  await expect(picker).toHaveAttribute("data-status", "available");
  expect(errors).toEqual([]);
});

test("real core manual status works through session:use with activity URLs blocked", async ({page}) => {
  const blocked: string[] = [];
  await page.route(apiPath("/api/v1/activity"), (route) => {
    blocked.push(route.request().url());
    return route.abort("blockedbyclient");
  });
  await pairFromTerminal(page, launchURL, () => browserOutput);
  await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
  const picker = page.getByRole("button", {name: "Your status", exact: true});
  const used = page.waitForResponse((response) => response.request().method() === "POST" && new URL(response.url()).pathname.endsWith("/api/v1/session:use"));
  await chooseStatus(page, picker, "busy");
  expect((await used).status()).toBe(204);
  expect(blocked).toEqual([]);
  await page.reload();
  await showChannelNavigation(page);
  await expect(picker).toHaveAttribute("data-status", "busy");
  await chooseStatus(page, picker, "available");
});

test("real core publishes manual status and browser automatic away independently of presence", async ({page}) => {
  await page.clock.install(); await pairFromTerminal(page, launchURL, () => browserOutput);
  await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
  const picker = page.getByRole("button", {name: "Your status", exact: true});
  await chooseStatus(page, picker, "busy");
  await expect(picker).toHaveAttribute("title", /Online/);
  await chooseStatus(page, picker, "available");
  await picker.click();
  const panel = page.getByRole("dialog", {name: "Choose your status", exact: true});
  await panel.getByRole("combobox", {name: "Set me away after", exact: true}).selectOption("5");
  await page.keyboard.press("Escape");
  await page.clock.fastForward(5 * 60000);
  await expect(picker).toHaveAttribute("data-status", "away");
  await expect(picker).toContainText("Away (automatic)");
  await expect(picker).toHaveAttribute("title", /Online/);
  await page.getByRole("textbox", {name: "Message", exact: true}).press("a");
  await expect(picker).toHaveAttribute("data-status", "available");
});

test("real core admits browser files once, serves exact bytes, and removes only the selected file", async ({page}) => {
  await pairFromTerminal(page, launchURL, () => browserOutput);
  await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
  await clearDefaultRecipients(page);
  await chooseRecipient(page, {label: "Disposable Worker"});
  const png = Buffer.from("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+j4R8AAAAASUVORK5CYII=", "base64");
  const log = Buffer.from("attachment integration log\nsecond line\n");
  const html = Buffer.from("<h1>Download only</h1>");
  const files = [{name: "real screenshot.png", mimeType: "image/png", buffer: png},
    {name: "real server.log", mimeType: "application/octet-stream", buffer: log},
    {name: "real page.html", mimeType: "text/html", buffer: html}];
  await page.getByLabel("Choose attachments").setInputFiles(files);
  const attempts: Array<{key: string | undefined; message: string; files: Array<{name: string; type: string; hash: string}>}> = [];
  let admitted: MessageAdmissionResponse | undefined;
  let csrfToken = "";
  let retryFinished!: () => void;
  const retryCompletion = new Promise<void>(resolve => { retryFinished = resolve; });
  await page.route(apiPath("/api/v1/messages"), async (route) => {
    const request = route.request();
    if (request.method() !== "POST") return route.continue();
    csrfToken = request.headers()["x-teamup-csrf"];
    const form = await new Request(request.url(), {method: "POST", headers: {"Content-Type": request.headers()["content-type"]}, body: request.postDataBuffer()!}).formData();
    const declarations: Array<{name: string; type: string; hash: string}> = [];
    for (const value of form.getAll("file")) {
      if (typeof value === "string") throw new Error("file part was text");
      declarations.push({name: value.name, type: value.type, hash: createHash("sha256").update(Buffer.from(await value.arrayBuffer())).digest("hex")});
    }
    const message = form.get("message");
    attempts.push({key: request.headers()["idempotency-key"], message: typeof message === "string" ? message : await message!.text(), files: declarations});
    const response = await route.fetch();
    expect(response.status()).toBe(attempts.length === 1 ? 201 : 200);
    const result = await response.json() as MessageAdmissionResponse;
    if (attempts.length === 1) { admitted = result; await route.abort("failed"); }
    else { expect(result.idempotency_replayed).toBe(true); expect(result.message.id).toBe(admitted!.message.id); await route.fulfill({response}); retryFinished(); }
  });
  await page.getByRole("button", {name: "Send message"}).click();
  await expect(page.locator(".composer").getByRole("button", {name: "Retry", exact: true})).toBeVisible();
  await page.locator(".composer").getByRole("button", {name: "Retry", exact: true}).click();
  await retryCompletion;
  await expect(page.locator(".composer").getByRole("button", {name: "Retry", exact: true})).toHaveCount(0);
  await page.unroute(apiPath("/api/v1/messages"));
  expect(attempts).toHaveLength(2);
  expect(attempts[1]).toEqual(attempts[0]);
  const message = admitted!.message;
  expect(message.content.text).toBe("");
  expect(message.attachments).toHaveLength(3);
  const article = page.getByRole("article", {name: /Message from/}).filter({has: page.locator(`[data-attachment-id="${message.attachments![0].id}"]`)});
  await expect(article).toBeVisible();
  await expect(article.locator(".message-attachments img")).toHaveCount(0);
  for (const [index, attachment] of message.attachments!.entries()) {
    const response = await page.request.get(await browserAPI(page, `/attachments/${attachment.id}`));
    expect(response.status()).toBe(200);
    expect(await response.body()).toEqual(files[index].buffer);
    expect(attachment.sha256).toBe(createHash("sha256").update(files[index].buffer).digest("hex"));
    expect(readFileSync(join(project, ".teamup", "data", "attachments", attachment.id))).toEqual(files[index].buffer);
    expect(response.headers()["content-disposition"]).toContain(index === 2 ? "attachment;" : "inline;");
    if (index === 1) expect(response.headers()["content-type"]).toBe("text/plain; charset=utf-8");
  }
  await article.getByRole("button", {name: "real screenshot.png", exact: true}).click();
  const imageDialog = page.getByRole("dialog", {name: "real screenshot.png", exact: true});
  await expect(imageDialog.locator("img")).toBeVisible();
  await expect.poll(() => imageDialog.locator("img").evaluate((image: HTMLImageElement) => image.naturalWidth)).toBeGreaterThan(0);
  await page.keyboard.press("Escape");
  await page.getByRole("button", {name: "Settings", exact: true}).click();
  await page.getByRole("tab", {name: "Attachments", exact: true}).click();
  const list = page.getByRole("region", {name: "Room attachments", exact: true});
  await expect(list).toContainText("3 files");
  await expect(list).toContainText("real server.log");
  // Another admission while the list stays open must refresh from the real
  // durable message.accepted envelope, not a mock-only event name or reopen.
  const other = await page.request.post(await browserAPI(page, "/messages"), {
    headers: {"X-Teamup-CSRF": csrfToken, "Origin": new URL(page.url()).origin, "Idempotency-Key": `real-open-list-${Date.now()}`},
    multipart: {message: {name: "blob", mimeType: "application/json", buffer: Buffer.from(attempts[0].message)},
      file: {name: "arrived while open.log", mimeType: "text/plain", buffer: Buffer.from("new while open\n")}}
  });
  expect(other.status()).toBe(201);
  await expect(list).toContainText("4 files");
  await expect(list).toContainText("arrived while open.log");
  await list.getByRole("button", {name: "Remove attachment real server.log", exact: true}).click();
  await page.getByRole("dialog", {name: "Remove real server.log?", exact: true}).getByRole("button", {name: "Remove permanently", exact: true}).click();
  await expect(list).toContainText("3 files");
  expect(existsSync(join(project, ".teamup", "data", "attachments", message.attachments![1].id))).toBe(false);
  const stored = await page.request.get(await browserAPI(page, `/messages/${message.id}`));
  expect((await stored.json()).attachments.map((item: {removed: boolean}) => item.removed)).toEqual([false, true, false]);
  const removed = await page.request.get(await browserAPI(page, `/attachments/${message.attachments![1].id}`));
  expect(removed.status()).toBe(410);
});

test("AT220-01 integration: configured project name survives second-tab reload without changing identity", async ({page,context},info)=>{
 info.annotations.push({type:"stage",description:"integration: legacy real-room harness and full redesign gate; new slice coverage is next-slice.real.spec.ts"});
 teamup("config","set","display_name","Disposable 协作 🚀");teamup("config","reload");
 await pairFromTerminal(page,launchURL,()=>browserOutput);await expect(page.locator(".connection")).toHaveAttribute("data-state","connected");const before=await (await page.request.get(await browserAPI(page, "/snapshot"))).json();
 const panel=await openProjectRename(page);await expect(panel.getByRole("textbox",{name:"Project name",exact:true})).toHaveCount(0);await expect(page).toHaveTitle("Disposable 协作 🚀 · Teamup");const other=await context.newPage();
 try{await pairFromTerminal(other,launchURL,()=>browserOutput);await other.reload();await expect(other).toHaveTitle("Disposable 协作 🚀 · Teamup");const config=await (await other.request.get(await browserAPI(other, "/config"))).json();expect(config.entries.find((e:{key:string})=>e.key==="display_name").running).toBe("Disposable 协作 🚀");const after=await (await other.request.get(await browserAPI(other, "/snapshot"))).json();expect(after.project).toEqual(before.project);}finally{await other.close();}
});

test("real core preserves exact browser admission and shows live read state", async ({page}) => {
  await pairFromTerminal(page, launchURL, () => browserOutput);
  await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
  await clearDefaultRecipients(page);
  await chooseRecipient(page, {label: "Disposable Worker"});
  const text = `real-core-retry-${Date.now()}`;
  await page.getByRole("textbox", {name: "Message"}).fill(text);
  const attempts: Array<{key: string | undefined; body: string | null}> = [];
  await page.route(apiPath("/api/v1/messages"), async (route) => {
    if (route.request().method() !== "POST") return route.continue();
    attempts.push({key: route.request().headers()["idempotency-key"], body: route.request().postData()});
    if (attempts.length === 1) {
      const committed = await route.fetch();
      expect(committed.status()).toBe(201);
      await route.abort("failed");
    } else {
      await route.continue();
    }
  });
  await page.getByRole("button", {name: "Send message"}).click();
  await expect(page.locator(".composer").getByRole("button", {name: "Retry", exact: true})).toBeVisible();
  // Accepted-message local apply, rather than an obsolete full-snapshot read,
  // is the barrier before retrying the frozen request (AT-134 C-8).
  await expect(page.locator("#message-scroller").getByRole("article").filter({hasText: text})).toHaveCount(1);
  await expect(page.getByRole("textbox", {name: "Message"})).toHaveValue(text);
  await expect(page.locator(".recipient-chips")).toContainText("Disposable Worker");
  const beforeRetry = JSON.parse(teamup("chat", "history", "--limit", "100", "--json")) as {messages: Array<{content: {text: string}}>};
  expect(beforeRetry.messages.filter((message) => message.content.text === text)).toHaveLength(1);

  await page.locator(".composer").getByRole("button", {name: "Retry", exact: true}).click();
  await expect(page.getByRole("article", {name: /Message from/}).getByText(text)).toBeVisible();
  expect(attempts).toHaveLength(2);
  expect(attempts[0].key).toMatch(/^[0-9a-f-]{36}$/);
  expect(attempts[1]).toEqual(attempts[0]);
  const afterRetry = JSON.parse(teamup("chat", "history", "--limit", "100", "--json")) as {messages: Array<{content: {text: string}}>};
  expect(afterRetry.messages.filter((message) => message.content.text === text)).toHaveLength(1);
  const originalArticle = page.getByRole("article", {name: /Message from/}).filter({hasText: text});
  // The recipient has not acknowledged it: unread shows nothing.
  await expect(originalArticle.locator(".read-state")).toHaveCount(0);
  await page.unroute(apiPath("/api/v1/messages"));

  // This is a protocol fixture for an agent's acknowledgment, not evidence of native harness support.
  const created = await joinAgent(roomID, "real-webui-priority", "Protocol Worker");
  expect(created.status).toBe(201);
  const handle = created.body.session_handle;
  const memberID = created.body.member.id;
  expect(typeof handle).toBe("string");
  expect(typeof memberID).toBe("string");
  let closed = false;
  try {
    const published = await coreCall(roomID, "PUT", "/v1/session/agent-status", {
      status: "busy", reason: null, observed_at: new Date().toISOString(),
      native_support: {start: true, queue: false, steer: true, interrupt: false}
    }, handle);
    expect(published.status).toBe(200);
    await page.getByRole("button",{name:"Add recipient",exact:true}).click();
    await expect(page.getByRole("dialog",{name:"Add recipient",exact:true}).getByRole("button",{name:"Protocol Worker",exact:true})).toHaveCount(1);await page.keyboard.press("Escape");
    if (page.viewportSize()!.width < 640) await page.getByRole("button", {name: "Members", exact: true}).click();
    const person = page.locator("#roster-panel .person").filter({hasText: "Protocol Worker"});
    await expect(person.getByText("Working", {exact: true})).toBeVisible();
    const memberResponse = await page.request.get(await browserAPI(page, `/members/${memberID}`));
    expect(memberResponse.status()).toBe(200);
    const member = await memberResponse.json() as Member;
    const snapshotResponse = await page.request.get(await browserAPI(page, "/snapshot"));
    expect(snapshotResponse.status()).toBe(200);
    const snapshot = await snapshotResponse.json() as RoomSnapshot;
    expect(snapshot.members.find(value => value.id === memberID)).toEqual(member);
    expect(snapshot.live.members.find(value => value.id === memberID)).toEqual(member);
    expect(member).toMatchObject({membership: "active", presence: "online", mail_paused: false, control_mode: "byoc",
      activity: {status: "busy", reason: null, historical: false}});
    for (const field of ["status", "reason", "observed_at", "online", "work_state", "agent_status", "delivery_methods", "native_support"]) expect(member).not.toHaveProperty(field);

    if (page.viewportSize()!.width < 640) await page.locator("#roster-panel").getByRole("button", {name: "Close", exact: true}).click();
    await clearDefaultRecipients(page);
    await chooseRecipient(page, {label: "Protocol Worker"});
    const readText = "Seen updates live after the agent presents the message";
    await page.getByRole("textbox", {name: "Message"}).fill(readText);
    const sendResponse = page.waitForResponse(response => response.request().method() === "POST" && new URL(response.url()).pathname.endsWith("/api/v1/messages"));
    await page.getByRole("button", {name: "Send message"}).click();
    const admittedResponse = await sendResponse;
    expect(admittedResponse.status()).toBe(201);
    const admitted = await admittedResponse.json() as MessageAdmissionResponse;
    expect(admitted).not.toHaveProperty("recipient_results");
    // P5 R-22/R-35 and interfaces/p5.yaml ReadState: no stored state field.
    expect(admitted.message.read_state).toEqual([{member_id: memberID, seen_at: null, reply_state: null, replied_at: null}]);
    const readArticle = page.getByRole("article", {name: /Message from/}).filter({hasText: readText});
    await expect(readArticle).toBeVisible();
    await expect(readArticle.getByRole("button", {name: "Seen by Protocol Worker; show who", exact: true})).toHaveCount(0);
    const seen = await coreCall<SeenResponse>(roomID, "POST", `/v1/members/${memberID}/inbox:seen`, {ids: [admitted.message.id]}, handle);
    expect(seen.status).toBe(200);
    expect(seen.body.items).toEqual([{id: admitted.message.id, state: "seen", seen_at: expect.any(String)}]);
    // The envelope-only durable event makes the view re-read the message.
    await expect(readArticle.getByRole("button", {name: "Seen by Protocol Worker; show who", exact: true})).toBeVisible();
    await page.reload();
    await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
    await expect(page.getByRole("article", {name: /Message from/}).filter({hasText: readText}).getByRole("button", {name: "Seen by Protocol Worker; show who", exact: true})).toBeVisible();
    for (const removed of ["Queued in Teamup", "Steered", "Redeliver", "Clear pending queue"]) await expect(page.getByText(removed)).toHaveCount(0);
    // P7 P-5 / R-15 (57cdc265): offline rows use a dot and last-seen
    // detail; historical activity remains an exact member-document fact.
    const ended = await coreCall(roomID, "DELETE", "/v1/session", undefined, handle);
    expect(ended.status).toBe(204);
    closed = true;
    if (page.viewportSize()!.width < 640) await page.getByRole("button", {name: "Members", exact: true}).click();
    const offline = page.locator(".person").filter({hasText: "Protocol Worker"});
    await expect(offline.locator(".person-presence-dot")).toHaveCount(1);
    await expect(offline.locator(".member-presence")).toHaveText(/^Offline · last seen .+/);
    const historicalResponse = await page.request.get(await browserAPI(page, `/members/${memberID}`));
    expect(historicalResponse.status()).toBe(200);
    expect((await historicalResponse.json()).activity).toMatchObject({status: "busy", reason: null, historical: true});
  } finally {
    if (!closed) {
      const closedResponse = await coreCall(roomID, "DELETE", "/v1/session", undefined, handle);
      expect(closedResponse.status).toBe(204);
    }
  }
});

/**
 * AT-134 case list, written from the reader's point of view:
 * - A message sent in another open tab appears once, in order, without the reader losing or reloading the room around it.
 * - Every well-formed accepted message advances open Mentions, For you and Questions views, including a message in another channel.
 * - A message in another channel stays out of the open channel; an existing copy of the sender's own message is still read only when needed and is not duplicated.
 * - Unread counts refresh only for a person addressed by the message; bystanders do not pay for an inbox read.
 * - Mentions, For you and Questions each refresh once while open and do no work while closed. The real-browser probe below uses For you.
 * - A 404 removes any shown copy and advances an affected open view; other failed or malformed exact reads do one safe room refresh and use AT-144's Out of date notice if that refresh cannot finish.
 * - The batch threshold counts every distinct ID which issues an exact read, even when the tab already shows a copy.
 * - A locally applied message survives an older room refresh racing it.
 * - The same behavior holds with two tabs and realistic history, and no internal error text or brief connection notice appears.
 */
async function sendAT134Message(page: Page, text: string): Promise<MessageAdmissionResponse> {
  await clearDefaultRecipients(page);
  await chooseRecipient(page, {label: "Disposable Worker"});
  await page.getByRole("textbox", {name: "Message", exact: true}).fill(text);
  const response = page.waitForResponse((value) => value.request().method() === "POST" && new URL(value.url()).pathname.endsWith("/api/v1/messages"));
  await page.getByRole("button", {name: "Send message", exact: true}).click();
  const admitted = await response;
  expect(admitted.status()).toBe(201);
  return await admitted.json() as MessageAdmissionResponse;
}

async function sendAT134Mention(page: Page, text: string): Promise<MessageAdmissionResponse> {
  await clearDefaultRecipients(page);
  await chooseRecipient(page, {label: "Disposable Worker"});
  const box = page.getByRole("textbox", {name: "Message", exact: true});
  await box.fill(`${text} @own`);
  await expect(page.getByRole("listbox", {name: "Members to mention"})).toBeVisible();
  await box.press("Enter");
  const response = page.waitForResponse((value) => value.request().method() === "POST" && new URL(value.url()).pathname.endsWith("/api/v1/messages"));
  await page.getByRole("button", {name: "Send message", exact: true}).click();
  const admitted = await response;
  expect(admitted.status()).toBe(201);
  return await admitted.json() as MessageAdmissionResponse;
}

async function showChannelNavigation(page: Page) {
  const button = page.getByRole("button", {name: "Channels", exact: true});
  if (await button.isVisible() && await button.getAttribute("aria-expanded") !== "true")
    await button.click();
}

async function createAT134Channel(page: Page, name: string) {
  await showChannelNavigation(page);
  await page.getByRole("button", {name: "New channel", exact: true}).click();
  const dialog = page.getByRole("dialog", {name: "New channel", exact: true});
  await dialog.getByRole("textbox", {name: "Name", exact: true}).fill(name);
  await dialog.getByRole("textbox", {name: "Description", exact: true}).fill("AT-134 other-channel revision probe");
  await dialog.getByRole("button", {name: "Create", exact: true}).click();
  await expect(dialog).toHaveCount(0);
  // Opening New channel closes the phone drawer, even while it slides away.
  await showChannelNavigation(page);
  await page.locator(".channel-button").filter({hasText: `# ${name}`}).click();
  await expect(page.locator("#messages-heading")).toHaveText(`# ${name}`);
}

function readsAfterMessagePost(sender: Page, reader: Page): string[] {
  const reads: string[] = [];
  let sending = false;
  sender.on("request", request => {
    if (request.method() === "POST" && new URL(request.url()).pathname.endsWith("/api/v1/messages")) sending = true;
  });
  reader.on("request", request => {
    if (sending && request.method() === "GET") reads.push(new URL(request.url()).pathname + new URL(request.url()).search);
  });
  return reads;
}

test("AT-134: another open tab applies one accepted message without rereading the room", async ({page, context}, testInfo) => {
  await pairFromTerminal(page, launchURL, () => browserOutput);
  await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
  const other = await context.newPage();
  try {
    await pairFromTerminal(other, launchURL, () => browserOutput);
    await expect(other.locator(".connection")).toHaveAttribute("data-state", "connected");
    const reads = readsAfterMessagePost(page, other);
    const admitted = await sendAT134Message(page, `AT-134 two-tab local apply ${Date.now()}`);
    await expect(other.locator(`[data-message-id="${admitted.message.id}"]`)).toHaveCount(1);
    await testInfo.attach("reader-requests.json", {body: JSON.stringify(reads, null, 2), contentType: "application/json"});
    expect.soft(reads.filter((path) => new URL(path, "http://fixture.test").pathname.endsWith(`/api/v1/messages/${admitted.message.id}`))).toHaveLength(1);
    expect.soft(reads.filter((path) => new URL(path, "http://fixture.test").pathname.endsWith("/api/v1/snapshot"))).toEqual([]);
    expect.soft(reads.filter((path) => path.includes("/api/v1/messages?"))).toEqual([]);
    expect.soft(reads.filter((path) => path.includes("/inbox?"))).toEqual([]);
  } finally { await other.close(); }
});

test("AT-134: an open For you view rereads once from a local message revision without a room refresh", async ({page, context}, testInfo) => {
  await pairFromTerminal(page, launchURL, () => browserOutput);
  await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
  const other = await context.newPage();
  try {
    await pairFromTerminal(other, launchURL, () => browserOutput);
    await expect(other.locator(".connection")).toHaveAttribute("data-state", "connected");
    const channel = `at134-other-${Date.now()}`;
    await createAT134Channel(page, channel);
    await showChannelNavigation(other);
    await expect(other.locator(".channel-button").filter({hasText: `# ${channel}`})).toBeVisible();
    await other.getByRole("button", {name: "For you", exact: true}).click();
    await expect(other.getByRole("region", {name: "Messages for you"})).not.toHaveAttribute("aria-busy", "true");
    const reads = readsAfterMessagePost(page, other);
    const admitted = await sendAT134Message(page, `AT-134 open-view revision ${Date.now()}`);
    await expect(other.locator(`[data-for-you-id="${admitted.message.id}"]`)).toHaveCount(1);
    await testInfo.attach("open-view-requests.json", {body: JSON.stringify(reads, null, 2), contentType: "application/json"});
    expect.soft(reads.filter((path) => new URL(path, "http://fixture.test").pathname.endsWith(`/api/v1/messages/${admitted.message.id}`))).toHaveLength(1);
    expect.soft(reads.filter((path) => path.includes("involving_member_id="))).toHaveLength(1);
    expect.soft(reads.filter((path) => new URL(path, "http://fixture.test").pathname.endsWith("/api/v1/snapshot"))).toEqual([]);
    expect.soft(reads.filter((path) => path.includes("channel_id="))).toEqual([]);
    expect.soft(reads.filter((path) => path.includes("/inbox?"))).toEqual([]);
  } finally { await other.close(); }
});

test("AT-134: an open Mentions view rereads through the locally applied message without a room refresh", async ({page, context}, testInfo) => {
  await pairFromTerminal(page, launchURL, () => browserOutput);
  await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
  const other = await context.newPage();
  try {
    await pairFromTerminal(other, launchURL, () => browserOutput);
    await expect(other.locator(".connection")).toHaveAttribute("data-state", "connected");
    const channel = `at134-mention-${Date.now()}`;
    await createAT134Channel(page, channel);
    await showChannelNavigation(other);
    await expect(other.locator(".channel-button").filter({hasText: `# ${channel}`})).toBeVisible();
    await other.getByRole("button", {name: "Mentions", exact: true}).click();
    const view = other.getByRole("region", {name: "Mentions", exact: true});
    await expect(view).not.toHaveAttribute("aria-busy", "true");
    const reads = readsAfterMessagePost(page, other);
    const text = `AT-134 open-mentions revision ${Date.now()}`;
    const admitted = await sendAT134Mention(page, text);
    await expect(view.locator("li").filter({hasText: text})).toHaveCount(1);
    await testInfo.attach("open-mentions-requests.json", {body: JSON.stringify(reads, null, 2), contentType: "application/json"});
    expect.soft(reads.filter((path) => new URL(path, "http://fixture.test").pathname.endsWith(`/api/v1/messages/${admitted.message.id}`))).toHaveLength(1);
    expect.soft(reads.filter((path) => path.includes("mentions_member_id="))).toHaveLength(1);
    expect.soft(reads.filter((path) => new URL(path, "http://fixture.test").pathname.endsWith("/api/v1/snapshot"))).toEqual([]);
    expect.soft(reads.filter((path) => path.includes("channel_id="))).toEqual([]);
    expect.soft(reads.filter((path) => path.includes("/inbox?"))).toEqual([]);
  } finally { await other.close(); }
});

test("AT-134 exploratory: one failed message read warns while one room fallback recovers", async ({page, context}, testInfo) => {
  await pairFromTerminal(page, launchURL, () => browserOutput);
  await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
  const other = await context.newPage();
  let releaseFallback = () => {};
  try {
    await pairFromTerminal(other, launchURL, () => browserOutput);
    await expect(other.locator(".connection")).toHaveAttribute("data-state", "connected");
    const reads = readsAfterMessagePost(page, other);
    let failedMessageReads = 0;
    await other.route("**/api/v1/messages/*", async (route) => {
      if (route.request().method() === "GET" && failedMessageReads++ === 0) {
        await route.fulfill({status: 503, json: {error: {code: "store_unavailable", message: "internal exploratory detail"}}});
        return;
      }
      await route.continue();
    });
    let fallbackSnapshots = 0;
    const fallbackHeld = new Promise<void>((resolve) => { releaseFallback = resolve; });
    await other.route(apiPath("/api/v1/snapshot"), async (route) => {
      fallbackSnapshots++;
      await fallbackHeld;
      await route.continue();
    });

    const admitted = await sendAT134Message(page, `AT-134 failed-read fallback ${Date.now()}`);
    const warning = other.getByRole("alert").filter({hasText: "Some information may be out of date."});
    await expect(warning).toBeVisible();
    await expect(warning.getByRole("button", {name: "Refresh", exact: true})).toBeVisible();
    await expect(other.getByText("internal exploratory detail", {exact: true})).toHaveCount(0);
    releaseFallback();
    await expect(other.locator(`[data-message-id="${admitted.message.id}"]`)).toHaveCount(1);
    await expect(warning).toHaveCount(0);
    await testInfo.attach("exploratory-requests.json", {body: JSON.stringify(reads, null, 2), contentType: "application/json"});
    expect.soft(failedMessageReads).toBe(1);
    expect.soft(fallbackSnapshots).toBe(1);
    expect.soft(reads.filter((path) => new URL(path, "http://fixture.test").pathname.endsWith(`/api/v1/messages/${admitted.message.id}`))).toHaveLength(1);
    expect.soft(reads.filter((path) => new URL(path, "http://fixture.test").pathname.endsWith("/api/v1/snapshot"))).toHaveLength(1);
    expect.soft(reads.filter((path) => path.includes("/api/v1/messages?"))).toHaveLength(1);
  } finally {
    releaseFallback();
    await other.close();
  }
});
