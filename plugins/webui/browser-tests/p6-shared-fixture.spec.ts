import {expect, test} from "@playwright/test";
import {openPaired} from "./auth-helpers";
import {mock, openP6Add} from "./p6-fixture";
import {personRow} from "./member-card-helpers";

// Exercise shared HTTP fixtures without page.route interception. These checks
// establish fixture usability only; a real server remains the acceptance oracle.
test.beforeEach(async ({request}) => {
  expect((await request.post(`${mock}/test/reset`)).ok()).toBe(true);
  expect((await request.post(`${mock}/test/seed-demo`)).ok()).toBe(true);
});
test.afterEach(async ({request}) => {await request.post(`${mock}/test/reset`);});

test("P6 shared R-46: Create stays pending, follows its exact command and closes on done", async ({page, request}) => {
  const dialog = await openP6Add(page);
  await expect(dialog.getByRole("combobox", {name:"Template", exact:true})).toHaveValue("claude");
  await expect(dialog.getByRole("textbox", {name:"Folder", exact:true})).toHaveValue("/home/foo/Documents/Project/agent-teamup");
  await dialog.getByRole("textbox", {name:"Name", exact:true}).fill("Shared fixture worker");
  await dialog.getByRole("button", {name:"Create", exact:true}).click();
  await expect(dialog).toContainText("Creating Shared fixture worker…");
  const {posts} = await (await request.get(`${mock}/test/worker-posts`)).json();
  expect(posts).toHaveLength(1);
  expect(posts[0]).toMatchObject({kind:"create", args:{template:"claude", model:"claude-opus-5-5", effort:"high", display_name:"Shared fixture worker"}});
  expect((await request.post(`${mock}/test/finish-command`, {data:{command_id:posts[0].command_id, state:"done", result_text:"Created."}})).ok()).toBe(true);
  await expect(dialog).toHaveCount(0);
  await expect(personRow(page, "Shared fixture worker")).toBeVisible();
});

test("P6 shared R-30/R-36: Pause changes mail independently of the confirmed worker state", async ({page, request}) => {
  await openPaired(page);
  await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
  if (page.viewportSize()!.width < 640) await page.getByRole("button", {name:"Members", exact:true}).click();
  const row = personRow(page, "opencode-worker a1b2c3");
  await expect(row.locator(".person-badge")).toHaveText("Working");
  await row.getByRole("button", {name:"Actions for opencode-worker a1b2c3"}).click();
  await page.getByRole("menuitem", {name:"Pause room delivery", exact:true}).click();
  const confirmation = page.getByRole("dialog", {name:"Pause room delivery for opencode-worker a1b2c3?", exact:true});
  await confirmation.getByRole("button", {name:"Pause room delivery", exact:true}).click();
  await expect(row.locator(".person-badge")).toHaveText("Working · mail paused");
  const {posts} = await (await request.get(`${mock}/test/worker-posts`)).json();
  expect(posts).toHaveLength(1); expect(posts[0]).toMatchObject({member_id:"mem_worker1", kind:"pause", args:{}});
  const snapshot = await (await request.get(`${mock}/test/snapshot`)).json();
  expect(snapshot.members.find((member: {id:string}) => member.id === "mem_worker1").worker).toMatchObject({state:"running", sub_state:"busy"});
});

test("P6 shared R-36: host hint greys the report and report hints refresh a member", async ({page, request}) => {
  await openPaired(page);
  await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
  if (page.viewportSize()!.width < 640) await page.getByRole("button", {name:"Members", exact:true}).click();
  const row = personRow(page, "opencode-worker a1b2c3");
  await expect(row.locator(".person-badge")).toHaveText("Working");
  const snapshot = await (await request.get(`${mock}/test/snapshot`)).json();
  const worker = snapshot.members.find((member: {id:string}) => member.id === "mem_worker1").worker;
  expect((await request.post(`${mock}/test/worker`, {data:{member_id:"mem_worker1", worker:{...worker, state:"stopped", sub_state:null}}})).ok()).toBe(true);
  await expect(row.locator(".person-badge")).toHaveText("Stopped");
  expect((await request.post(`${mock}/test/hosts`, {data:{hosts:[]}})).ok()).toBe(true);
  await expect(row.getByText("Host offline", {exact:true})).toBeVisible();
  await expect(row.locator("[data-historical]")).toContainText("Stopped");
});

test("P6-2a shared fixture: change_autocompact validates the offer and stores only successful changes",async({page,request})=>{
 const activation=page.waitForResponse(r=>new URL(r.url()).pathname.endsWith("/browser-session:activate")&&r.request().method()==="POST");
 await openPaired(page);const {csrf_token}=await(await activation).json();
 const snapshot=await(await request.get(`${mock}/test/snapshot`)).json();
 const old=snapshot.members.find((m:{id:string})=>m.id==="mem_worker1").worker;
 await request.post(`${mock}/test/worker`,{data:{member_id:"mem_worker1",worker:{...old,adapter:"codex-app-server",state:"running",sub_state:"idle",autocompact:"auto"}}});
 const current=async()=>((await(await request.get(`${mock}/test/snapshot`)).json()).members.find((m:{id:string})=>m.id==="mem_worker1").worker);
 let count=0;
 const command=async(autocompact:unknown)=>{
  const response=await request.post(`${mock}/test/room/api/v1/workers/mem_worker1/commands`,{headers:{Origin:mock,"x-teamup-csrf":csrf_token},data:{kind:"change_autocompact",args:{autocompact},idempotency_key:`fixture-limit-${++count}`}});
  expect(response.status()).toBe(201);return response.json();
 };
 for(const value of [100000,1000000,"auto"]) {
  const before=await current(),admitted=await command(value);expect(admitted.state).toBe("pending");expect(await current()).toEqual(before);
  expect((await request.post(`${mock}/test/finish-command`,{data:{command_id:admitted.command_id,state:"done"}})).ok()).toBe(true);
  expect(await current()).toEqual({...before,autocompact:value});
 }
 for(const value of [0,-1,1.5,"200000",99999,1000001]) {
  const before=await current(),refused=await command(value);expect(refused.state).toBe("refused");
  expect(refused.result_text).toBe(typeof value==="number"&&value>1&&Number.isInteger(value)?"The auto-compact limit for Codex must be between 100000 and 1000000 tokens.":"autocompact must be auto or a positive integer");
  expect(await current()).toEqual(before);
 }
 const {hosts}=await(await request.get(`${mock}/test/room/api/v1/hosts`)).json();delete hosts[0].report.adapters.find((a:{adapter:string})=>a.adapter==="codex-app-server").autocompact;
 await request.post(`${mock}/test/hosts`,{data:{hosts}});
 expect(await command(200000)).toMatchObject({state:"refused",result_text:"Codex doesn't let Teamup set when it compacts."});
 expect(await command("auto")).toMatchObject({state:"pending"});
});
