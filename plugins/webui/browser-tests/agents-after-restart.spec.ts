import AxeBuilder from "@axe-core/playwright";
import {expect,test,type Page,type Locator} from "@playwright/test";
import {openPaired} from "./auth-helpers";

const mock=`http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}`;
async function settings(page:Page){await openPaired(page);await expect(page.locator(".connection")).toHaveAttribute("data-state","connected");await page.getByRole("button",{name:"Settings",exact:true}).click();return page.getByRole("dialog",{name:"Settings",exact:true});}
test.beforeEach(async({request})=>{await request.post(`${mock}/test/reset`);await request.post(`${mock}/test/seed-demo`);});

const changeLocation="Change it in plugins/teamup.session-manager.json.";
async function reopen(page:Page){await page.getByRole("dialog",{name:"Settings",exact:true}).getByRole("button",{name:"Close",exact:true}).click();await page.getByRole("button",{name:"Settings",exact:true}).click();return page.getByRole("dialog",{name:"Settings",exact:true});}
async function readonlyRestart(panel:Locator,label:string){
 const group=panel.getByRole("group",{name:"After the server restarts"});
 const stopped=label.endsWith(".")?label:`${label}.`;
 await expect(group.getByText(`${stopped} ${changeLocation}`,{exact:false})).toBeVisible();
 await expect(group.getByRole("radio")).toHaveCount(0);
 await expect(group.getByRole("button")).toHaveCount(0);
 await expect(group).not.toContainText("(default)");
 return group;
}

test("the read-only restart line reloads with accessible responsive states",async({page,request},info)=>{
 let panel=await settings(page);
 await readonlyRestart(panel,"Restart agents that were running");
 // A21 removes saving here. External plugin config is read again on reopen.
 await request.post(`${mock}/test/at12`,{data:{setting:{mode:"valid",value:"on"}}});
 panel=await reopen(page);await readonlyRestart(panel,"Restart all unpaused agents");
 for(const theme of ["light","dark"] as const){await page.evaluate(value=>document.documentElement.dataset.theme=value,theme);await page.screenshot({path:info.outputPath(`agents-after-restart-${theme}-${page.viewportSize()!.width}.png`)});}
 expect((await new AxeBuilder({page}).include(".settings-panel").analyze()).violations).toEqual([]);
});

test("external restart config, absent policy and a literal unknown value are explicit",async({page,request})=>{
 await request.post(`${mock}/test/at12`,{data:{setting:{mode:"valid",value:"off"}}});
 let panel=await settings(page);await readonlyRestart(panel,"Keep agents stopped");
 await request.post(`${mock}/test/at12`,{data:{setting:{mode:"absent"}}});
 panel=await reopen(page);await readonlyRestart(panel,"Not set.");
 await expect(panel.getByText(`Not set. ${changeLocation}`,{exact:false})).toBeVisible();
 await request.post(`${mock}/test/at12`,{data:{setting:{mode:"valid",value:"fixture-custom-policy"}}});
 panel=await reopen(page);await readonlyRestart(panel,'"fixture-custom-policy"');
});

for(const status of [404,500] as const){
 test(`a restart config read ${status} keeps its read error and recovers on Try again`,async({page,request})=>{
  await request.post(`${mock}/test/at12`,{data:{setting:{mode:String(status)}}});
  const panel=await settings(page);const error=panel.getByRole("alert").filter({hasText:"Couldn't load restart behavior"});
  await expect(error).toBeVisible();const retry=error.getByRole("button",{name:"Try again",exact:true});await expect(retry).toBeVisible();
  await expect(panel.getByRole("radiogroup",{name:"Managed agents after server restart"})).toHaveCount(0);
  await request.post(`${mock}/test/at12`,{data:{setting:{mode:"absent"}}});await retry.click();
  await readonlyRestart(panel,"Not set.");await expect(error).toHaveCount(0);
 });
}

test("manager update and stop reason copy use the managed-agent restart dialog",async({page,request})=>{
 await request.post(`${mock}/test/at12`,{data:{plugin:{restart_needed:true,runtime_state:"stopping",runtime_reason:"stop_unconfirmed"},impact:true}});const panel=await settings(page);await panel.getByRole("tab",{name:"Plugins",exact:true}).click();
 await expect(panel.getByText("Update installed — Restart to apply",{exact:true})).toBeVisible();await expect(panel.getByText(/old process isn't confirmed gone/)).toBeVisible();await panel.getByRole("button",{name:"Restart",exact:true}).click();const dialog=page.getByRole("dialog",{name:"Restart to apply the update?"});
 await expect(dialog.getByText(/Work in progress is interrupted/)).toBeVisible();await expect(dialog.locator("p").filter({hasText:"Working now:"})).toContainText("opencode-worker a1b2c3");await expect(dialog.locator("p").filter({hasText:"Activity unknown:"})).toContainText("claude-live 6b4ffc41");await expect(dialog.locator("p").filter({hasText:"Idle:"})).toContainText("1");await expect(dialog.getByRole("button",{name:"Cancel",exact:true})).toBeFocused();
});

test("a failed live member feed is never presented as zero working agents",async({page,request})=>{
 const panel=await settings(page);await panel.getByRole("tab",{name:"Plugins",exact:true}).click();await request.post(`${mock}/test/core-down`);await expect(page.locator(".connection")).not.toHaveAttribute("data-state","connected");await panel.getByRole("button",{name:"Restart",exact:true}).click();const dialog=page.getByRole("dialog",{name:"Restart the session manager?"});await expect(dialog.getByText("Couldn't check which agents are working",{exact:true})).toBeVisible();await expect(dialog.getByText("No managed agents.",{exact:true})).toHaveCount(0);
});

test("Add agent offers restart when only Adopt is outdated",async({page})=>{
 await page.route("**/api/v1/plugins",async route=>{const response=await route.fetch(),document=await response.json();for(const plugin of document.plugins)if(plugin.plugin_id==="teamup.session-manager")plugin.restart_needed=true;await route.fulfill({response,json:document});});
 await page.route("**/api/v1/services",async route=>{const response=await route.fetch(),document=await response.json();for(const service of document.services)if(service.plugin_id==="teamup.session-manager")service.operations=service.operations.filter((operation:{id:string})=>operation.id!=="worker.enroll-candidates");await route.fulfill({response,json:document});});
 await openPaired(page);if(page.viewportSize()!.width<600)await page.getByRole("button",{name:"Members",exact:true}).click();await page.getByRole("button",{name:"Add agent",exact:true}).click();const add=page.getByRole("dialog",{name:"Add agent",exact:true});await expect(add.getByRole("combobox",{name:"App",exact:true})).toBeVisible();await expect(add.getByText("Update installed — Restart to apply",{exact:true})).toBeVisible();await add.getByRole("button",{name:"Restart session manager",exact:true}).click();await expect(page.getByRole("dialog",{name:"Restart to apply the update?",exact:true})).toBeVisible();
});
