import {seedDemoWorker} from "./worker-preconditions";
// Alice 3fffafb, R-46 (msg_20mgwacebxjmbq12th04r6mktc): Name/Description alert rows
// stay mounted when empty. Error oracles target nonempty alerts and retain strict uniqueness.
import {openPaired, expectPageConnected} from "./auth-helpers";
import AxeBuilder from "@axe-core/playwright";
import {expect, test, type Locator, type Page} from "@playwright/test";

// The restructure the owner approved (2026-10-13): no Room admin or
// Runtime / Workers drawers. Channel settings live in Channel details;
// person settings and worker controls in each person's menu; Add agent in
// the People header; plugins in Settings, with internals under Diagnostics.
const mock = `http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}`;

async function loadDemo(page: Page) {
  await openPaired(page);
  await expectPageConnected(page);
  if (page.viewportSize()!.width < 600) await page.getByRole("button", {name: "Members", exact: true}).click();
}
const person = (page: Page, name: string) => page.locator("#roster-panel .person").filter({hasText: name});
async function openMenu(page: Page, name: string) {
  await person(page, name).getByRole("button", {name: `Actions for ${name}`}).click();
  return page.getByRole("menu");
}
const commands = async (request: import("@playwright/test").APIRequestContext) =>
  (await (await request.get(`${mock}/test/worker-posts`)).json()).posts as Array<{member_id:string; command_id:string; kind:string; args:Record<string,unknown>}>;

const select=(dialog:Locator,name:string)=>dialog.getByRole("combobox",{name,exact:true});
const field=(dialog:Locator,name:string)=>dialog.getByRole("textbox",{name,exact:true});
async function add(page:Page, mode: "create"|"add_existing" = "create"){await loadDemo(page);await page.getByRole("button",{name:"Add agent",exact:true}).click();await page.getByRole("menuitem", {name:mode === "create" ? "Create agent" : "Add existing conversation", exact:true}).click();const dialog=page.getByRole("dialog",{name:mode === "create" ? "Create agent" : "Add existing conversation",exact:true});return dialog;}
async function create(dialog:Locator){await dialog.getByRole("button",{name:"Create",exact:true}).click();}

test.beforeEach(async ({request}) => {
  await request.post(`${mock}/test/reset`);
  await request.post(`${mock}/test/seed-demo`);
  const {hosts}=await(await request.get(`${mock}/test/room/api/v1/hosts`)).json();
  hosts[0].report.adapters.push({adapter:"copilot-acp",available:true,default_model:"gpt-5.6",default_effort:null,models:[{model:"gpt-5.6",efforts:[]}],remove_options:["keep"],candidates:[{conversation:"1ab90560-6fa2-4d64-a7d8-ef307056ad7a",title:"Call the status tool from the teamup MCP",folder:"/project/copilot"}]});
  await request.post(`${mock}/test/hosts`,{data:{hosts}});
  await request.post(`${mock}/test/templates`,{data:{claude:{adapter:"claude-stream-json",model:"claude-opus-5-5",reasoning_effort:"high"},codex:{adapter:"codex-app-server",model:"gpt-5.6",reasoning_effort:"medium"},opencode:{adapter:"opencode-service",model:"opencode/big-pickle"},copilot:{adapter:"copilot-acp",model:"gpt-5.6"}}});
});
test.afterAll(async ({request}) => { await request.post(`${mock}/test/reset`); });

test("P6 R-35: Settings keeps plugin words plain and removes worker diagnostics",async({page,request})=>{
await loadDemo(page);
 await expect(page.getByRole("button",{name:"Room admin"})).toHaveCount(0);await expect(page.getByRole("button",{name:"Runtime / Workers"})).toHaveCount(0);
 if(page.viewportSize()!.width<600)await page.keyboard.press("Escape");
 await page.getByRole("button",{name:"Settings"}).click();const settings=page.getByRole("dialog",{name:"Settings"});await settings.getByRole("tab",{name:"Plugins",exact:true}).click();
 await expect(settings.locator(".plugin-row").filter({hasText:"Managed agents"})).toContainText("On");
 await expect(settings.locator(".plugin-row").filter({hasText:"Discord bridge"}).getByRole("button",{name:"Turn on"})).toBeVisible();
 for(const word of ["binding","revision","controller","adapter","Owner service"])await expect(settings.getByRole("tabpanel")).not.toContainText(new RegExp(word,"i"));
 await expect(settings.locator(".worker-card")).toHaveCount(0);await settings.getByRole("tab",{name:"Diagnostics",exact:true}).click();await expect(settings.locator(".worker-card")).toHaveCount(0);
});

test("P6 R-46: Create uses a template and a model",async({page,request})=>{
const dialog=await add(page);await expect(select(dialog,"Template").locator('option[value="claude"]')).toHaveCount(1);await select(dialog,"Template").selectOption("claude");await field(dialog,"Name").fill("Create probe");await create(dialog);await expect(dialog).toContainText("Creating Create probe…");expect((await commands(request))[0].args).toMatchObject({template:"claude",model:"claude-opus-5-5"});
});

test("P6 R-46a: Add waits for the in-flight capabilities read without a false error",async({page,request})=>{
let release!:()=>void;const held=new Promise<void>(resolve=>{release=resolve;});await page.route(url=>url.pathname.endsWith("/api/v1/hosts"),async route=>{await held;await route.continue();});
 try{const dialog=await add(page);await expect(select(dialog,"Template").locator("option")).toHaveText(["Loading…"]);await expect(dialog.getByRole("alert").filter({hasText:/\S/})).toHaveCount(0);release();await expect(select(dialog,"Template").locator('option[value="claude"]')).toHaveCount(1);await expect(dialog.getByRole("alert").filter({hasText:/\S/})).toHaveCount(0);}finally{release();}
});

test("P6 R-46: plain app names and long model options fit both modes",async({page,request})=>{
const essay="the native default model is not observable; select a model from the catalog";
 const {hosts}=await(await request.get(`${mock}/test/room/api/v1/hosts`)).json();hosts[0].report.adapters[0].models=[{model:"gpt-5.6-a-model-name-long-enough-to-matter-at-phone-width",efforts:[]}];await request.post(`${mock}/test/hosts`,{data:{hosts}});
 const dialog=await add(page);await select(dialog,"Template").selectOption("claude");await expect(dialog.getByText("App: Claude Code",{exact:true})).toHaveText("App: Claude Code");
 await expect(dialog).not.toContainText(essay);await expect(dialog).not.toContainText(/preset|more options/i);
 expect(await dialog.evaluate(e=>e.scrollWidth-e.clientWidth)).toBeLessThanOrEqual(0);expect((await dialog.boundingBox())!.width).toBeLessThanOrEqual(page.viewportSize()!.width);await dialog.getByRole("button",{name:"Cancel",exact:true}).click();const existing=await add(page,"add_existing");expect(await existing.evaluate(e=>e.scrollWidth-e.clientWidth)).toBeLessThanOrEqual(0);expect((await existing.boundingBox())!.width).toBeLessThanOrEqual(page.viewportSize()!.width);
});

test("P6 R-46: Add existing keeps its own model without model or effort choices",async({page,request})=>{
const dialog=await add(page, "add_existing");await select(dialog,"Template").selectOption("claude");
 for(const role of ["combobox","listbox","textbox"] as const)await expect(dialog.getByRole(role,{name:"Model",exact:true})).toHaveCount(0);await expect(dialog.getByRole("searchbox",{name:"Search models"})).toHaveCount(0);await expect(select(dialog,"Effort")).toHaveCount(0);
});

test("P6 R-46: Create admits details atomically and closing loses nothing",async({page,request})=>{
const dialog=await add(page),empty=(await dialog.boundingBox())!.width;await select(dialog,"Template").selectOption("claude");expect(Math.abs((await dialog.boundingBox())!.width-empty)).toBeLessThanOrEqual(1);
 await field(dialog,"Name").fill("UI checker");await field(dialog,"Description").fill("Reviews landed UI commits");await create(dialog);await dialog.getByRole("button",{name:"Cancel",exact:true}).click();await expect(dialog).toHaveCount(0);
 expect((await commands(request))[0].args).toEqual({autocompact:"auto",host:"svc_00000000000000000000000001",template:"claude",model:"claude-opus-5-5",effort:"high",folder:"/home/foo/Documents/Project/agent-teamup",display_name:"UI checker",description:"Reviews landed UI commits"});expect(await(await request.get(`${mock}/test/last-member-mutation`)).json()).toBeNull();
});

test("P6 R-46: blank Name disables Create and an empty Description is sent explicitly",async({page,request})=>{
const dialog=await add(page);await select(dialog,"Template").selectOption("claude");await field(dialog,"Name").fill("   ");await expect(dialog.getByRole("button",{name:"Create",exact:true})).toBeDisabled();expect(await commands(request)).toEqual([]);await field(dialog,"Name").fill("Required name");await create(dialog);expect((await commands(request))[0].args).toMatchObject({display_name:"Required name",description:""});
});

// D-R8 at dev-notes c6cd7f8; Alice msg_20mgwacebxjmbq12th04r6mktc.
test("P6 D-R8/R-46: details enforce character and description bounds and stay editable",async({page,request})=>{
const dialog=await add(page);await select(dialog,"Template").selectOption("claude");const name=field(dialog,"Name"),start=dialog.getByRole("button",{name:"Create",exact:true});const reason=dialog.locator(".disabled-reason",{has:page.getByRole("button",{name:"Create",exact:true})});
 await name.fill("é".repeat(65));await expect(start).toBeDisabled();await expect(reason).toHaveAttribute("title","Names must be 1–64 characters with no control characters.");expect(await commands(request)).toEqual([]);await expect(name).toBeEditable();await name.fill("é".repeat(64));const description=field(dialog,"Description");await description.fill("x".repeat(4097));await expect(description).toHaveAttribute("aria-invalid","true");await expect(reason).toHaveAttribute("title","Descriptions can be at most 4096 characters.");await description.fill("x".repeat(4096));await create(dialog);expect((await commands(request))[0].args).toMatchObject({template:"claude",display_name:"é".repeat(64),description:"x".repeat(4096)});
});

test("P6 R-46: Add existing admits details with the conversation",async({page,request})=>{
const dialog=await add(page, "add_existing");await select(dialog,"Template").selectOption("codex");await select(dialog,"Conversation").selectOption("codex-existing-1");await field(dialog,"Name").fill("Old review thread");await dialog.getByRole("button",{name:"Add",exact:true}).click();await expect.poll(async()=>(await commands(request)).length).toBe(1);expect((await commands(request))[0].args).toEqual({autocompact:"auto",host:"svc_00000000000000000000000001",template:"codex",adapter:"codex-app-server",conversation:"codex-existing-1",display_name:"Old review thread",description:""});
});

test("P6 R-46: Add lists reported candidate titles and folders with explicit selection",async({page,request})=>{
const dialog=await add(page, "add_existing");await select(dialog,"Template").selectOption("codex");const list=select(dialog,"Conversation");await expect(list.locator('option:not([value=""])')).toHaveCount(1);await expect(dialog.getByRole("textbox",{name:/Conversation ID/})).toHaveCount(0);await expect(list.locator('option[value="codex-existing-1"]')).toHaveText("Fix the flaky attachment test · /project/attachments");await field(dialog,"Name").fill("Chosen candidate");const adopt=dialog.getByRole("button",{name:"Add",exact:true});await expect(adopt).toBeDisabled();await list.selectOption("codex-existing-1");await expect(list).toHaveValue("codex-existing-1");await expect(adopt).toBeEnabled();expect(await dialog.evaluate(e=>e.scrollWidth-e.clientWidth)).toBeLessThanOrEqual(0);
});

;

test("P6 R-46a: empty conversations and failed capability read recover without closing",async({page,request})=>{
const {hosts}=await(await request.get(`${mock}/test/room/api/v1/hosts`)).json();hosts[0].report.adapters.find((a:{adapter:string})=>a.adapter==="opencode-service").candidates=[];await request.post(`${mock}/test/hosts`,{data:{hosts}});
 const dialog=await add(page, "add_existing");await select(dialog,"Template").selectOption("opencode");await expect(select(dialog,"Conversation").locator("option")).toHaveText(["No conversations to add"]);await expect(select(dialog,"Conversation")).toBeDisabled();
 // Host/config failure and recovery with the same form/draft is fully exercised by p6-dialog-states (both modes).
 expect(await commands(request)).toEqual([]);
});

test("P6 R-46: switching templates cannot retain the previous app candidate",async({page,request})=>{
const dialog=await add(page, "add_existing");await select(dialog,"Template").selectOption("codex");await select(dialog,"Conversation").selectOption("codex-existing-1");await select(dialog,"Template").selectOption("copilot");await expect(select(dialog,"Conversation")).toHaveValue("");await expect(select(dialog,"Conversation").locator('option[value="codex-existing-1"]')).toHaveCount(0);await expect(select(dialog,"Conversation").locator('option[value="1ab90560-6fa2-4d64-a7d8-ef307056ad7a"]')).toHaveCount(1);expect(await commands(request)).toEqual([]);
});

;

;

test("P6 R-46a: arriving candidates move neither Name nor Add nor dialog top",async({page,request})=>{
let release!:()=>void;const held=new Promise<void>(resolve=>{release=resolve;});await page.route(url=>url.pathname.endsWith("/api/v1/hosts"),async route=>{await held;await route.continue();});try{const dialog=await add(page, "add_existing");await expect(select(dialog,"Conversation").locator("option")).toHaveText(["Loading…"]);const where=async()=>({name:(await field(dialog,"Name").boundingBox())!.y,adopt:(await dialog.getByRole("button",{name:"Add",exact:true}).boundingBox())!.y,top:(await dialog.boundingBox())!.y});const before=await where();release();await expect(select(dialog,"Template")).toHaveValue("claude");await expect(select(dialog,"Conversation").locator('option:not([value=""])')).toHaveCount(1);const after=await where();for(const key of ["name","adopt","top"] as const)expect(Math.abs(after[key]-before[key])).toBeLessThanOrEqual(1);}finally{release();}
});

test("P6 R-46a: Conversation remains accessible while loading, empty and failed",async({page,request})=>{
let release!:()=>void;const held=new Promise<void>(resolve=>{release=resolve;});let fail=false;
 const {hosts}=await(await request.get(`${mock}/test/room/api/v1/hosts`)).json();hosts[0].report.adapters[0].candidates=[];await request.post(`${mock}/test/hosts`,{data:{hosts}});
 await page.route(url=>url.pathname.endsWith("/api/v1/hosts"),async route=>{await held;if(fail)return route.abort("failed");await route.continue();});
 try{let dialog=await add(page, "add_existing");await expect(select(dialog,"Conversation").locator("option")).toHaveText(["Loading…"]);const before=(await field(dialog,"Name").boundingBox())!.y;release();await expect(select(dialog,"Conversation").locator("option")).toHaveText(["No conversations to add"]);expect(Math.abs((await field(dialog,"Name").boundingBox())!.y-before)).toBeLessThanOrEqual(1);expect((await new AxeBuilder({page}).include('dialog[open]').analyze()).violations).toEqual([]);await dialog.getByRole("button",{name:"Cancel",exact:true}).click();fail=true;dialog=await add(page, "add_existing");await expect(dialog.getByRole("status")).toHaveText("Couldn't load the agent choices. Trying again…");expect((await new AxeBuilder({page}).include('dialog[open]').analyze()).violations).toEqual([]);}finally{release();}
});

;

for (const size of [{width: 390, height: 844}, {width: 320, height: 568}]) {
  test(`P6 R-46a: failed choices stay on one line at ${size.width}px`,async({page,request})=>{
test.skip(test.info().project.name!=="phone","phone widths");await page.setViewportSize(size);await page.route(url=>url.pathname.endsWith("/api/v1/hosts"),route=>route.abort("failed"));const dialog=await add(page);const status=dialog.getByRole("status");await expect(status).toHaveText("Couldn't load the agent choices. Trying again…");const height=(await status.boundingBox())!.height,line=await status.evaluate(e=>parseFloat(getComputedStyle(e).lineHeight));expect(height).toBeLessThanOrEqual(line+2);
});
}

;

test("P6 R-46: Add offers only templates for adapters reported by the host",async({page,request})=>{
const {hosts}=await(await request.get(`${mock}/test/room/api/v1/hosts`)).json();hosts[0].report.adapters=hosts[0].report.adapters.filter((a:{adapter:string})=>a.adapter==="claude-stream-json");await request.post(`${mock}/test/hosts`,{data:{hosts}});const dialog=await add(page, "add_existing");await expect(select(dialog,"Template").locator("option")).toHaveText(["claude"]);await expect(dialog.getByText("App: Claude Code",{exact:true})).toBeVisible();
});

test("P6 R-46: Add lists Copilot report candidates and admits the exact conversation",async({page,request})=>{
const dialog=await add(page, "add_existing");await select(dialog,"Template").selectOption("copilot");await expect(select(dialog,"Conversation").locator('option[value="1ab90560-6fa2-4d64-a7d8-ef307056ad7a"]')).toContainText("Call the status tool from the teamup MCP");await select(dialog,"Conversation").selectOption("1ab90560-6fa2-4d64-a7d8-ef307056ad7a");await field(dialog,"Name").fill("Copilot candidate");await dialog.getByRole("button",{name:"Add",exact:true}).click();await expect.poll(async()=>(await commands(request)).length).toBe(1);expect((await commands(request))[0].args).toMatchObject({template:"copilot",adapter:"copilot-acp",conversation:"1ab90560-6fa2-4d64-a7d8-ef307056ad7a"});
});

test("P6 R-46a: a refused choices read retries after 5 seconds with its form intact",async({page,request})=>{
// R-46a dialog reads only; startup config consumers complete before injection.
// Dave msg_fe9rzqtqdfjzdax6p02bhamaj8; original four-read failure retained.
// Alice confirms this precondition in msg_pbpqe5nqstht0apy9pj4cpyebw.
await loadDemo(page);
await page.getByRole("button",{name:"Add agent",exact:true}).click();
await expect(page.getByRole("menu")).toBeVisible();
let reads=0,refuse=true;
await page.route(url=>url.pathname.endsWith("/api/v1/config"),route=>{reads++;return refuse?route.fulfill({status:403,json:{error:{code:"forbidden",message:"refused for the test"}}}):route.continue();});
await page.getByRole("menuitem",{name:"Create agent",exact:true}).click();
const dialog=page.getByRole("dialog",{name:"Create agent",exact:true});
await expect(dialog.getByRole("status")).toHaveText("Couldn't load the agent choices. Trying again…");
expect(reads).toBe(1);
await page.waitForTimeout(800);expect(reads).toBe(1);
refuse=false;await expect(select(dialog,"Template")).toHaveValue("claude",{timeout:7000});expect(reads).toBe(2);
});

test("P6 R-11/R-46: a lost Create response keeps its error on screen",async({page,request})=>{
await page.route(url=>url.pathname.endsWith("/api/v1/workers"),async route=>{if(route.request().method()!=="POST")return route.continue();await route.fetch();await route.abort("failed");});const dialog=await add(page);await select(dialog,"Template").selectOption("claude");await field(dialog,"Name").fill("Lost Create");await create(dialog);const alert=dialog.getByRole("alert").filter({hasText:/\S/});await expect(alert).toBeVisible();await page.waitForTimeout(800);await expect(alert).toBeVisible();
});

test("an open action menu floats above everything, fully on screen", async ({page}) => {
  // Owner, 2026-10-14: the row was clipped by the members panel's edge.
  await loadDemo(page);
  const row = await openMenu(page, "claude-live 6b4ffc41");
  await expect(row).toBeVisible();
  // It is drawn in its own layer above the page, not inside the clipped members panel.
  expect(await row.evaluate((element) => element.closest(".roster") === null)).toBe(true);
  const box = (await row.boundingBox())!, viewport = page.viewportSize()!;
  expect(box.x).toBeGreaterThanOrEqual(0);
  expect(box.x + box.width).toBeLessThanOrEqual(viewport.width);
  // Nothing covers it: the element at each action's centre is that action.
  for (const button of await row.getByRole("menuitem").all()) {
    const at = (await button.boundingBox())!;
    expect(await page.evaluate(([x, y]) => document.elementFromPoint(x, y)?.closest(".member-menu") !== null, [at.x + at.width / 2, at.y + at.height / 2])).toBe(true);
  }
});

test("a managed worker's actions stay steady while the runtime refreshes", async ({page, request}) => {
  // P7 D-R21: this action requires an idle, capable worker.
  await seedDemoWorker(page, "mem_worker2", "idle");
  // Owner, 2026-10-14: Pause and Change model flickered every 2 s.
  let hostReads = 0;
  await page.route(url=>url.pathname.endsWith("/api/v1/hosts"), async (route) => {
    if (route.request().method() !== "GET") return route.continue();
    hostReads++;
    await new Promise((resolve) => setTimeout(resolve, 400));
    return route.continue();
  });
  await loadDemo(page);
  await expect.poll(() => hostReads).toBeGreaterThanOrEqual(1);
  const row = await openMenu(page, "claude-live 6b4ffc41");
  const beforeRefresh = hostReads;
  const model = page.getByRole("menuitem", {name: "Change model"});
  await expect(model).toHaveAttribute("aria-disabled", "false");
  await row.evaluate((element) => {
    const changes: string[] = [];
    (window as unknown as {menuChanges: string[]}).menuChanges = changes;
    new MutationObserver((records) => { for (const record of records) changes.push(`${(record.target as Element).getAttribute("aria-label")}=${(record.target as Element).getAttribute("aria-disabled")}`); })
      .observe(element, {subtree: true, attributes: true, attributeFilter: ["aria-disabled"]});
  });
  // Exercise the event-driven refresh while the menu observer is active.
  const {hosts} = await (await request.get(`${mock}/test/room/api/v1/hosts`)).json();
  const refresh = await request.post(`${mock}/test/hosts`, {data: {hosts}});
  expect(refresh.ok()).toBe(true);
  await expect.poll(() => hostReads).toBeGreaterThan(beforeRefresh);
  await page.waitForTimeout(5000);
  expect(await page.evaluate(() => (window as unknown as {menuChanges: string[]}).menuChanges)).toEqual([]);
});

test("saving an agent's details shows no warning on the way to closing", async ({page}) => {
  // Owner, 2026-10-14: an orange warning flashed while the dialog closed.
  await loadDemo(page);
  const row = await openMenu(page, "opencode-worker a1b2c3");
  await page.getByRole("menuitem", {name: "Edit details"}).click();
  const dialog = page.getByRole("dialog", {name: "Edit opencode-worker a1b2c3"});
  await dialog.evaluate((element) => {
    const seen: string[] = [];
    (window as unknown as {warnings: string[]}).warnings = seen;
    new MutationObserver(() => { for (const notice of element.querySelectorAll(".notice.warning")) seen.push(notice.textContent ?? ""); })
      .observe(element, {subtree: true, childList: true});
  });
  await dialog.getByRole("textbox", {name: "Name"}).fill("Store refactor");
  await dialog.getByRole("radio").nth(2).check();
  await dialog.getByRole("button", {name: "Save"}).click();
  await expect(dialog).toHaveCount(0);
  await expect(page.locator("#roster-panel .person").filter({hasText: "Store refactor"})).toHaveCount(1);
  expect(await page.evaluate(() => (window as unknown as {warnings: string[]}).warnings)).toEqual([]);
});

;

test("P6 R-30: mail controls stay available while a host read is held",async({page,request})=>{
  await seedDemoWorker(page, "mem_worker2", "paused");
let release!:()=>void;const held=new Promise<void>(resolve=>{release=resolve;});await page.route(url=>url.pathname.endsWith("/api/v1/hosts"),async route=>{await held;await route.continue();});try{await loadDemo(page);await openMenu(page,"claude-live 6b4ffc41");const resume=page.getByRole("menuitem",{name:"Resume room delivery",exact:true});await expect(resume).toHaveAttribute("aria-disabled","false");await resume.click();await page.getByRole("dialog",{name:"Resume room delivery for claude-live 6b4ffc41?"}).getByRole("button",{name:"Resume room delivery",exact:true}).click();expect((await commands(request))[0]).toMatchObject({member_id:"mem_worker2",kind:"resume",args:{}});}finally{release();}
});

test("P6 R-30/R-36: host loss keeps mail controls available",async({page,request})=>{
  await seedDemoWorker(page, "mem_worker2", "paused");
await loadDemo(page);await openMenu(page,"claude-live 6b4ffc41");await expect(page.getByRole("menuitem",{name:"Resume room delivery",exact:true})).toHaveAttribute("aria-disabled","false");await request.post(`${mock}/test/hosts`,{data:{hosts:[]}});await expect(page.getByRole("menuitem",{name:"Start",exact:true})).toHaveCount(0);await expect(page.getByRole("menuitem",{name:"Resume room delivery",exact:true})).toHaveAttribute("aria-disabled","false");await expect(page.getByRole("menuitem",{name:"Remove from room",exact:true})).toBeVisible();
});

test("P6 R-30: a BYOC agent gets its mail menu without binding inspection", async ({page}) => {
  await loadDemo(page);
  const menu = await openMenu(page, "Codex 01a0b89d");
  // Verified unbound once the manager's worker list is complete.
  await expect(page.getByRole("menuitem", {name: "Pause room delivery"})).toHaveAttribute("aria-disabled", "false");
  await expect(page.getByRole("menuitem", {name: "Resume"})).toHaveCount(0);
});

test("a byoc agent gets its delivery menu when no session manager is enabled", async ({page}) => {
  let intercepted = 0;
  await page.route(url => url.pathname.endsWith("/api/v1/plugins"), async (route) => {
    intercepted++;
    const response = await route.fetch();
    const body = await response.json() as {plugins: Array<{plugin_id: string; enabled: boolean}>};
    return route.fulfill({response, json: {...body, plugins: body.plugins.map((plugin) => plugin.plugin_id === "teamup.session-manager" ? {...plugin, enabled: false} : plugin)}});
  });
  await loadDemo(page);
  const menu = await openMenu(page, "Codex 01a0b89d");
  await expect.poll(() => intercepted).toBeGreaterThan(0);
  await expect(page.getByRole("menuitem", {name: "Pause room delivery"})).toHaveAttribute("aria-disabled", "false");
});

test("P6 R-30: a mail-paused managed worker resumes with its exact member ID",async({page,request})=>{
  await seedDemoWorker(page, "mem_worker2", "paused");
await loadDemo(page);await openMenu(page,"claude-live 6b4ffc41");const resume=page.getByRole("menuitem",{name:"Resume room delivery",exact:true});await expect(resume).toHaveAttribute("aria-disabled","false");await resume.click();await page.getByRole("dialog",{name:"Resume room delivery for claude-live 6b4ffc41?"}).getByRole("button",{name:"Resume room delivery",exact:true}).click();await expect.poll(async()=>(await commands(request)).length).toBe(1);expect((await commands(request))[0]).toMatchObject({member_id:"mem_worker2",kind:"resume",args:{}});
});

test("P6 R-30: OpenCode mail Pause needs no app support or inspection",async({page,request})=>{
await loadDemo(page);await openMenu(page,"opencode-worker a1b2c3");const pause=page.getByRole("menuitem",{name:"Pause room delivery",exact:true});await expect(pause).toHaveAttribute("aria-disabled","false");expect(await commands(request)).toEqual([]);await pause.click();const dialog=page.getByRole("dialog",{name:"Pause room delivery for opencode-worker a1b2c3?"});await expect(dialog).toContainText("Work it is already doing is not stopped");await dialog.getByRole("button",{name:"Pause room delivery",exact:true}).click();expect((await commands(request))[0]).toMatchObject({member_id:"mem_worker1",kind:"pause",args:{}});
});

test("P6 R-27/R-46: Change model uses reported choices and closes on exact done",async({page,request})=>{
  await seedDemoWorker(page, "mem_worker1", "idle");
await loadDemo(page);await openMenu(page,"opencode-worker a1b2c3");await page.getByRole("menuitem",{name:"Change model"}).click();const dialog=page.getByRole("dialog",{name:"Change opencode-worker a1b2c3's model"});await page.waitForTimeout(500);await expect(dialog).toBeVisible();const model=select(dialog,"Model");await expect(model.locator('option[value="opencode/big-pickle"]')).toHaveText("opencode/big-pickle");await model.selectOption("opencode/big-pickle");await expect(model).toHaveValue("opencode/big-pickle");await expect(select(dialog,"Effort")).toHaveCount(0);await dialog.getByRole("button",{name:"Change model",exact:true}).click();await expect(dialog).toContainText("Changing model…");const [command]=await commands(request);expect(command).toMatchObject({member_id:"mem_worker1",kind:"change_model",args:{model:"opencode/big-pickle",effort:null}});await request.post(`${mock}/test/finish-command`,{data:{command_id:command.command_id,state:"done"}});await expect(dialog).toHaveCount(0);
});

test("P6 R-30: Pause confirmation submits after its menu closes",async({page,request})=>{
  await seedDemoWorker(page, "mem_worker2", "paused");
await loadDemo(page);await openMenu(page,"claude-live 6b4ffc41");await page.getByRole("menuitem",{name:"Resume room delivery",exact:true}).click();await page.getByRole("dialog",{name:"Resume room delivery for claude-live 6b4ffc41?"}).getByRole("button",{name:"Resume room delivery",exact:true}).click();await expect.poll(async()=>(await commands(request)).some(c=>c.kind==="resume")).toBe(true);await openMenu(page,"claude-live 6b4ffc41");const pause=page.getByRole("menuitem",{name:"Pause room delivery",exact:true});await expect(pause).toHaveAttribute("aria-disabled","false");await pause.click();const confirm=page.getByRole("dialog",{name:"Pause room delivery for claude-live 6b4ffc41?"});await page.waitForTimeout(300);await expect(page.getByRole("menu")).toHaveCount(0);await confirm.getByRole("button",{name:"Pause room delivery",exact:true}).click();await expect.poll(async()=>(await commands(request)).some(c=>c.kind==="pause")).toBe(true);expect((await commands(request)).find(c=>c.kind==="pause")).toMatchObject({member_id:"mem_worker2",args:{}});
});

test("Edit details renames a member through a dialog", async ({page, request}) => {
  await loadDemo(page);
  const menu = await openMenu(page, "Codex 01a0b89d");
  await page.getByRole("menuitem", {name: "Edit details"}).click();
  const dialog = page.getByRole("dialog", {name: "Edit Codex 01a0b89d"});
  await dialog.getByRole("textbox", {name: "Name"}).fill("Codex reviewer");
  await dialog.getByRole("button", {name: "Save"}).click();
  await expect(dialog).toHaveCount(0);
  await expect(person(page, "Codex reviewer")).toHaveCount(1);
  expect(await (await request.get(`${mock}/test/last-member-mutation`)).json()).toMatchObject({method: "PATCH", body: {display_name: "Codex reviewer", expected_revision: 1}});
});

test("Remove from room explains, confirms with Cancel focused, and removes", async ({page, request}) => {
  await loadDemo(page);
  const menu = await openMenu(page, "Reviewer");
  await page.getByRole("menuitem", {name: "Remove from room"}).click();
  const dialog = page.getByRole("dialog", {name: "Remove Reviewer from the room?"});
  await expect(dialog).toContainText("leaves the room for good");
  await expect(dialog.getByRole("button", {name: "Cancel"})).toBeFocused();
  await dialog.getByRole("button", {name: "Remove from room"}).click();
  await expect.poll(async () => (await (await request.get(`${mock}/test/last-member-mutation`)).json())?.path).toBe("/api/v1/members/human_peer:dismiss");
});

test("the owner makes an agent a coordinator from its menu", async ({page, request}) => {
  await loadDemo(page);
  const menu = await openMenu(page, "Codex 01a0b89d");
  await page.getByRole("menuitem", {name: "Make a coordinator"}).click();
  await page.getByRole("dialog", {name: "Make Codex 01a0b89d a coordinator?"}).getByRole("button", {name: "Make coordinator"}).click();
  await expect.poll(async () => (await (await request.get(`${mock}/test/last-member-mutation`)).json())?.body?.profile).toBe("coordinator");
});

for (const colorScheme of ["light", "dark"] as const) {
  test(`Settings, Add agent and a managed menu have no axe violations in the ${colorScheme} theme`, async ({page}) => {
    await page.emulateMedia({colorScheme});
    await loadDemo(page);
    await openMenu(page, "opencode-worker a1b2c3");
    const tags = ["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa"];
    expect((await new AxeBuilder({page}).withTags(tags).analyze()).violations).toEqual([]);
    // An open menu is modal (Base UI's default): Escape closes it, and only then is the page behind it reachable.
    await page.keyboard.press("Escape");
    await expect(page.getByRole("menu")).toHaveCount(0);
    await page.getByRole("button", {name: "Add agent"}).click();await page.getByRole("menuitem", {name:"Create agent", exact:true}).click();
    await expect(page.getByRole("dialog", {name: "Create agent"})).toBeVisible();
    expect((await new AxeBuilder({page}).withTags(tags).analyze()).violations).toEqual([]);
  });
}

// Owner, 2026-10-14: "I tried to add opencode but model list is empty. The
// start button should be disabled if the config is incomplete, or red
// highlight the problems in the config."
test("P6 R-46: an adapter with no models cannot Create but can Add existing",async({page,request})=>{
const {hosts}=await(await request.get(`${mock}/test/room/api/v1/hosts`)).json();Object.assign(hosts[0].report.adapters.find((a:{adapter:string})=>a.adapter==="opencode-service"),{models:[],candidates:[{conversation:"no-model-adopt",title:"Conversation with no model choice",folder:"/project"}]});await request.post(`${mock}/test/hosts`,{data:{hosts}});const dialog=await add(page);await select(dialog,"Template").selectOption("opencode");await field(dialog,"Name").fill("No models");await expect(dialog.getByRole("button",{name:"Create",exact:true})).toBeDisabled();await expect(select(dialog,"Model").locator('option:not([value=""])')).toHaveCount(0);await dialog.getByRole("button",{name:"Cancel",exact:true}).click();const existing=await add(page,"add_existing");await select(existing,"Template").selectOption("opencode");await expect(select(existing,"Conversation")).toBeEnabled();expect(await commands(request)).toEqual([]);
});

test("P6 R-46: Create waits for a complete valid form and preserves error styling",async({page,request})=>{
const dialog=await add(page);const start=dialog.getByRole("button",{name:"Create",exact:true});await expect(start).toBeDisabled();await select(dialog,"Template").selectOption("claude");const name=field(dialog,"Name");await name.fill("n".repeat(65));await expect(name).toHaveAttribute("aria-invalid","true");await expect(name).toHaveAttribute("title","Names must be 1–64 characters with no control characters.");await expect(name).toBeFocused();const colours=await name.evaluate(e=>{const style=getComputedStyle(e);return{outline:style.outlineColor,border:style.borderTopColor};});expect(colours.outline).toBe(colours.border);await expect(start).toBeDisabled();await expect(dialog.locator(".disabled-reason",{has:page.getByRole("button",{name:"Create",exact:true})})).toHaveAttribute("title","Names must be 1–64 characters with no control characters.");const box=await dialog.boundingBox();await name.fill("Reviewer");await expect(name).not.toHaveAttribute("aria-invalid","true");await expect(start).toBeEnabled();expect(Math.abs((await dialog.boundingBox())!.height-box!.height)).toBeLessThanOrEqual(1);await dialog.getByRole("button",{name:"Cancel",exact:true}).click();const existing=await add(page, "add_existing");await select(existing,"Template").selectOption("codex");await expect(existing.getByRole("button",{name:"Add",exact:true})).toBeDisabled();
});
