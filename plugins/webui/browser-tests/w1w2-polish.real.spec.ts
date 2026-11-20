import {expect,test,type Page,type Locator} from "./csp-test";
import {dirname,resolve} from "node:path";
import {fileURLToPath} from "node:url";
import {mkdirSync,readFileSync,writeFileSync} from "node:fs";
import {W6RealRoom} from "./w6-real-fixture";
import {settings,entry,draft,changed,profile,pairW1W2FromTerminal,refreshSettingsFromTabActivation} from "./w1w2-helpers";
// Real window activation requires headed Chromium; headless tabs keep focus.
test.use({headless:false});
const root=resolve(dirname(fileURLToPath(import.meta.url)),"..");
let room:W6RealRoom,operator="",humanLease="";
test.beforeEach(async({},info)=>{
 room=new W6RealRoom(`polish-${info.project.name}-${info.testId.replace(/[^a-zA-Z0-9_-]/g,"_")}`,root);await room.start(root);
 const op=await room.coreCall<{session_handle:string}>("POST","/v1/sessions/operator",{attach_human:false,connector_protocol:1});expect(op.status,"setup: scratch operator").toBe(201);operator=op.body.session_handle;
});
test.afterEach(async()=>{try{if(operator&&room?.roomID)expect((await room.coreCall("DELETE","/v1/session",undefined,operator)).status).toBe(204);}finally{operator="";if(humanLease){await room.coreCall("DELETE","/v1/session",undefined,humanLease);humanLease="";}if(room)await room.cleanup();}});
async function open(page:Page){await pairW1W2FromTerminal(page,room.launchURL,()=>room.browserOutput);await expect(page.locator(".connection"),"setup: real stream open").toHaveAttribute("data-state","connected");}
async function roomTab(page:Page){const panel=await settings(page);await panel.getByRole("tab",{name:"Room",exact:true}).click();return panel;}
async function capture(page:Page,name:string){await test.info().attach(name,{body:await page.screenshot(),contentType:"image/png"});}
async function width(field:Locator,reference:Locator,standardMax?:number){
 const actual=await field.boundingBox(),control=await reference.boundingBox();
 expect(actual,"setup: visible textarea").toBeTruthy();expect(control,"setup: panel reference control").toBeTruthy();
 const expected=standardMax===undefined?control!.width:Math.min(control!.width,standardMax);
 expect.soft(Math.abs(actual!.x-control!.x),"P-3: textarea starts at control column").toBeLessThanOrEqual(1);
 expect.soft(Math.abs(actual!.width-expected),"P-3: textarea uses standard control width").toBeLessThanOrEqual(1);
}
// Oracles: frozen P7 polish table, dev-notes 1239aab. One case per row and eligible viewport.
test("P-1 R-4 changed-elsewhere uses existing inline warning styling",async({page})=>{
 await open(page);const panel=await roomTab(page),row=entry(panel,"display_name");await draft(row,"Keep my draft");room.teamup("config","set","connection_timeout_ms","92000");
 const notice=row.getByText(changed,{exact:true});await expect(notice).toBeVisible();await expect(row.getByRole("textbox")).toHaveValue("Keep my draft");
 // Clarified P-1 at dev-notes 13357cb: use a real channel-conflict Alert as colour oracle.
 const actual=await notice.evaluate(el=>getComputedStyle(el).color);
 expect.soft(await notice.evaluate(el=>Boolean(el.closest('.ui-alert[data-tone="warning"]'))),"P-1: Changed elsewhere uses Alert tone warning").toBe(true);
 await capture(page,"P-1-config-warning");await page.keyboard.press("Escape");
 const snap=await room.coreCall<{channels:Array<{id:string;name:string;revision:number}>}>("GET","/v1/snapshot",undefined,operator);expect(snap.status).toBe(200);const channel=snap.body.channels[0];
 if(page.viewportSize()!.width<600)await page.getByRole("button",{name:"Channels",exact:true}).click();
 await page.locator(".channel-button").filter({hasText:`# ${channel.name}`}).click();await page.getByRole("button",{name:"Edit channel",exact:true}).click();
 await page.getByRole("textbox",{name:"Description",exact:true}).fill("Kept channel edit");
 expect((await room.coreCall("PATCH",`/v1/channels/${channel.id}`,{expected_revision:channel.revision,name:channel.name,description:"Changed by second writer"},operator)).status,"setup: real channel metadata conflict").toBe(200);
 const warning=page.locator('.channel-settings .ui-alert[data-tone="warning"]').filter({hasText:"Changed elsewhere"});await expect(warning).toBeVisible();
 await capture(page,"P-1-channel-warning-oracle");expect(actual,"P-1: computed ink matches real channel conflict Alert warning").toBe(await warning.evaluate(el=>getComputedStyle(el).color));
});
// DSYS-1 DS-14 / A-7 (restates P-2 R-15): at 1440, 900 and 390 px, light and dark, the away label is one line; the control is either to the
// right of the label on its line, or directly below it with its left edge within 1 px of the label's; the select shows its whole chosen value.
for(const size of [{width:1440,height:900},{width:900,height:900},{width:390,height:844}])for(const theme of ["light","dark"] as const)
test(`P-2 R-15 / DS-14 the away label and its minutes control, one line or stacked, with the whole value shown at ${size.width} ${theme}`,async({page})=>{
 await open(page);await page.setViewportSize(size);await page.evaluate(value=>{document.documentElement.dataset.theme=value;},theme);
 const popover=await profile(page),select=popover.getByRole("combobox",{name:"Set me away after",exact:true});await expect(select).toBeVisible();
 const geometry=await select.evaluate(el=>{const label=el.closest("label")!,walker=document.createTreeWalker(label,NodeFilter.SHOW_TEXT);let text:Node|null=null;while((text=walker.nextNode())){if(text.textContent?.includes("Set me away after"))break;}if(!text)throw new Error("Away label text is absent");
 const range=document.createRange();range.selectNodeContents(text);const box=el.getBoundingClientRect(),css=getComputedStyle(el),rects=[...range.getClientRects()];
 const canvas=document.createElement("canvas").getContext("2d")!;canvas.font=css.font;const value=(el as HTMLSelectElement).selectedOptions[0]?.text??"";
 return {label:rects.map(r=>({x:r.x,y:r.y,height:r.height,right:r.right})),control:{x:box.x,y:box.y,bottom:box.bottom,width:box.width},value,valueWidth:canvas.measureText(value).width,padding:parseFloat(css.paddingLeft)+parseFloat(css.paddingRight)};});
 await capture(page,`P-2-away-line-${size.width}-${theme}`);expect(geometry.label,"DS-14: the label is one line").toHaveLength(1);
 const label=geometry.label[0],control=geometry.control;
 const sameLine=label.y<control.bottom&&label.y+label.height>control.y&&label.right<=control.x+1;
 const below=control.y>=label.y+label.height-1&&Math.abs(control.x-label.x)<=1;
 expect(sameLine||below,`DS-14: the control is right of the label on its line, or directly below it, left-aligned (label ${JSON.stringify(label)}, control ${JSON.stringify(control)})`).toBe(true);
 expect(geometry.value,"setup: the select has a chosen value").not.toBe("");
 expect(control.width,`DS-14: the select shows its whole value "${geometry.value}" (text ${geometry.valueWidth}px + padding ${geometry.padding}px)`).toBeGreaterThanOrEqual(geometry.valueWidth+geometry.padding-1);
});
test("P-3 R-5 room and channel instruction textareas use panel control width",async({page})=>{
 await open(page);const panel=await roomTab(page),field=panel.getByRole("textbox",{name:"Room instructions",exact:true});await field.scrollIntoViewIfNeeded();await capture(page,"P-3-room-width");
 // Alice's P-3 ruling (spec 5d821a6): entry fields are at most 12 rem; the instructions area sits below the groups at the tab's content width, capped at 26.25 rem.
 const rem=await page.evaluate(()=>parseFloat(getComputedStyle(document.documentElement).fontSize));
 const entryField=await entry(panel,"display_name").getByRole("textbox").boundingBox();
 expect(entryField!.width,"P-3: a Room entry field is at most 12 rem").toBeLessThanOrEqual(12*rem+1);
 const roomField=await field.boundingBox(),content=await field.locator('xpath=ancestor::*[@role="tabpanel"][1]').evaluate(el=>{const style=getComputedStyle(el);return el.clientWidth-parseFloat(style.paddingLeft)-parseFloat(style.paddingRight);});
 expect(Math.abs(roomField!.width-Math.min(content,26.25*rem)),"P-3: the instructions area is the tab's content width, capped at 26.25 rem").toBeLessThanOrEqual(1);
 await page.keyboard.press("Escape");const snap=await room.coreCall<{channels:Array<{id:string;name:string}>}>("GET","/v1/snapshot",undefined,operator);expect(snap.status).toBe(200);
 if(page.viewportSize()!.width<600)await page.getByRole("button",{name:"Channels",exact:true}).click();
 await page.locator(".channel-button").filter({hasText:`# ${snap.body.channels[0].name}`}).click();await page.getByRole("button",{name:"Edit channel",exact:true}).click();
 const channel=page.getByRole("textbox",{name:"Instruction",exact:true});await channel.scrollIntoViewIfNeeded();await capture(page,"P-3-channel-width");
 await width(channel,page.getByRole("textbox",{name:"Description",exact:true}));
});
test("P-4 R-3 Reload results stay in Settings header across every tab for ten seconds",async({page})=>{
 test.setTimeout(90000); // Three ten-second outcome oracles, plus real-room setup/teardown.
 await open(page);const panel=await settings(page),header=panel.locator(":scope > .ui-dialog-header"),file=resolve(room.project,".teamup/config/settings.json");
 for(const outcome of ["unchanged","applied","refused"] as const){
  if(outcome!=="unchanged"){mkdirSync(dirname(file),{recursive:true});let original;try{original=JSON.parse(readFileSync(file,"utf8"));}catch(error){if((error as NodeJS.ErrnoException).code!=="ENOENT")throw error;original={format_version:2};}writeFileSync(file,JSON.stringify({...original,connection_timeout_ms:outcome==="applied"?92000:"broken"}));}
  // SETRELOAD ruling 2026-11-10: unchanged files have no clickable Reload.
  const reload=header.getByRole("button",{name:"Reload",exact:true});
  if(outcome==="unchanged"){await expect(reload).toBeDisabled();continue;}
  await refreshSettingsFromTabActivation(page);await expect(reload).toBeEnabled();
  const result=outcome==="applied"?"Reloaded.":"Reload refused:";
  const response=page.waitForResponse(r=>new URL(r.url()).pathname.endsWith("/api/v1/config:reload")&&r.request().method()==="POST");await header.getByRole("button",{name:"Reload",exact:true}).click();
  expect((await(await response).json()).outcome,"setup: real Reload outcome").toBe(outcome);await expect(panel).toContainText(result);const start=Date.now();
  for(const tab of await panel.getByRole("tab").all()){await tab.click();await capture(page,`P-4-${outcome}-${await tab.innerText()}`);expect.soft(await header.innerText(),`P-4 ${outcome}: header result on ${await tab.innerText()}`).toContain(result);}
  await page.waitForTimeout(Math.max(0,9000-(Date.now()-start)));expect.soft(await header.innerText(),`P-4 ${outcome}: visible before ten seconds`).toContain(result);
  await expect(panel.getByText(result,{exact:outcome!=="refused"})).toHaveCount(0,{timeout:2500});await panel.getByRole("tab",{name:"General",exact:true}).click();
 }
});
test("P-5 R-15 presence words occur only in detail while other badge words stay",async({page})=>{
 // A model-free self-run agent that really attached and disconnected supplies last-seen.
 const identity={adapter_id:"polish-scripted",adapter_version:"1",subject_namespace:"polish",subject_value:"offline-agent",display_name:"Polish offline agent",connector_protocol:1};
 const joined=await room.coreCall<{member:{id:string}}>("POST","/v1/sessions/agent:join",{...identity,idempotency_key:"polish-offline-agent"});expect(joined.status,"setup: enroll real agent").toBe(200);
 const attached=await room.coreCall<{session_handle:string}>("POST","/v1/sessions/agent",identity);expect(attached.status,"setup: real model-free agent attached").toBe(201);
 expect((await room.coreCall("DELETE","/v1/session",undefined,attached.body.session_handle)).status,"setup: real agent disconnected").toBe(204);
 // Establish the human presence before either the browser snapshot or live snapshot.
 const present=await room.coreCall<{session_handle:string}>("POST","/v1/sessions/operator",{attach_human:true,connector_protocol:1});expect(present.status).toBe(201);humanLease=present.body.session_handle;
 // Real observer credentials make the room human another member, rather than self.
 // Return the real core snapshot verbatim; no member or presence data is synthesized.
 await page.route(url=>url.pathname.endsWith("/api/v1/snapshot"),async route=>{
  const response=await room.coreCall("GET","/v1/snapshot",undefined,operator);expect(response.status,"setup: observer snapshot").toBe(200);await route.fulfill({status:response.status,json:response.body});
 });
 await open(page);const snap=await room.coreCall<{members:Array<{id:string;kind:string;display_name:string;presence:string}>}>("GET","/v1/members",undefined,operator);expect(snap.status).toBe(200);
 const human=snap.body.members.find(m=>m.kind==="human")!;expect(human,"setup: real room human").toBeTruthy();expect(human.presence).toBe("online");
 if(page.viewportSize()!.width<600)await page.getByRole("button",{name:"Members",exact:true}).click();
 const row=page.locator("#roster-panel .person").filter({has:page.getByText(human.display_name,{exact:true})});await expect(row).toHaveCount(1);await expect(row.locator(".member-presence")).toContainText("Online");
 // Clarified P-5 at dev-notes 2a348ad: non-presence words must remain.
 for(const [state,label] of [["available","Available"],["busy","Busy"],["away","Away"]] as const){
  expect((await room.coreCall("PUT","/v1/session/human-status",{state,automatic:false},humanLease)).status,"setup: real declared human status").toBe(200);
  await expect(row.locator(".person-badge"),`P-5: retain ${label}`).toHaveText(label);
  await expect(row.locator(".person-body > small > .member-presence")).toHaveText("Online");
  expect((await row.innerText()).match(/\bOnline\b/g),"P-5: Online occurs once").toHaveLength(1);
 }
 // Delivery follow-up: preserve real online agent activity badge words as well.
 const agent=page.locator("#roster-panel .person").filter({has:page.getByText(identity.display_name,{exact:true})});
 const active=await room.coreCall<{session_handle:string}>("POST","/v1/sessions/agent",identity);expect(active.status,"setup: real self-run agent reconnects").toBe(201);
 try {
  for(const [status,label] of [["idle","Idle"],["busy","Working"],["waiting","Waiting"]] as const){
   const result=await room.coreCall("PUT","/v1/session/agent-status",{status,reason:status==="waiting"?{code:"human_answer",summary:"Waiting for a human answer."}:null,observed_at:new Date().toISOString(),native_support:{start:true,queue:false,steer:false,interrupt:false}},active.body.session_handle);
   expect(result.status,"setup: real agent status publication").toBe(200);await expect(agent.locator(".person-badge"),`P-5: retain ${label}`).toHaveText(label);
   await expect(agent.locator(".member-presence")).toHaveText("Online");
  }
 } finally {expect((await room.coreCall("DELETE","/v1/session",undefined,active.body.session_handle)).status,"setup: real self-run agent closes").toBe(204);}
 const members=await room.coreCall<{members:Array<{id:string;presence:string;last_online_at:string|null}>}>("GET","/v1/members",undefined,operator);expect(members.status).toBe(200);
 const offline=members.body.members.find(m=>m.id===joined.body.member.id)!;expect(offline.presence,"setup: room confirms offline agent").toBe("offline");expect(offline.last_online_at,"setup: real last-seen timestamp").toBeTruthy();
 await expect(agent.locator(".member-presence")).toContainText("Offline · last seen");await capture(page,"P-5-offline-agent-and-preserved-person-status");
 expect.soft((await agent.innerText()).match(/\bOffline\b/g),"P-5: Offline occurs once").toHaveLength(1);
 await expect(agent.locator(".person-badge"),"P-5: presence-only badge contains no word").toHaveText("");
 await expect(agent.locator(".person-badge .ui-badge-dot"),"P-5: presence-only badge retains dot").toHaveCount(1);
});
