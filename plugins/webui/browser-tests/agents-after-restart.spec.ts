import AxeBuilder from "@axe-core/playwright";
import {expect,test,type Page} from "@playwright/test";
import {openPaired} from "./auth-helpers";

const mock=`http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}`;
async function settings(page:Page){await openPaired(page);await expect(page.locator(".connection")).toHaveAttribute("data-state","connected");await page.getByRole("button",{name:"Settings",exact:true}).click();return page.getByRole("dialog",{name:"Settings",exact:true});}
test.beforeEach(async({request})=>{await request.post(`${mock}/test/reset`);await request.post(`${mock}/test/seed-demo`);});

test("the restart setting saves and reloads with accessible responsive states",async({page},info)=>{
 let panel=await settings(page),group=panel.getByRole("group",{name:"After the server restarts"});
 await expect(group.getByRole("radio",{name:/Restart agents that were running/})).toBeChecked();await group.getByRole("radio",{name:/Restart all unpaused agents/}).click();await expect(group.getByRole("radio",{name:/Restart all unpaused agents/})).toBeChecked();
 await panel.getByRole("button",{name:"Close",exact:true}).click();await page.getByRole("button",{name:"Settings",exact:true}).click();panel=page.getByRole("dialog",{name:"Settings",exact:true});group=panel.getByRole("group",{name:"After the server restarts"});await expect(group.getByRole("radio",{name:/Restart all unpaused agents/})).toBeChecked();
 for(const theme of ["light","dark"] as const){await page.evaluate(value=>document.documentElement.dataset.theme=value,theme);await page.screenshot({path:info.outputPath(`agents-after-restart-${theme}-${page.viewportSize()!.width}.png`)});}
 expect((await new AxeBuilder({page}).include(".settings-panel").analyze()).violations).toEqual([]);
});

test("changed elsewhere and an older server are explicit",async({page,request})=>{
 await request.post(`${mock}/test/at12`,{data:{setting:{mode:"changed",current:{state:"valid",value:"off",source:"config"}}}});let panel=await settings(page),group=panel.getByRole("group",{name:"After the server restarts"});await group.getByRole("radio",{name:/Restart all unpaused agents/}).click();await expect(panel.getByText("Changed elsewhere; showing the current setting.",{exact:true})).toBeVisible();await expect(group.getByRole("radio",{name:/Keep agents stopped/})).toBeChecked();
 await panel.getByRole("button",{name:"Close",exact:true}).click();await request.post(`${mock}/test/at12`,{data:{setting:{mode:"404"}}});await page.getByRole("button",{name:"Settings",exact:true}).click();panel=page.getByRole("dialog",{name:"Settings",exact:true});const older=panel.getByRole("alert").filter({hasText:"Newer Teamup server required"});await expect(older).toHaveCount(1);await expect(older).toContainText("Use teamup server agents-after-restart in a terminal.");await expect(panel.getByRole("radiogroup",{name:"Managed agents after server restart"})).toHaveCount(0);
});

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
