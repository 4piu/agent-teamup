import {expect, test} from "./csp-test";
import {mock, workerFixture, openAddWorker, fixtureWorker} from "./worker-fixture";
import {personRow} from "./member-card-helpers";
import {openPaired} from "./auth-helpers";

test.afterEach(async ({request}) => {await request.post(`${mock}/test/reset`);});

// page boundary. Actual Codex/host route integration is the Go/native
// companion. This caller test uses explicit host.updated, not a timer or reload.
test("asks once per opening and refreshes choices in the open dialog", async ({page}) => {
  const f=await workerFixture(page), refreshes:string[]=[];
  await page.route(url=>/\/hosts\/[^/]+\/candidates:refresh$/.test(url.pathname),async route=>{
    refreshes.push(route.request().url());expect(route.request().postData()).toBeNull();
    await route.fulfill({status:204});
  });
  const dialog=await openAddWorker(page,"add_existing"), choices=dialog.getByRole("combobox",{name:"Conversation",exact:true});
  await expect(choices.locator('option[value="existing-1"]')).toHaveCount(1);
  await expect.poll(()=>refreshes.length).toBe(1);
  await choices.selectOption("existing-1");
  f.hosts[0].report.adapters[0].candidates.push({conversation:"new-after-opening",title:"Fresh work",folder:"/project/fresh"});
  await page.request.post(`${mock}/test/live-event`,{data:{event_type:"host.updated",resource_type:"host",resource_id:f.hosts[0].host_id}});
  await expect(choices.locator('option[value="new-after-opening"]')).toHaveCount(1,{timeout:20_000});
  await expect(choices).toHaveValue("existing-1");
  f.hosts[0].report.adapters[0].candidates=f.hosts[0].report.adapters[0].candidates.filter(c=>c.conversation!=="existing-1");
  await page.request.post(`${mock}/test/live-event`,{data:{event_type:"host.updated",resource_type:"host",resource_id:f.hosts[0].host_id}});
  await expect(choices).toHaveValue("");
  expect(refreshes).toHaveLength(1);
  await dialog.getByRole("button",{name:"Cancel",exact:true}).click();
  await page.getByRole("button",{name:"Add agent",exact:true}).click();
  await page.getByRole("menuitem",{name:"Add existing conversation",exact:true}).click();
  await expect.poll(()=>refreshes.length).toBe(2);
});

for(const fault of ["refused","timeout"] as const)test(`${fault} refresh preserves a usable last list`,async({page})=>{
  test.setTimeout(45_000);await workerFixture(page);
  await page.route(url=>/\/hosts\/[^/]+\/candidates:refresh$/.test(url.pathname),async route=>{
    if(fault==="refused")return route.fulfill({status:409,json:{error:{code:"host_not_connected",message:"The host Browser test host isn't connected."}}});
    await new Promise(resolve=>setTimeout(resolve,16_000));await route.fulfill({status:204}).catch(()=>{});
  });
  const dialog=await openAddWorker(page,"add_existing");
  await expect(dialog.getByText("The conversation list may be out of date.",{exact:true})).toBeVisible({timeout:16_000});
  const choices=dialog.getByRole("combobox",{name:"Conversation",exact:true});
  await choices.selectOption("existing-1");await expect(choices).toBeEnabled();
  await dialog.getByRole("textbox",{name:"Name",exact:true}).fill("Still usable");
  await expect(dialog.getByRole("button",{name:"Add",exact:true})).toBeEnabled();
});

for(const [adapter,app,options,effect] of [["claude-stream-json","Claude Code",["keep","delete"],"deleted from"],["copilot-acp","Copilot",["keep","delete"],"deleted from"],["opencode-service","OpenCode",["keep","delete"],"deleted from"],["codex-app-server","Codex",["keep","archive","delete"],"archived in"],["claude-stream-json","Claude Code",["keep"],"kept by"]] as const)
 test(`Clear confirmation for ${app}: ${effect}`,async({page})=>{
  const f=await workerFixture(page);f.hosts[0].report.adapters[0].adapter=adapter;
  f.hosts[0].report.adapters[0].remove_options=[...options];
  const s=await(await page.request.get(`${mock}/test/snapshot`)).json();
  for(const list of [s.members,s.live.members]){const m=list.find((m:any)=>m.id==="mem_worker1");m.worker={...fixtureWorker("running","idle"),adapter};m.control_mode="managed";}
  await page.request.post(`${mock}/test/snapshot`,{data:s});await openPaired(page);
  if(page.viewportSize()!.width<640)await page.getByRole("button",{name:"Members",exact:true}).click();
  const name=s.members.find((m:any)=>m.id==="mem_worker1").display_name;
  const row=personRow(page,name);await row.hover();await row.getByRole("button",{name:`Actions for ${name}`,exact:true}).click();
  await page.getByRole("menuitem",{name:"Clear conversation",exact:true}).click();
  await expect(page.getByRole("dialog",{name:`Clear ${name}?`,exact:true}).getByText(`${name} starts a new conversation. The old conversation is ${effect} ${app}.`,{exact:true})).toBeVisible();
});
