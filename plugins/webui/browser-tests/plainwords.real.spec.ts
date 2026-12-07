import {openSettings as openRoomSettings} from "./phone-controls";
import {chooseBrowserExpiry,trustedBrowserRow} from "./trusted-browser-helpers";
import {test,expect,type Page} from "./csp-test";
import {WorkerBrowserRoom} from "./worker-card-states-real-fixture";
import {RealBrowserRoom} from "./room-connection-real-fixture";
import {pairFromTerminal} from "./auth-helpers";
import {personRow,openMemberCard} from "./member-card-helpers";
import {readFileSync,writeFileSync} from "node:fs";
import {dirname,join,resolve} from "node:path";
import {fileURLToPath} from "node:url";
import {request as httpRequest,type IncomingMessage,type ServerResponse} from "node:http";
import {execFileSync} from "node:child_process";

const plugin=resolve(dirname(fileURLToPath(import.meta.url)),"..");
const serverText="Something went wrong. Try again.";
const uncertainText="It may have been sent. Retry won't send it twice.";
let room:RealBrowserRoom;
let closeFault:(()=>Promise<void>)|undefined;
let started=0;
const records:unknown[]=[];
const seedRecipientCases = new Set([
  "two room 401s produce launcher 503 and page Retry",
  "cookie removed gives unauthenticated plain overlay",
  "clock expiry gives expired plain overlay",
  "another browser revokes trust and overlay is plain",
]);
const workerRoomCases = new Set([
  ...seedRecipientCases,
  "real room session ended outside launcher repairs send and card once",
  "host offline real refusal and invalid_request fault are worded safely",
  "host-owned undo sentence appears once in card and History",
]);

test.beforeEach(async({page},info)=>{started=Date.now();records.length=0;closeFault=undefined;
  page.on("response",response=>{if(response.status()>=400)void response.json().then(body=>records.push({browser_refusal:new URL(response.url()).pathname,status:response.status(),body})).catch(()=>{});});
  const original=process.env.TEAMUP_REAL_BROWSER_WEBUI_BIN;
  if(info.title.includes("clock expiry"))process.env.TEAMUP_REAL_BROWSER_WEBUI_BIN=process.env.PLAINWORDS_CLOCK_BIN;
  if(info.title.includes("missing assets"))process.env.TEAMUP_REAL_BROWSER_WEBUI_BIN=process.env.PLAINWORDS_MISSING_BIN;
  const useWorkerRoom = workerRoomCases.has(info.title);
  try {room=useWorkerRoom?new WorkerBrowserRoom(`${info.project.name}-${info.testId}`,plugin):new RealBrowserRoom(`${info.project.name}-${info.testId}`,plugin);}
  finally {process.env.TEAMUP_REAL_BROWSER_WEBUI_BIN=original;}
  if(info.title.includes("clock expiry")){process.env.PLAINWORDS_CLOCK_FILE=join(room.root,"clock");writeFileSync(process.env.PLAINWORDS_CLOCK_FILE,"0");}
  if(room instanceof WorkerBrowserRoom){await room.setup(plugin);if(seedRecipientCases.has(info.title)){const recipient=await room.create("PLAINWORDS recipient");await room.report(recipient.member_id);}}else await room.start(plugin);
});
test.afterEach(async({},info)=>{
  try{if(closeFault)await closeFault();}finally{if(room)await room.cleanup();}
  const result={head:process.env.TEAMUP_REAL_BROWSER_PRODUCT_HEAD,case:info.title,viewport:info.project.name,wall_ms:Date.now()-started,records};
  writeFileSync(join(room.evidence,"case.json"),JSON.stringify(result,null,2));
  await info.attach("acceptance.json",{body:JSON.stringify(result,null,2),contentType:"application/json"});
});
async function paired(page:Page,url=room.launchURL,output=()=>room.browserOutput,name="Disposable browser"){
  await pairFromTerminal(page,url,output,name);await expect(page.locator(".connection")).toHaveAttribute("data-state","connected");
}
async function noDenied(page:Page){await expect(page.getByRole("dialog",{name:"Browser connection",exact:true})).toHaveCount(0);await expect(page.locator("body")).not.toContainText("session is not authenticated");}
async function proxy(fault:(r:IncomingMessage,s:ServerResponse,b:string)=>Promise<boolean>){
  const launch=await room.protocolMismatchLauncher(false,async(r,s,b)=>{
    const path=r.url??"";s.on("finish",()=>records.push({path,method:r.method,status:s.statusCode,body:b,key:r.headers["idempotency-key"]}));
    return fault(r,s,b);
  });closeFault=launch.close;return launch;
}
async function send(page:Page,text:string){
  if(page.viewportSize()!.width<640&&await page.getByRole("button",{name:"Members",exact:true}).getAttribute("aria-expanded")==="true")await page.getByRole("button",{name:"Members",exact:true}).click();
  await page.getByRole("textbox",{name:"Message",exact:true}).fill(text);
  const result=page.waitForResponse(r=>r.request().method()==="POST"&&new URL(r.url()).pathname.endsWith("/v1/messages"));
  await page.getByRole("button",{name:"Send message",exact:true}).click();return result;
}
async function card(page:Page,name:string){if(page.viewportSize()!.width<640)await page.getByRole("button",{name:"Members",exact:true}).click();return openMemberCard(page,personRow(page,name));}
async function access(page:Page){await openRoomSettings(page);await page.getByRole("tab",{name:"Access",exact:true}).click();return page.getByRole("region",{name:"Trusted browsers",exact:true});}
async function denied(page:Page,text:string){const dialog=page.getByRole("dialog",{name:"Browser connection",exact:true});await expect(dialog).toBeVisible();await expect(dialog.getByText(text,{exact:true})).toBeVisible();await expect(dialog.getByRole("link",{name:"Open project address",exact:true})).toBeVisible();await expect(dialog).not.toContainText("is invalid");}

test("real room session ended outside launcher repairs send and card once",async({page})=>{
  const w=room as WorkerBrowserRoom,name="PLAINWORDS worker";const worker=await w.create(name);await w.report(worker.member_id);
  let endWrite=true,endRead=true;
  const launch=await proxy(async(r)=>{
    const write=r.method==="POST"&&r.url==="/v1/messages"&&endWrite;
    const read=r.method==="GET"&&r.url?.startsWith(`/v1/workers/${worker.member_id}/commands`)&&endRead;
    if(write||read){if(write)endWrite=false;else endRead=false;
      const handle=String(r.headers.authorization).replace(/^TeamupSession /,"");
      const result=await room.coreCall("DELETE","/v1/session",undefined,handle);
      expect(result.status).toBe(204);records.push({outside_session_close:write?"send":"card",status:result.status});}
    return false;
  });
  await paired(page,launch.launchURL,launch.output);
  const text=`PLAINWORDS one admission ${test.info().project.name}`;
  expect((await send(page,text)).status()).toBe(201);await expect(page.getByText(text,{exact:true})).toHaveCount(1);
  const cardRead=page.waitForResponse(r=>r.request().method()==="GET"&&new URL(r.url()).pathname.endsWith(`/workers/${worker.member_id}/commands`));
  const view=await card(page,name);await view.getByRole("button",{name:"Conversation",exact:true}).click();await page.getByRole("tab",{name:"Actions",exact:true}).click();expect((await cardRead).status()).toBe(200);const panel=page.getByRole("dialog",{name,exact:true});await expect(panel.getByRole("tab",{name:"Actions"})).toHaveAttribute("aria-selected","true");await expect(panel).not.toContainText(serverText);await panel.getByRole("button",{name:"Close",exact:true}).click();await expect(panel).toHaveCount(0);await noDenied(page);
  expect(endWrite).toBe(false);expect(endRead).toBe(false);
  const writes=records.filter((r:any)=>r.path==="/v1/messages"&&r.method==="POST") as any[];
  expect(writes.map(r=>r.status)).toEqual([401,201]);expect(writes[0].body).toBe(writes[1].body);expect(writes[0].key).toBe(writes[1].key);
});

test("two room 401s produce launcher 503 and page Retry",async({page})=>{
  let remaining=2;
  const launch=await proxy(async(r,s)=>{if(r.method==="POST"&&r.url==="/v1/messages"&&remaining>0){if(remaining===2){const handle=String(r.headers.authorization).replace(/^TeamupSession /,"");const ended=await room.coreCall("DELETE","/v1/session",undefined,handle);expect(ended.status).toBe(204);records.push({outside_session_close:"two-refusal precondition",status:ended.status});}remaining--;s.writeHead(401,{"Content-Type":"application/json"});s.end(JSON.stringify({error:{code:"unauthenticated",message:"session is not authenticated"}}));return true;}return false;});
  await paired(page,launch.launchURL,launch.output);const response=await send(page,"PLAINWORDS rejected twice");
  expect(response.status()).toBe(503);expect(await response.json()).toEqual({error:{code:"room_reconnecting",message:"The project room isn't answering this browser right now. Try again."}});
  const composer=page.locator(".composer"),notice=composer.locator(".notice.warning");await expect(notice).toHaveText(uncertainText+"Retry");await expect(composer.getByRole("alert")).toHaveCount(0);await expect(composer.locator('.notice.warning, [role="alert"].validation-error')).toHaveCount(1);await expect(notice.getByRole("button",{name:"Retry",exact:true})).toBeVisible();await noDenied(page);
  expect(remaining).toBe(0);expect(records.filter((r:any)=>r.path==="/v1/messages")).toHaveLength(2);
});

test("cookie removed gives unauthenticated plain overlay",async({page,context})=>{
  await paired(page);await context.clearCookies();await send(page,"cookie removed");
  await denied(page,"This browser is not trusted for this project. Pair it again from the project address.");
});
test("clock expiry gives expired plain overlay",async({page})=>{
  const clock=process.env.PLAINWORDS_CLOCK_FILE!;writeFileSync(clock,"0");
  try{await paired(page);await access(page);await chooseBrowserExpiry(page,"Disposable browser","1");
    await expect(trustedBrowserRow(page,"Disposable browser").locator(".trusted-browser-times")).toContainText("Revoked after 1 day inactive");
    await page.getByRole("button",{name:"Close",exact:true}).click();
    writeFileSync(clock,"86401");for(const value of ["hidden","visible"]){await page.evaluate(state=>{Object.defineProperty(document,"visibilityState",{configurable:true,value:state});document.dispatchEvent(new Event("visibilitychange"));},value);}await denied(page,"This browser was unused too long and must be paired again.");
  }finally{writeFileSync(clock,"0");}
});
test("another browser revokes trust and overlay is plain",async({page,browser})=>{
  await paired(page);const context=await browser.newContext({viewport:page.viewportSize()!});
  try{const admin=await context.newPage();await paired(admin,room.launchURL,()=>room.browserOutput,"PLAINWORDS administrator");const panel=await access(admin);
    await expect(panel.locator(".trusted-browser-list > li").filter({hasText:"Disposable browser"}).getByRole("button",{name:"Revoke Disposable browser",exact:true})).toHaveCount(1);await panel.locator(".trusted-browser-list > li").filter({hasText:"Disposable browser"}).getByRole("button",{name:"Revoke Disposable browser",exact:true}).click();
    await admin.getByRole("dialog",{name:"Revoke Disposable browser?",exact:true}).getByRole("button",{name:"Revoke",exact:true}).click();
    await denied(page,"This browser is not trusted for this project. Pair it again from the project address.");
  }finally{await context.close();}
});


test("self-revoke successful receipt overrides an earlier stream denial",async({page})=>{
  await paired(page);const panel=await access(page);
  let release!:()=>void;const held=new Promise<void>(resolve=>{release=resolve;});let receiptHeld=false;
  await page.route(url=>/\/trusted-clients\/[^/]+:revoke$/.test(url.pathname),async route=>{
    const response=await route.fetch();expect(response.status(),"real launcher confirmed self-revoke").toBe(200);
    records.push({self_revoke_receipt:{status:response.status(),body:await response.json()},held:true});receiptHeld=true;
    await held;await route.fulfill({response});
  });
  try{
    await expect(panel.getByText("This browser",{exact:true})).toHaveCount(1);
    await panel.locator(".trusted-browser-list > li").filter({hasText:"Disposable browser"}).getByRole("button",{name:"Revoke Disposable browser",exact:true}).click();
    await page.getByRole("dialog",{name:"Revoke Disposable browser?",exact:true}).getByRole("button",{name:"Revoke",exact:true}).click();
    await expect.poll(()=>receiptHeld,"successful upstream receipt is held from page").toBe(true);
    await denied(page,"This browser is not trusted for this project. Pair it again from the project address.");
    records.push({order:"stream denial visible before successful receipt is released"});
    const delivered=page.waitForResponse(response=>/\/trusted-clients\/[^/]+:revoke$/.test(new URL(response.url()).pathname));
    release();expect((await delivered).status()).toBe(200);
    await denied(page,"This browser is no longer trusted. Pair it again.");
  }finally{release();await page.unrouteAll({behavior:"wait"});}
});

test("host offline real refusal and invalid_request fault are worded safely",async({page})=>{
  const w=room as WorkerBrowserRoom,name="PLAINWORDS refusal worker",worker=await w.create(name);await w.report(worker.member_id);
  await paired(page);if(page.viewportSize()!.width<640)await page.getByRole("button",{name:"Members",exact:true}).click();
  const open=async()=>{const row=personRow(page,name);await row.hover();await row.getByRole("button",{name:`Actions for ${name}`,exact:true}).click();await page.getByRole("menuitem",{name:"Clear conversation",exact:true}).click();return page.getByRole("dialog",{name:`Clear ${name}?`,exact:true});};
  const dialog=await open();await page.route(url=>url.pathname.endsWith(`/workers/${worker.member_id}/commands`),route=>route.request().method()==="POST"?route.fulfill({status:400,json:{error:{code:"invalid_request",message:"fixture internal value is invalid"}}}):route.continue());
  await dialog.getByRole("button",{name:"Clear",exact:true}).click();await expect(dialog.getByRole("alert")).toContainText("The room didn't accept this. Check what you entered and try again.");await expect(page.locator("body")).not.toContainText("is invalid");
  await page.unrouteAll({behavior:"wait"});await w.teamup("plugin","disable","fu.host","--json");
  const response=page.waitForResponse(r=>r.request().method()==="POST"&&new URL(r.url()).pathname.endsWith(`/workers/${worker.member_id}/commands`));
  await dialog.getByRole("button",{name:"Clear",exact:true}).click();const refused=await response;const document=await refused.json();records.push({real_host_offline:document,status:refused.status()});
  expect(document.error.code).toBe("host_offline");await expect(dialog.getByRole("alert")).toContainText(document.error.message);await noDenied(page);
});

test("host-owned undo sentence appears once in card and History",async({page})=>{
  const w=room as WorkerBrowserRoom,name="PLAINWORDS rollback",worker=await w.create(name);await w.report(worker.member_id);await paired(page);
  const view=await card(page,name);const command=await w.command(worker.member_id,"clear");
  const file=join(w.evidence,"host-result.json");
  const native=execFileSync(process.env.PLAINWORDS_HOST_DRIVER!,["-test.run","^TestPlainwordsHostClearRealRoom$","-test.v"],{encoding:"utf8",timeout:20000,env:{...process.env,TMPDIR:"/s/tmp",PLAINWORDS_HOST_ROOT:w.root,PLAINWORDS_MEMBER:worker.member_id,PLAINWORDS_COMMAND:command.command_id,PLAINWORDS_ROOM:w.roomID,PLAINWORDS_HOST_RESULT:file}});
  writeFileSync(join(w.evidence,"host-driver.log"),native);const result=JSON.parse(readFileSync(file,"utf8"));const text=result.text;
  expect(text).toContain("Couldn't undo: restarting the previous conversation (Claude Code returned an error).");
  const alert=view.getByRole("alert").filter({hasText:text});await expect(alert).toBeVisible();expect((await alert.innerText()).split("Couldn't undo:")).toHaveLength(2);
  await view.getByRole("button",{name:"Conversation",exact:true}).click();await page.getByRole("tab",{name:"Actions",exact:true}).click();const panel=page.getByRole("dialog",{name,exact:true});const history=panel.getByText("Clear conversation · Failed",{exact:true}).locator("..");
  await expect(history.getByText(text,{exact:true})).toHaveCount(1);expect((await history.innerText()).split("Couldn't undo:")).toHaveLength(2);
  await expect(panel).not.toContainText("restore_old");await expect(panel).not.toContainText("app_error");await expect(panel).not.toContainText("native restore refusal secret");
  records.push({method:"committed real host actor + refusing adapter, real room host result route, committed shipping assets",command:command.command_id,text});
});

test("wrong Host returns exact plain sentence",async()=>{
  const response=await new Promise<{status:number,type:string|undefined,body:string}>((resolveCall,reject)=>{const req=httpRequest(room.launchURL,{headers:{Host:"wrong.example"}},res=>{let body="";res.on("data",chunk=>body+=chunk);res.on("end",()=>resolveCall({status:res.statusCode!,type:res.headers["content-type"],body}));});req.on("error",reject);req.end();});
  expect(response.status).toBe(421);expect(response.type).toBe("text/plain; charset=utf-8");
  expect(response.body).toBe("This address isn't the one this Teamup Web UI serves. Open the address it printed when it started.\n");
});
test("missing assets scratch launcher returns exact plain sentence",async()=>{
  const response=await fetch(room.launchURL);expect(response.status).toBe(500);expect(response.headers.get("content-type")).toBe("text/plain; charset=utf-8");
  expect(await response.text()).toBe("This Teamup Web UI is missing part of its page. Reinstall Teamup, then open the project address again.\n");
});
test("bad stored tab ID repairs normally",async({page})=>{
  await page.addInitScript(id=>sessionStorage.setItem(`teamup:browser-tab:${id}`,"bad"),room.roomID);await paired(page);
  expect(await page.evaluate(id=>sessionStorage.getItem(`teamup:browser-tab:${id}`),room.roomID)).toMatch(/^[0-9a-f]{32}$/);await noDenied(page);await expect(page.locator("body")).not.toContainText("is invalid");
});
test("invalid project path gives plain entry sentence",async({page})=>{
  await page.route(/\/not-a-project\/app\.(js|css)$/,async route=>{const asset=new URL(route.request().url()).pathname.split("/").at(-1)!;const response=await page.request.get(new URL(asset,room.launchURL).href);await route.fulfill({response});});
  await page.route("**/not-a-project/",async route=>{const response=await page.request.get(room.launchURL);await route.fulfill({response});});
  await page.goto(new URL("/not-a-project/",room.launchURL).href);await expect(page.getByText("This isn't a Teamup project address. Open the address Teamup printed when it started.",{exact:true})).toBeVisible();
});
test("malformed entry gives plain connection sentence",async({page})=>{
  await page.route("**/entry",route=>route.fulfill({json:{}}));await page.goto(room.launchURL);
  await expect(page.getByText("Could not connect. Try the project address again.",{exact:true})).toBeVisible();
});
test("remembered locator from another project returns pairing frame",async({page})=>{
  await paired(page);await page.route("**/browser-session",async route=>{const response=await route.fetch();const body=await response.json();await route.fulfill({response,json:{...body,project_id:"prj_other"}});});
  await page.goto(room.launchURL);await expect(page.getByText("Pair this browser again with the current code.",{exact:true})).toBeVisible();await expect(page.getByRole("textbox",{name:"Enter code",exact:true})).toBeVisible();
});
