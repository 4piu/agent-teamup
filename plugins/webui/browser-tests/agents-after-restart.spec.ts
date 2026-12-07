import {openSettings as openRoomSettings} from "./phone-controls";
import AxeBuilder from "./axe";
import {expect,test,type Page,type Locator,type APIRequestContext} from "./csp-test";
import {openPaired} from "./auth-helpers";

const mock=`http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}`;
async function settings(page:Page){await openPaired(page);await expect(page.locator(".connection")).toHaveAttribute("data-state","connected");await openRoomSettings(page);return room(page);}
async function room(page:Page){const panel=page.getByRole("dialog",{name:"Settings",exact:true});await panel.getByRole("tab",{name:"Room",exact:true}).click();return panel;}
test.beforeEach(async({request})=>{await request.post(`${mock}/test/reset`);await request.post(`${mock}/test/seed-demo`);});

const changedText="This setting changed elsewhere. It now shows the current value.";
async function reopen(page:Page){await page.getByRole("dialog",{name:"Settings",exact:true}).getByRole("button",{name:"Close",exact:true}).click();await openRoomSettings(page);return room(page);}
const labels=["Restart agents that were running","Start all agents","Leave all agents stopped"];
function restartSelect(panel:Locator){return panel.getByRole("combobox",{name:"After a restart",exact:true});}
async function puts(request:APIRequestContext){return (await (await request.get(`${mock}/test/agents-restart-puts`)).json()).puts as Array<{expected_revision:string;values:unknown}>;}

test("the restart select shows the room's value, reloads, and is accessible",async({page,request})=>{
 let panel=await settings(page);
 const select=restartSelect(panel);
 await expect(select.locator("option")).toHaveText(labels);
 await expect(select).toHaveValue("last_state");
 await expect(panel.getByText("plugins/teamup.session-manager.json",{exact:false})).toHaveCount(0);
 await request.post(`${mock}/test/afterIdleReport`,{data:{setting:{mode:"valid",value:"on"}}});
 panel=await reopen(page);await expect(restartSelect(panel)).toHaveValue("on");
 for(const theme of ["light","dark"] as const){await page.evaluate(value=>document.documentElement.dataset.theme=value,theme);}
 expect((await new AxeBuilder({page}).options({resultTypes: ["violations"]}).include(".settings-panel").analyze()).violations).toEqual([]);
});

test("the restart policy value, an absent policy and a literal unknown value are explicit",async({page,request})=>{
 await request.post(`${mock}/test/afterIdleReport`,{data:{setting:{mode:"valid",value:"off"}}});
 let panel=await settings(page);await expect(restartSelect(panel)).toHaveValue("off");
 // The room runs last_state when the setting is absent.
 await request.post(`${mock}/test/afterIdleReport`,{data:{setting:{mode:"absent"}}});
 panel=await reopen(page);await expect(restartSelect(panel)).toHaveValue("last_state");
 // A value the select does not offer is shown literally, as a disabled placeholder, never as one of the three choices.
 await request.post(`${mock}/test/afterIdleReport`,{data:{setting:{mode:"valid",value:"fixture-custom-policy"}}});
 panel=await reopen(page);const select=restartSelect(panel);
 await expect(select).toHaveValue("");
 await expect(select.locator("option:checked")).toHaveText('"fixture-custom-policy"');
 await expect(select.locator("option")).toHaveText(['"fixture-custom-policy"',...labels]);
});

test("choosing saves at once with the revision, disables the select while saving and keeps the new value",async({page,request})=>{
 await request.post(`${mock}/test/afterIdleReport`,{data:{setting:{hold:600}}});
 const panel=await settings(page);const select=restartSelect(panel);
 await select.selectOption("on");
 await expect(select).toBeDisabled();
 await expect(select).toBeEnabled();await expect(select).toHaveValue("on");
 expect(await puts(request)).toEqual([{expected_revision:"fixture-config-1",values:{restart_policy:{default:"on"}}}]);
 await expect(panel.getByText(/Couldn't save/)).toHaveCount(0);
 const reopened=await reopen(page);await expect(restartSelect(reopened)).toHaveValue("on");
});

test("a save refused as edited elsewhere reloads the configuration and says so",async({page,request})=>{
 const panel=await settings(page);const select=restartSelect(panel);
 await request.post(`${mock}/test/afterIdleReport`,{data:{setting:{save:"409",elsewhere:"off"}}});
 await select.selectOption("on");
 await expect(panel.getByText(changedText,{exact:true})).toBeVisible();
 await expect(select).toHaveValue("off");await expect(select).toBeEnabled();
});

for(const [status,text] of [["422","Couldn't save: plugins/teamup.session-manager.json: restart_policy: not allowed"],["500","Couldn't save: Something went wrong. Try again."]] as const){
 test(`a restart save refused with ${status} keeps the previous value and says Couldn't save`,async({page,request})=>{
  const panel=await settings(page);const select=restartSelect(panel);
  await request.post(`${mock}/test/afterIdleReport`,{data:{setting:{save:status}}});
  await select.selectOption("off");
  const notice=panel.getByRole("alert").filter({hasText:"Couldn't save"});
  await expect(notice).toContainText(text);await expect(notice).not.toContainText("second problem");
  await expect(select).toHaveValue("last_state");await expect(select).toBeEnabled();
 });
}

for(const status of [404,500] as const){
 test(`a restart config read ${status} keeps its read error and recovers on Retry`,async({page,request})=>{
  await request.post(`${mock}/test/afterIdleReport`,{data:{setting:{mode:String(status)}}});
  const panel=await settings(page);const error=panel.getByRole("alert").filter({hasText:"Couldn't load restart behavior"});
  await expect(error).toBeVisible();const retry=error.getByRole("button",{name:"Retry",exact:true});await expect(retry).toBeVisible();
  await expect(restartSelect(panel)).toHaveCount(0);
  await request.post(`${mock}/test/afterIdleReport`,{data:{setting:{mode:"absent"}}});await retry.click();
  await expect(restartSelect(panel)).toHaveValue("last_state");await expect(error).toHaveCount(0);
 });
}

test("manager update and stop reason copy use the managed-agent restart dialog",async({page,request})=>{
 await request.post(`${mock}/test/afterIdleReport`,{data:{plugin:{restart_needed:true,runtime_state:"stopping",runtime_reason:"stop_unconfirmed"},impact:true}});const panel=await settings(page);await panel.getByRole("tab",{name:"Plugins",exact:true}).click();
 const warningName = "Why Agent manager is unavailable";
 await panel.getByRole("button", {name: warningName, exact: true}).click();
 const warning = page.getByRole("dialog", {name: warningName, exact: true});
 await expect(warning.getByText("Update installed — Restart to apply", {exact: true})).toBeVisible();
 await expect(warning.getByText("Check for a leftover process, then Restart again.", {exact: true})).toBeVisible();
 await page.keyboard.press("Escape");
 await expect(warning).toBeHidden();
 await expect(panel.getByText(/old process isn't confirmed gone/)).toBeVisible();await panel.getByRole("button",{name:"Restart",exact:true}).click();const dialog=page.getByRole("dialog",{name:"Restart to apply the update?"});
 await expect(dialog.getByText(/Work in progress is interrupted/)).toBeVisible();await expect(dialog.locator("p").filter({hasText:"Working now:"})).toContainText("opencode-worker a1b2c3");await expect(dialog.locator("p").filter({hasText:"Activity unknown:"})).toContainText("claude-live 6b4ffc41");await expect(dialog.locator("p").filter({hasText:"Idle:"})).toContainText("1");await expect(dialog.getByRole("button",{name:"Cancel",exact:true})).toBeFocused();
});

test("a failed live member feed is never presented as zero working agents",async({page,request})=>{
 const panel=await settings(page);await panel.getByRole("tab",{name:"Plugins",exact:true}).click();await request.post(`${mock}/test/core-down`);await expect(page.locator(".connection")).not.toHaveAttribute("data-state","connected");await panel.getByRole("button",{name:"Restart",exact:true}).click();const dialog=page.getByRole("dialog",{name:"Restart the agent manager?"});await expect(dialog.getByText("Couldn't check which agents are working",{exact:true})).toBeVisible();await expect(dialog.getByText("No managed agents.",{exact:true})).toHaveCount(0);
});
