import {openSettings as openRoomSettings} from "./phone-controls";
import {expect,test,type Locator,type Page,type TestInfo} from "./csp-test";
import {mkdirSync,writeFileSync} from "node:fs";
import {dirname,join,resolve} from "node:path";
import {fileURLToPath} from "node:url";
import {pairFromTerminal} from "./auth-helpers";
import {RealBrowserRoom} from "./room-connection-real-fixture";
const pluginRoot=resolve(dirname(fileURLToPath(import.meta.url)),"..");
const restartSelect=(panel:Locator)=>panel.getByRole("combobox",{name:"After a restart",exact:true});
let room:RealBrowserRoom;
let reads:Array<{path:string;status:number}>;
test.beforeEach(async({page},info)=>{
 room=new RealBrowserRoom(`${info.project.name}-${info.testId.replace(/[^a-zA-Z0-9_-]/g,"_")}`,pluginRoot);await room.start(pluginRoot);
 // The room reads a plugin's settings file only for an installed plugin: install the candidate session manager (left disabled; these cases need no worker).
 const managerBundle=process.env.TEAMUP_REAL_BROWSER_SESSION_MANAGER_BUNDLE;expect(managerBundle,"setup: TEAMUP_REAL_BROWSER_SESSION_MANAGER_BUNDLE must name the candidate bundle").toBeTruthy();room.teamup("install",resolve(managerBundle!));
 reads=[];page.on("response",r=>{const path=new URL(r.url()).pathname;if(path.includes("/api/v1/"))reads.push({path,status:r.status()});});
});
test.afterEach(async({},info)=>{await info.attach("attachment-settings-restart-reads.json",{body:JSON.stringify({stage:"room and page",reads},null,2),contentType:"application/json"});if(room)await room.cleanup();});
async function setPolicy(value:string|undefined,info:TestInfo){
 const directory=join(room.project,".teamup","config");mkdirSync(directory,{recursive:true,mode:0o700});
 writeFileSync(join(directory,"plugin.session-manager.json"),JSON.stringify(value===undefined?{}:{restart_policy:{default:value}}),{mode:0o600});
 const op=await room.coreCall<{session_handle:string}>("POST","/v1/sessions/operator",{attach_human:false,connector_protocol:1});expect(op.status,"setup: operator bootstrap").toBe(201);
 try{
  const reload=await room.coreCall<{outcome:string}>("POST","/v1/config:reload",undefined,op.body.session_handle);expect(reload.status,"setup: plugin reload").toBe(200);expect(reload.body.outcome,"setup: plugin section applied").toBe("applied");
  const config=await room.coreCall<{revision:string;plugins:Record<string,{restart_policy?:{default?:string}}>}> ("GET","/v1/config",undefined,op.body.session_handle);expect(config.status,"setup: current config route").toBe(200);
  expect(config.body.plugins["teamup.session-manager"]?.restart_policy?.default,"setup: real plugin read-back").toBe(value);
  await info.attach("attachment-settings-plugin-positive-control.json",{body:JSON.stringify({revision:config.body.revision,plugin:config.body.plugins["teamup.session-manager"],expected:value??"absent"},null,2),contentType:"application/json"});
 }finally{await room.coreCall("DELETE","/v1/session",undefined,op.body.session_handle);}
}
async function settings(page:Page){
 const snapshot=page.waitForResponse(r=>new URL(r.url()).pathname.endsWith("/api/v1/snapshot")&&r.status()===200);
 await pairFromTerminal(page,room.launchURL,()=>room.browserOutput);await snapshot;
 await expect(page.locator(".connection"),"setup: paired real page connected").toHaveAttribute("data-state","connected");
 await openRoomSettings(page);
 const panel=page.getByRole("dialog",{name:"Settings",exact:true});await expect(panel).toBeVisible();await panel.getByRole("tab",{name:"Room",exact:true}).click();return panel;
}
for(const [value,label] of [["off","Leave all agents stopped"],["last_state","Restart agents that were running"],["on","Start all agents"]] as const){
 test(`Restart policy ${value} is shown in the select`,async({page},info)=>{
  info.annotations.push({type:"rerun",description:"Rerun when restart-policy settings change."});
  await setPolicy(value,info);const panel=await settings(page);
  await expect(restartSelect(panel)).toHaveValue(value,{timeout:5000});
  await expect(restartSelect(panel).locator("option:checked")).toHaveText(label);
 });
}
test("Absent restart policy shows the room's default, Restart agents that were running",async({page},info)=>{
 await setPolicy(undefined,info);const panel=await settings(page);
 await expect(restartSelect(panel)).toHaveValue("last_state",{timeout:5000});
});
test("Config 500 keeps restart read-error and recovers on Retry",async({page},info)=>{
 await setPolicy(undefined,info);let fail=true,hits=0;
 await page.route(url => url.pathname.endsWith("/api/v1/config"),async route=>{if(fail){hits++;await route.fulfill({status:500,contentType:"application/json",body:JSON.stringify({error:{code:"internal",message:"Injected config read failure",details:{}}})});}else await route.continue();});
 const panel=await settings(page);
 try{
  const error=panel.getByRole("alert").filter({hasText:"Couldn't load restart behavior"});await expect(error).toBeVisible({timeout:5000});
  const retry=error.getByRole("button",{name:"Retry",exact:true});await expect(retry).toBeVisible();expect(hits,"setup: real config-read fault reached").toBeGreaterThan(0);
  fail=false;await retry.click();
  await expect(restartSelect(panel)).toHaveValue("last_state",{timeout:5000});await expect(error).toHaveCount(0);
 }finally{await info.attach("attachment-settings-config-fault.json",{body:JSON.stringify({status:500,config_reads_injected:hits,recovery_enabled:!fail},null,2),contentType:"application/json"});}
});
