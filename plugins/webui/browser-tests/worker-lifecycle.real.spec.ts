import {openMemberCard,closeMemberCard} from "./member-card-helpers";
import {pairFromTerminalLaunch as pairFromTerminal} from "./settings-and-pairing-helpers";
import {expect, test, type Page} from "./csp-test";
import {chooseRecipient,clearDefaultRecipients} from "./composer-helpers";
import {chooseStatus, openProjectRename} from "./preference-controls";
import {execFileSync, spawn, type ChildProcess} from "node:child_process";
import {createHash} from "node:crypto";
import {cpSync, copyFileSync, existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, renameSync, writeFileSync} from "node:fs";
import {request as unixRequest} from "node:http";
import {tmpdir} from "node:os";
import {dirname, join, resolve} from "node:path";
import {fileURLToPath} from "node:url";
import type {AcknowledgeResponse, Member, MessageAdmissionResponse, RoomSnapshot} from "../frontend/src/types";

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
// The visible address is the public project path after pairing. Use the actual
// authenticated API locator already issued by this tab, including tab/load.
async function browserAPI(page: Page, path: string) {
  const snapshot=await page.evaluate(()=>performance.getEntriesByType("resource").map(r=>r.name).find(n=>new URL(n).pathname.endsWith("/api/v1/snapshot")));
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
  for (const dir of ["schemas", "config-defaults"]) cpSync(join(pluginRoot, dir), join(bundle, dir), {recursive: true}); // the packaged settings schema and defaults
  teamup("init", project);
  teamup("install", core);
  teamup("install", bundle);
  teamup("start");
  const binding = JSON.parse(readFileSync(join(project, ".teamup", "project.json"), "utf8")) as {project_id: string};
  roomID = binding.project_id;
  await installHost();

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
  if (artifacts && artifacts.startsWith(join(tmpdir(), "teamup-real-webui-"))) rmSync(artifacts, {recursive: true, force: true});
});


// Real core plus a tester host using the existing acceptance fixture protocol.
// No native application, model, fabricated browser response or live room.
let hostState = "", hostID = "", hostSequence = 0;
const model = "claude-sonnet-5-5";
const conversation = "12345678-1234-4234-9234-123456789abc";
async function hostCall(method: string, path: string, body?: unknown) {
  const name = `browser-${Date.now()}-${++hostSequence}`;
  const file = join(hostState,"cmd",name);
  writeFileSync(`${file}.tmp`,JSON.stringify({name,kind:"http",method,path,...(body === undefined ? {} : {body})}));
  renameSync(`${file}.tmp`,`${file}.json`);
  const reply = await until(() => existsSync(join(hostState,"out",`${name}.json`)) ? JSON.parse(readFileSync(join(hostState,"out",`${name}.json`),"utf8")) : undefined);
  if(reply.error) throw new Error(`fixture host transport: ${reply.error}`);
  return {status:reply.status as number,body:reply.body ? JSON.parse(reply.body) : null};
}
async function installHost() {
  const bundle=join(artifacts,"host-bundle");hostState=join(artifacts,"host-state");
  for(const dir of [bundle,hostState,join(bundle,"schemas"),join(bundle,"config-defaults")])mkdirSync(dir,{recursive:true,mode:0o700});
  run("go",["build","-tags","acceptance","-o",join(bundle,"teamup-fu-fixture-service"),"./acceptance/followup/fixture-service"],repositoryRoot);
  const manifest=JSON.parse(readFileSync(join(repositoryRoot,"acceptance/followup/fixture-service/manifest.json"),"utf8"));
  Object.assign(manifest,{plugin_id:"fu.host",display_name:"Fixture Host",managed_adapters:[{adapter_id:"claude-stream-json",adapter_version:"1",subject_namespace:"claude-code-session-v1"},{adapter_id:"codex-app-server",adapter_version:"1",subject_namespace:"codex-thread-v1"}],config_schemas:{"templates.json":"schemas/templates.schema.json"}});
  manifest.entrypoint.arguments=[hostState];
  writeFileSync(join(bundle,"manifest.json"),JSON.stringify(manifest));
  writeFileSync(join(bundle,"THIRD_PARTY_NOTICES.txt"),"Tester fixture; no third party dependencies.\n");
  writeFileSync(join(bundle,"config-defaults/settings.json"),JSON.stringify({state_dir:hostState}),{mode:0o600});
  copyFileSync(join(repositoryRoot,"plugins/session-manager/schemas/templates.schema.json"),join(bundle,"schemas/templates.schema.json"));
  teamup("install",bundle);teamup("plugin","enable","fu.host","--json");
  await until(()=>existsSync(join(hostState,"ready"))?true:undefined);
  hostID=readFileSync(join(hostState,"service_id"),"utf8");
  writeFileSync(join(project,".teamup/config/templates.json"),JSON.stringify({"claude-worker":{adapter:"claude-stream-json",model,reasoning_effort:"medium"},"codex-worker":{adapter:"codex-app-server",model:"gpt-5.6",reasoning_effort:"medium"}}),{mode:0o600});
  teamup("config","reload");
  const report=await hostCall("PUT","/v1/hosts/self",{default_folder:project,adapters:[{adapter:"claude-stream-json",available:true,capabilities:{compact:false,stop_task:false,change_model:true},autocompact:{min:100000,max:1000000},default_model:model,default_effort:"medium",models:[{model,efforts:["low","medium","high"]}],remove_options:["keep","archive","delete"],candidates:[{conversation,title:"Previous work",folder:project}]},{adapter:"codex-app-server",available:true,capabilities:{compact:true,stop_task:true,change_model:true},autocompact:{min:100000,max:1000000},default_model:"gpt-5.6",default_effort:"medium",models:[{model:"gpt-5.6",efforts:["low","medium","high"]}],remove_options:["keep","archive","delete"],candidates:[{conversation,title:"Previous work",folder:project}]}]});
  expect(report.status).toBe(204);
}
async function load(page: Page) {
  await pairFromTerminal(page,launchURL,()=>browserOutput);
  await expect(page.locator(".connection")).toHaveAttribute("data-state","connected");
  if(page.viewportSize()!.width<640)await page.getByRole("button",{name:"Members",exact:true}).click();
}
async function finish(commandID: string, outcome="done", text="") {
  const result=await hostCall("POST",`/v1/hosts/self/commands/${commandID}:result`,{outcome,text});
  expect(result.status).toBe(204);
}
async function reportWorker(id: string, patch: Record<string,unknown>={}) {
  const reply=await hostCall("PUT",`/v1/hosts/self/workers/${id}`,{adapter:"claude-stream-json",state:"running",sub_state:"idle",reason:null,model,effort:"medium",autocompact:"auto",context:{used_tokens:80000,window_tokens:200000},resumes_at:null,limits:[{bucket_id:"claude",bucket_label:null,slot:"primary",kind:"five_hour",window_minutes:300,used_percent:37,resets_at:null,observed_at:new Date().toISOString(),source:"fixture.report",historical:false}],recovering_since:null,app_process:null,reason_detail:null,...patch});
  expect(reply.status).toBe(204);
}
async function add(page: Page, mode: "create"|"add_existing", name: string, adapter="claude-stream-json") {
  const template=adapter==="codex-app-server"?"codex-worker":"claude-worker", selectedModel=adapter==="codex-app-server"?"gpt-5.6":model;
  await page.getByRole("button",{name:"Add agent",exact:true}).click();await page.getByRole("menuitem", {name:mode === "create" ? "Create agent" : "Add existing conversation", exact:true}).click();
  const dialog=page.getByRole("dialog",{name:mode === "create" ? "Create agent" : "Add existing conversation",exact:true});
  await expect(dialog.getByRole("combobox",{name:"Template",exact:true})).toHaveValue("claude-worker");
  if(template!=="claude-worker")await dialog.getByRole("combobox",{name:"Template",exact:true}).selectOption(template);
  if(mode==="add_existing"){
    await dialog.getByRole("combobox",{name:"Conversation",exact:true}).selectOption(conversation);
  } else {
    await expect(dialog.getByRole("textbox",{name:"Folder",exact:true})).toHaveValue(project);
    await expect(dialog.getByRole("combobox",{name:"Model",exact:true})).toHaveValue(selectedModel);
    await expect(dialog.getByRole("combobox",{name:"Effort",exact:true})).toHaveValue("medium");
  }
  await dialog.getByRole("textbox",{name:"Name",exact:true}).fill(name);
  await dialog.getByRole("textbox",{name:"Description",exact:true}).fill("Real core browser acceptance");
  const response=page.waitForResponse(r=>r.request().method()==="POST"&&new URL(r.url()).pathname.endsWith("/api/v1/workers"));
  await dialog.getByRole("button",{name:mode==="create"?"Create":"Add",exact:true}).click();
  const admitted=await response;expect(admitted.status()).toBe(201);
  const args={autocompact:"auto",host:hostID,template,display_name:name,description:"Real core browser acceptance",...(mode==="create"?{folder:project,model:selectedModel,effort:"medium"}:{adapter,conversation})};
  expect(admitted.request().postDataJSON()).toEqual({kind:mode,args,idempotency_key:expect.any(String)});
  const result=await admitted.json();expect(result.command.state).toBe("pending");
  if(mode==="create") await expect(dialog).toContainText(`Creating ${name}…`);
  await expect(dialog.getByRole("status").filter({hasText:"Waiting for the agent manager"})).toBeVisible();
  await finish(result.command.command_id);
  await expect(dialog).toHaveCount(0);
  await reportWorker(result.member_id,{adapter,model:selectedModel});
  return result;
}
for(const option of ["keep","archive","delete"] as const) test(`real managed ${option}: create, confirmed facts, context, remove and reload`,async({page},info)=>{
  await load(page);
  const name=`Real ${option}`;
  const created=await add(page,"create",name);
  const row=page.locator("#roster-panel .person").filter({has:page.locator(".person-name",{hasText:name})});
  await expect(row).toBeVisible();
  const fact=(card: ReturnType<Page["locator"]>,label:string)=>card.locator(".fact").filter({has:page.locator("dt",{hasText:new RegExp(`^${label}$`)})});
  let card=await openMemberCard(page,row);
  await expect(fact(card,"Model")).toContainText(`${model} · medium`);
  await expect(fact(card,"Context")).toContainText("40%");
  await expect(fact(card,"Usage").getByRole("meter",{name:"5-hour limit"})).toHaveAttribute("aria-valuetext",/^37% used/);

  await closeMemberCard(page);
  await row.getByRole("button",{name:`Actions for ${name}`,exact:true}).click();
  await page.getByRole("menuitem",{name:"Remove from room",exact:true}).click();
  const dialog=page.getByRole("dialog",{name:`Remove ${name} from the room?`,exact:true});
  await expect(dialog.getByRole("combobox",{name:"Conversation",exact:true})).toHaveValue("keep");
  await expect(dialog.getByRole("combobox",{name:"Conversation",exact:true}).locator("option")).toHaveText(["Keep","Archive","Delete"]);
  await expect(dialog.getByRole("button",{name:"Cancel",exact:true})).toBeFocused();
  await dialog.getByRole("combobox",{name:"Conversation",exact:true}).selectOption(option);
  const removed=page.waitForResponse(r=>r.request().method()==="POST"&&new URL(r.url()).pathname.endsWith(`/workers/${created.member_id}/commands`));
  await dialog.getByRole("button",{name:"Remove from room",exact:true}).click();
  const removal=await removed;expect(removal.status()).toBe(201);
  expect(removal.request().postDataJSON()).toMatchObject({kind:"remove",args:{conversation:option}});
  const removeCommand=await removal.json();
  const removalName = name.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
  await expect(row).toHaveCount(0);await expect(page.locator('.worker-removals p[role="status"]').filter({hasText:new RegExp(`^Removing ${removalName}… Waiting for the agent manager · \\d+s$`)})).toBeVisible();

  await finish(removeCommand.command_id);
  await expect(page.getByText(new RegExp(`^Removing ${removalName}(?:…|:)`))).toHaveCount(0);
  await page.reload();await expect(page.locator(".connection")).toHaveAttribute("data-state","connected");
  // The loaded-profile sentinel lives in Channels, which is hidden while the
  // phone Members drawer is open. Preserve the assertion in its visible pane.
  if(page.viewportSize()!.width<640)await page.getByRole("button",{name:"Channels",exact:true}).click();
  await expect(page.getByLabel("Your profile",{exact:true})).toBeVisible();
  if(page.viewportSize()!.width<640){
    await page.locator("#channel-panel").getByRole("button",{name:"Close",exact:true}).click();
    await page.getByRole("button",{name:"Members",exact:true}).click();
  }
  await expect(page.locator("#roster-panel")).toBeVisible();await expect(row).toHaveCount(0);
  const document=await(await page.request.get(await browserAPI(page,`/members/${created.member_id}`))).json();
  expect(document).toMatchObject({id:created.member_id,membership:"dismissed",control_mode:"managed"});
  const dismissal=await page.request.get(await browserAPI(page,`/members/${created.member_id}/dismissal`));expect(dismissal.status()).toBe(200);expect(await dismissal.json()).toMatchObject({kind:"remove",command_id:removeCommand.command_id});
});
test("real managed Add existing follows the exact terminal command",async({page},info)=>{
  await load(page);const created=await add(page,"add_existing","Real adopted");
  const row=page.locator("#roster-panel .person").filter({hasText:"Real adopted"});await expect(row).toBeVisible();

});

// Extracted unchanged Compact assertions from the keep/archive/delete walks.
// restores this entry on the Codex capability report.
for(const option of ["keep"] as const) test(`integration: managed ${option} Compact context follows only host report`,async({page})=>{
  await load(page);const name=`Real ${option}`;const created=await add(page,"create",name,"codex-app-server");
  const row=page.locator("#roster-panel .person").filter({has:page.locator(".person-name",{hasText:name})});
  const fact=(card: ReturnType<Page["locator"]>,label:string)=>card.locator(".fact").filter({has:page.locator("dt",{hasText:new RegExp(`^${label}$`)})});
  let card=await openMemberCard(page,row);await expect(fact(card,"Context")).toContainText("40%");await closeMemberCard(page);
  await row.getByRole("button",{name:`Actions for ${name}`,exact:true}).click();
  await page.getByRole("menuitem",{name:"Compact",exact:true}).click();
  const compact=page.getByRole("dialog",{name:`Compact ${name}'s conversation?`,exact:true});
  const admitted=page.waitForResponse(r=>r.request().method()==="POST"&&new URL(r.url()).pathname.endsWith(`/workers/${created.member_id}/commands`));
  await compact.getByRole("button",{name:"Compact",exact:true}).click();
  const response=await admitted;expect(response.status()).toBe(201);const command=await response.json();
  await finish(command.command_id);await expect(compact).toHaveCount(0);
  card=await openMemberCard(page,row);await expect(fact(card,"Context")).toContainText("40%");
  await reportWorker(created.member_id,{adapter:"codex-app-server",model:"gpt-5.6",context:{used_tokens:20000,window_tokens:200000}});
  await expect(fact(card,"Context")).toContainText("10%");await closeMemberCard(page);

});
