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
