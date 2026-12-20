import {expectComposerText} from "./composer-editor-helpers";
import {openSettings as openRoomSettings} from "./phone-controls";
import {cardEdit} from "./member-card-helpers";
import {expect,test,type Page,type Locator} from "./csp-test";
import {dirname,resolve} from "node:path";
import {fileURLToPath} from "node:url";
import {RealBrowserRoom} from "./room-connection-real-fixture";
import {messageAction} from "./message-actions";
import {chooseRecipient,clearDefaultRecipients} from "./composer-helpers";
import {pairFromTerminal} from "./auth-helpers";
const root=resolve(dirname(fileURLToPath(import.meta.url)),"..");
let room:RealBrowserRoom;
let operator:string;
const changes="Change it with: teamup config set display_name <name>";
test.beforeEach(async({},info)=>{
 room=new RealBrowserRoom(`next-${info.project.name}-${info.testId.replace(/[^a-zA-Z0-9_-]/g,"_")}`,root);
 await room.start(root);
 const op=await room.coreCall<{session_handle:string}>("POST","/v1/sessions/operator",{attach_human:true,connector_protocol:1});
 expect(op.status,"setup: real operator").toBe(201);operator=op.body.session_handle;
});
test.afterEach(async()=>{if(operator&&room?.roomID)await room.coreCall("DELETE","/v1/session",undefined,operator);operator="";if(room)await room.cleanup();});
async function open(page:Page,entry=room.launchURL,output=()=>room.browserOutput){
 await pairFromTerminal(page,entry,output);await expect(page.locator(".connection"),"setup: real paired page connected").toHaveAttribute("data-state","connected");
}
async function target(){
 const joined=await room.coreCall<{outcome:string;member:{id:string;revision:number;display_name:string;avatar_family:string|null;avatar_seed:string|null}}>("POST","/v1/sessions/agent:join",{
  adapter_id:"draft-and-running-settings-scripted",adapter_version:"1",subject_namespace:"draft-and-running-settings",subject_value:"avatar-target",display_name:"Avatar target",idempotency_key:"draft-and-running-settings-avatar-target",connector_protocol:1});
 expect(joined.status,"setup: model-free enrollment").toBe(200);expect(joined.body.outcome).toBe("enrolled");return joined.body.member;
}
async function edit(page:Page,name="Avatar target"){
 const toggle=page.getByRole("button",{name:"Members",exact:true});if(page.viewportSize()!.width<600&&await toggle.getAttribute("aria-expanded")!=="true")await toggle.click();
 await cardEdit(page,name,"Edit details");
 const dialog=page.getByRole("dialog",{name:`Edit ${name}`,exact:true});await expect(dialog,"setup: real member form").toBeVisible();return page.getByRole("dialog").filter({has:page.getByRole("group",{name:"Picture",exact:true})});
}
async function choose(dialog:Locator){const picture=dialog.getByRole("radio",{name:"Picture 3",exact:true});const src=await picture.evaluate(input=>input.closest("label")!.querySelector("img")!.src);await picture.check();return src;}
function writes(page:Page,id:string){const result:unknown[]=[];page.on("request",r=>{if(new URL(r.url()).pathname.endsWith(`/api/v1/members/${id}`)&&r.method()==="PATCH")result.push(r.postDataJSON());});return result;}
async function member(id:string){const r=await room.coreCall<any>("GET",`/v1/members/${id}`,undefined,operator);expect(r.status,"setup/readback: member").toBe(200);return r.body;}
async function seedReply(){
 const m=await target();const snapshot=await room.coreCall<{channels:Array<{id:string}>}>("GET","/v1/snapshot",undefined,operator);expect(snapshot.status).toBe(200);
 const sent=await room.coreCall<any>("POST","/v1/messages",{channel_id:snapshot.body.channels[0].id,recipient_member_ids:[m.id],priority:"normal",content:{format:"text/plain",text:"Reply target kept across loss"}},operator,{"Idempotency-Key":"draft-and-running-settings-reply-target"});expect(sent.status,"setup: real reply target").toBe(201);return m;
}
async function draft(page:Page){
 const row=page.locator('[data-message-id]').filter({hasText:"Reply target kept across loss"});await expect(row,"setup: real reply target visible").toHaveCount(1);await messageAction(page,row,"Reply");
 await clearDefaultRecipients(page);await chooseRecipient(page,{label:"Avatar target"});
 const text=page.getByRole("textbox",{name:"Message",exact:true});await text.fill("Kept draft before loss");
 await page.getByRole("combobox",{name:"Priority",exact:true}).selectOption("urgent");
 await page.getByLabel("Choose attachments",{exact:true}).setInputFiles({name:"kept.txt",mimeType:"text/plain",buffer:Buffer.from("kept")});
 const form=page.locator("form").filter({has:text});await expect(form).toHaveCount(1);await expect(page.getByRole("button",{name:"Send message",exact:true}),"setup: complete eligible draft can send before loss").toBeEnabled();
 return {text,form};
}
async function retained(form:Locator){await expect(form).toContainText("kept.txt");await expect(form.locator(".composer-reply")).toContainText("Reply target kept across loss");await expect(form.locator(".recipient-chips")).toContainText("Avatar target");await expect(form.getByRole("combobox",{name:"Priority",exact:true})).toHaveValue("urgent");}
test("Connection loss keeps editable draft and blocks click, Enter and submit until recovery",async({page},info)=>{
 await seedReply();const fault=await room.protocolMismatchLauncher(false);
 try{
  await open(page,fault.launchURL,fault.output);const {text,form}=await draft(page);const before=await form.innerText();
  const sends:string[]=[];page.on("request",r=>{if(r.method()==="POST"&&new URL(r.url()).pathname.endsWith("/api/v1/messages"))sends.push(r.url());});
  fault.dropEvents();await expect(page.getByText("Lost the live connection. Reconnecting…",{exact:true})).toBeVisible({timeout:1000});
  await expect(text).toBeEditable();await text.fill("Kept draft edited during loss");
  await expect(page.getByRole("button",{name:"Send message",exact:true})).toBeDisabled();
  await expect(page.getByText("Not connected. Your message will be ready to send when the connection is back.",{exact:true})).toBeVisible({timeout:1000});
  await text.press("Control+Enter");await form.evaluate(node=>node.dispatchEvent(new Event("submit",{bubbles:true,cancelable:true})));
  expect(sends).toEqual([]);await expectComposerText(text, "Kept draft edited during loss");await retained(form);
  fault.restoreEvents();await expect(page.locator(".connection")).toHaveAttribute("data-state","connected",{timeout:11000});
  await expectComposerText(text, "Kept draft edited during loss");await retained(form);await expect(page.getByRole("button",{name:"Send message",exact:true})).toBeEnabled();expect(sends).toEqual([]);
  await info.attach("draft-retention.json",{body:JSON.stringify({stage:"room and page",before,sends}),contentType:"application/json"});
 }finally{await fault.close();}
});
for(const code of ["teamup_updated","replaced","room_too_old"] as const){
 test(`${code} keeps the room draft read-only and only Reload acts`,async({page})=>{
  await seedReply();const fault=await room.protocolMismatchLauncher(false);
  try{
   await open(page,fault.launchURL,fault.output);const {text,form}=await draft(page);
   if(code==="replaced"){
    let intercepted=0;
    // Inject only the real room's final wire event. Lifecycle event production is integration coverage, not fabricated here.
    await page.route(url => url.pathname.endsWith("/api/v1/events"),route=>{intercepted++;return route.fulfill({status:200,contentType:"text/event-stream",body:'event: connection.closed\ndata: {"type":"connection.closed","reason":"replaced"}\n\n'});});
    fault.dropEvents();
    await expect.poll(()=>intercepted,{timeout:15000}).toBe(1);
   }else{if(code==="teamup_updated")fault.refuseProtocol();else fault.refuseRoomProtocol();room.stopRoom();room.startRoom();}
   const banner=code==="teamup_updated"?"Teamup was updated. Reload this page.":code==="replaced"?"This tab was replaced by a newer one.":"Update Teamup to continue.";
   await expect(page.getByText(banner,{exact:true}),"setup: existing terminal banner reached").toBeVisible({timeout:15000});
   await expect(text).toHaveAttribute("aria-readonly","true");await expect(text).not.toBeEditable();await expectComposerText(text, "Kept draft before loss");await retained(form);
   await text.evaluate(node=>{const e=new ClipboardEvent("paste",{bubbles:true,cancelable:true,clipboardData:new DataTransfer()});e.clipboardData?.setData("text/plain","must not insert");node.dispatchEvent(e);});
   await text.press("Shift+Enter");await expectComposerText(text, "Kept draft before loss");
   const enabled=await form.getByRole("button").evaluateAll(nodes=>nodes.filter(n=>!(n as HTMLButtonElement).disabled).map(n=>n.getAttribute("aria-label")??n.textContent));
   expect(enabled.filter(name => name !== "Preview kept.txt"),
    "no room-composer draft-changing actions in a terminal state").toEqual([]);
   await expect(form.getByRole("combobox",{name:"Priority",exact:true})).toBeDisabled();
   await expect(form.getByLabel("Choose attachments",{exact:true})).toBeDisabled();
   const preview = form.getByRole("button",{name:"Preview kept.txt",exact:true});
   await expect(preview).toBeEnabled();
   await preview.click();
   const viewer = page.getByRole("dialog",{name:"kept.txt",exact:true});
   await expect(viewer.getByText("kept",{exact:true})).toBeVisible();
   await page.keyboard.press("Escape");
   await expect(viewer).toHaveCount(0);
   await expectComposerText(text, "Kept draft before loss");
   await expect(text).not.toBeEditable();
   await retained(form);
   await expect(page.getByRole("button",{name:"Reload",exact:true})).toBeVisible();
  }finally{await fault.close();}
 });
}
test("running room name appears in the header and not in General",async({page})=>{
 room.teamup("config","set","display_name","Running settings fixture name");room.stopRoom();room.startRoom();
 // Restart invalidates handles, so read the operator control with a fresh handle.
 const op=await room.coreCall<{session_handle:string}>("POST","/v1/sessions/operator",{attach_human:false,connector_protocol:1});expect(op.status).toBe(201);operator=op.body.session_handle;
 const current=await room.coreCall<{entries:Array<{key:string;running:unknown}>}>("GET","/v1/config",undefined,operator);expect(current.status,"setup: running display name").toBe(200);expect(current.body.entries.find(e=>e.key==="display_name")?.running).toBe("Running settings fixture name");
 await open(page);await openRoomSettings(page);const panel=page.getByRole("dialog",{name:"Settings",exact:true});
 await expect(panel.getByText(changes,{exact:true})).toHaveCount(0);await expect(panel.getByRole("group",{name:"Room name",exact:true})).toHaveCount(0);
 await expect(page.getByRole("heading",{level:1,includeHidden:true})).toHaveText("Running settings fixture name");
});
test("avatar uses one revision PATCH, persists and reloads on a second tab",async({page,context})=>{
 const m=await target();await open(page);const dialog=await edit(page);const src=await choose(dialog);const sent=writes(page,m.id);
 await dialog.getByRole("button",{name:"Save",exact:true}).click();await expect(dialog).toHaveCount(0);
 expect(sent).toHaveLength(1);expect(sent[0]).toMatchObject({expected_revision:m.revision,avatar_family:"robots",avatar_seed:expect.any(String)});const saved=await member(m.id);expect(saved).toMatchObject({avatar_family:"robots",avatar_seed:(sent[0] as any).avatar_seed});
 const peer=await context.newPage();await peer.goto(page.url());await expect(peer.locator(".connection")).toHaveAttribute("data-state","connected");await peer.reload();
 const toggle=peer.getByRole("button",{name:"Members",exact:true});if(peer.viewportSize()!.width<600)await toggle.click();
 await expect(peer.locator("#roster-panel .person").filter({hasText:"Avatar target"}).locator("img.member-avatar")).toHaveAttribute("src",src);
});
test("name, description and picture commit together in one PATCH",async({page})=>{
 const m=await target();await open(page);const dialog=await edit(page);await choose(dialog);await dialog.getByRole("textbox",{name:"Name",exact:true}).fill("Combined draft");await dialog.getByRole("textbox",{name:"Description",exact:true}).fill("Combined description");const sent=writes(page,m.id);
 await dialog.getByRole("button",{name:"Save",exact:true}).click();await expect(dialog).toHaveCount(0);
 expect(sent).toEqual([{expected_revision:m.revision,display_name:"Combined draft",description:"Combined description",avatar_family:"robots",avatar_seed:expect.any(String)}]);
 const saved=await member(m.id);expect(saved).toMatchObject({display_name:"Combined draft",description:"Combined description",avatar_family:"robots",avatar_seed:(sent[0] as any).avatar_seed,revision:m.revision+1});
});
test("a 409 keeps every draft with the member review action",async({page})=>{
 const m=await target();await open(page);const dialog=await edit(page);const src=await choose(dialog);await dialog.getByRole("textbox",{name:"Name",exact:true}).fill("Kept name");await dialog.getByRole("textbox",{name:"Description",exact:true}).fill("Kept description");
 const sent=writes(page,m.id);let hit=0;await page.route(url=>url.pathname.endsWith(`/api/v1/members/${m.id}`),async route=>{
  if(route.request().method()==="PATCH"&&hit++===0){const r=await room.coreCall("PATCH",`/v1/members/${m.id}`,{expected_revision:m.revision,display_name:"Other name",description:"Other description",avatar_seed:"other-seed"},operator);expect(r.status,"setup: concurrent real member revision").toBe(200);}await route.continue();
 });
 const refused=page.waitForResponse(r=>new URL(r.url()).pathname.endsWith(`/api/v1/members/${m.id}`)&&r.request().method()==="PATCH"&&r.status()===409);
 await dialog.getByRole("button",{name:"Save",exact:true}).click();await refused;
 expect(sent[0]).toEqual({expected_revision:m.revision,display_name:"Kept name",description:"Kept description",avatar_family:"robots",avatar_seed:expect.any(String)});
 await expect(dialog.getByRole("textbox",{name:"Name",exact:true})).toHaveValue("Kept name");await expect(dialog.getByRole("textbox",{name:"Description",exact:true})).toHaveValue("Kept description");
 await expect.poll(()=>dialog.locator('.picture-field input:checked').evaluate(n=>n.closest("label")!.querySelector("img")!.src)).toBe(src);
 await expect(dialog).toContainText("Someone changed this member while you were editing. Current name: Other name; current description: Other description. Your draft is kept.");
 await expect(dialog.getByText(/Someone changed this picture/)).toHaveCount(0);await expect(dialog.getByRole("button",{name:"Save",exact:true})).toBeDisabled();
 await dialog.getByRole("button",{name:"Keep my draft over the current values",exact:true}).click();await dialog.getByRole("button",{name:"Save",exact:true}).click();await expect(dialog).toHaveCount(0);
 expect(sent).toHaveLength(2);expect((sent[1] as any).expected_revision).toBe(m.revision+1);expect(await member(m.id)).toMatchObject({display_name:"Kept name",description:"Kept description",avatar_seed:(sent[1] as any).avatar_seed});
});
test("default picture clears both fields and restores Robots artwork",async({page})=>{
 const m=await target();const seed=await room.coreCall("PATCH",`/v1/members/${m.id}`,{expected_revision:m.revision,avatar_seed:"chosen-seed"},operator);expect(seed.status).toBe(200);
 await open(page);const dialog=await edit(page);const defaultPicture=dialog.getByRole("radio",{name:"Default picture",exact:true});await defaultPicture.check();const sent=writes(page,m.id);
 await dialog.getByRole("button",{name:"Save",exact:true}).click();await expect(dialog).toHaveCount(0);expect(sent).toEqual([{expected_revision:m.revision+1,avatar_family:"",avatar_seed:""}]);expect(await member(m.id)).toMatchObject({avatar_family:null,avatar_seed:null});
});

test("an avatar-only draft requires review of a newer member revision",async({page})=>{
 const m=await target();await open(page);const dialog=await edit(page);const src=await choose(dialog);const sent=writes(page,m.id);
 const changed=await room.coreCall("PATCH",`/v1/members/${m.id}`,{expected_revision:m.revision,description:"Changed elsewhere",avatar_seed:"newer-seed"},operator);expect(changed.status,"setup: newer real member document").toBe(200);
 await expect(dialog).toContainText("Someone changed this member while you were editing.");await expect(dialog.getByRole("button",{name:"Save",exact:true})).toBeDisabled();
 await expect.poll(()=>dialog.locator('.picture-field input:checked').evaluate(n=>n.closest("label")!.querySelector("img")!.src)).toBe(src);expect(sent).toEqual([]);
 await dialog.getByRole("button",{name:"Keep my draft over the current values",exact:true}).click();await dialog.getByRole("button",{name:"Save",exact:true}).click();await expect(dialog).toHaveCount(0);
 expect(sent).toHaveLength(1);expect(sent[0]).toMatchObject({expected_revision:m.revision+1,avatar_seed:expect.any(String)});
});
