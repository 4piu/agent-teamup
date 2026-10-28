import {expect,test,type Page,type TestInfo} from "@playwright/test";
import {mkdirSync,writeFileSync} from "node:fs";
import {dirname,join,resolve} from "node:path";
import {fileURLToPath} from "node:url";
import {pairFromTerminal} from "./auth-helpers";
import {W6RealRoom} from "./w6-real-fixture";
const pluginRoot=resolve(dirname(fileURLToPath(import.meta.url)),"..");
const change="Change it in plugins/teamup.session-manager.json.";
let room:W6RealRoom;
let reads:Array<{path:string;status:number}>;
test.beforeEach(async({page},info)=>{
 room=new W6RealRoom(`${info.project.name}-${info.testId.replace(/[^a-zA-Z0-9_-]/g,"_")}`,pluginRoot);await room.start(pluginRoot);
 reads=[];page.on("response",r=>{const path=new URL(r.url()).pathname;if(path.includes("/api/v1/"))reads.push({path,status:r.status()});});
});
test.afterEach(async({},info)=>{await info.attach("at219-restart-reads.json",{body:JSON.stringify({stage:"slice",reads},null,2),contentType:"application/json"});if(room)await room.cleanup();});
async function setPolicy(value:string|undefined,info:TestInfo){
 const directory=join(room.project,".teamup","config","plugins");mkdirSync(directory,{recursive:true,mode:0o700});
 writeFileSync(join(directory,"teamup.session-manager.json"),JSON.stringify(value===undefined?{}:{restart_policy:{default:value}}),{mode:0o600});
 const op=await room.coreCall<{session_handle:string}>("POST","/v1/sessions/operator",{attach_human:false,connector_protocol:1});expect(op.status,"setup: operator bootstrap").toBe(201);
 try{
  const reload=await room.coreCall<{outcome:string}>("POST","/v1/config:reload",undefined,op.body.session_handle);expect(reload.status,"setup: plugin reload").toBe(200);expect(reload.body.outcome,"setup: plugin section applied").toBe("applied");
  const config=await room.coreCall<{revision:string;plugins:Record<string,{restart_policy?:{default?:string}}>}> ("GET","/v1/config",undefined,op.body.session_handle);expect(config.status,"setup: current config route").toBe(200);
  expect(config.body.plugins["teamup.session-manager"]?.restart_policy?.default,"setup: real plugin read-back").toBe(value);
  await info.attach("at219-plugin-positive-control.json",{body:JSON.stringify({revision:config.body.revision,plugin:config.body.plugins["teamup.session-manager"],expected:value??"absent"},null,2),contentType:"application/json"});
 }finally{await room.coreCall("DELETE","/v1/session",undefined,op.body.session_handle);}
}
async function settings(page:Page){
 const snapshot=page.waitForResponse(r=>new URL(r.url()).pathname.endsWith("/api/v1/snapshot")&&r.status()===200);
 await pairFromTerminal(page,room.launchURL,()=>room.browserOutput);await snapshot;
 await expect(page.locator(".connection"),"setup: paired real page connected").toHaveAttribute("data-state","connected");
 await page.getByRole("button",{name:"Settings",exact:true}).click();
 const panel=page.getByRole("dialog",{name:"Settings",exact:true});await expect(panel).toBeVisible();return panel;
}
for(const [value,label] of [["off","Keep agents stopped"],["last_state","Restart agents that were running"],["on","Restart all unpaused agents"]] as const){
 test(`AT219-02 slice: restart policy ${value} has its read-only label and change location`,async({page},info)=>{
  info.annotations.push({type:"rerun",description:"Required again when S4 lands (P7 A21)."});
  await setPolicy(value,info);const panel=await settings(page);
  await expect(panel.getByText(label,{exact:false})).toBeVisible({timeout:5000});
  await expect(panel.getByText(change,{exact:false})).toBeVisible({timeout:5000});
  await expect(panel.getByRole("radiogroup",{name:"Managed agents after server restart"})).toHaveCount(0);
 });
}
test("AT219-03 slice: absent restart policy is explicitly Not set",async({page},info)=>{
 await setPolicy(undefined,info);const panel=await settings(page);
 await expect(panel.getByText(`Not set. ${change}`,{exact:false})).toBeVisible({timeout:5000});
 await expect(panel.getByRole("radiogroup",{name:"Managed agents after server restart"})).toHaveCount(0);
});
test("AT219-04 slice: config 500 keeps restart read-error and recovers on Try again",async({page},info)=>{
 await setPolicy(undefined,info);let fail=true,hits=0;
 await page.route("**/api/v1/config",async route=>{if(fail){hits++;await route.fulfill({status:500,contentType:"application/json",body:JSON.stringify({error:{code:"internal",message:"Injected config read failure",details:{}}})});}else await route.continue();});
 const panel=await settings(page);
 try{
  const error=panel.getByRole("alert").filter({hasText:"Couldn't load restart behavior"});await expect(error).toBeVisible({timeout:5000});
  const retry=error.getByRole("button",{name:"Try again",exact:true});await expect(retry).toBeVisible();expect(hits,"setup: real config-read fault reached").toBeGreaterThan(0);
  fail=false;await retry.click();
  await expect(panel.getByText(`Not set. ${change}`,{exact:false})).toBeVisible({timeout:5000});await expect(error).toHaveCount(0);
 }finally{await info.attach("at219-config-fault.json",{body:JSON.stringify({status:500,config_reads_injected:hits,recovery_enabled:!fail},null,2),contentType:"application/json"});}
});
