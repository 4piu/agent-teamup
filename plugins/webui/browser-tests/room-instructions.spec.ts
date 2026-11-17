import {test, expect, type Page} from "@playwright/test";
import AxeBuilder from "@axe-core/playwright";
const origin = () => new URL(test.info().project.use.baseURL as string).origin;
async function openSettings(page:Page,theme:string) {
  await page.addInitScript(value=>localStorage.setItem('teamup.webui.v1:["prj_browser_test","/test-launch/","theme"]',JSON.stringify(value)),theme);
  const auth=await(await page.request.get(origin()+"/test/auth")).json();
  const paired=await page.request.post(origin()+auth.public_prefix+"pair",{headers:{Origin:origin()},data:{name:"Policy test",code:auth.code}});expect(paired.ok()).toBe(true);
  await page.goto(origin()+(await paired.json()).authenticated_path);
  await expect(page.locator(".connection")).toHaveAttribute("data-state","connected");
  await page.getByRole("button",{name:"Settings",exact:true}).click();
  await page.getByRole("tab",{name:"Room",exact:true}).click();
  await expect(page.getByRole("textbox",{name:"Room instructions",exact:true})).toBeVisible();
}
// Room instructions are a text box in Settings → Room, edited in place; Save and Cancel appear once it differs.
const editor=(page:Page)=>page.locator("form.room-policy-editor");
const draft=(page:Page)=>editor(page).getByRole("textbox",{name:"Room instructions",exact:true});
async function edit(page:Page){await expect(draft(page)).toBeVisible();await draft(page).focus();await expect(draft(page)).toBeFocused();}
const save=(page:Page)=>editor(page).getByRole("button",{name:"Save",exact:true});
async function remote(page:Page,text:string,revision:number,notify=true){await page.request.post(origin()+"/test/room-instructions",{data:{value:{text,revision,author_role:"operator",author_member_id:"human_peer",updated_at:"2026-10-16T08:00:00Z"},notify}});}
async function calls(page:Page){return await(await page.request.get(origin()+"/test/room-instruction-calls")).json() as {method:string;body?:{text:string;expected_revision:number}}[];}
async function fit(page:Page){
 const dialog=editor(page);await expect(dialog).toBeVisible();
 expect(await dialog.evaluate(el=>el.scrollWidth<=el.clientWidth+1)).toBe(true);
 const box=await dialog.boundingBox();expect(box!.x).toBeGreaterThanOrEqual(0);expect(box!.x+box!.width).toBeLessThanOrEqual(page.viewportSize()!.width+1);
 const save=dialog.getByRole("button",{name:"Save",exact:true});await save.scrollIntoViewIfNeeded();await expect(save).toBeInViewport();
 // The form, the room-instructions fieldset and the whole Settings panel stay inside the viewport, however long the author or the text.
 const width=page.viewportSize()!.width;
 for(const part of [dialog,page.locator(".room-policy"),page.getByRole("dialog",{name:"Settings",exact:true})]){const at=await part.boundingBox();expect(at!.x).toBeGreaterThanOrEqual(0);expect(at!.x+at!.width).toBeLessThanOrEqual(width+1);expect(await part.evaluate(el=>el.scrollWidth<=el.clientWidth+1)).toBe(true);}
}
for(const theme of ["light","dark"]){
 test.describe(theme,()=>{
 test.beforeEach(async({page},info)=>{await page.request.post(origin()+"/test/reset");if(info.project.name==="phone")await page.setViewportSize({width:320,height:800});await openSettings(page,theme);});
 test("read, no-op, edit, explicit clear, revision zero and reload",async({page},info)=>{
  const policy=page.locator(".room-policy");await expect(policy).toContainText("Work together clearly.");
  await page.screenshot({path:info.outputPath("settings-frame.png")});
  await edit(page);await expect(save(page)).toHaveCount(0);await expect(editor(page).getByRole("button",{name:"Cancel",exact:true})).toHaveCount(0);expect((await calls(page)).filter(c=>c.method==="PUT")).toHaveLength(0);
  await edit(page);await draft(page).press("End");await draft(page).press("Enter");await expect(editor(page)).toBeVisible();expect((await calls(page)).filter(c=>c.method==="PUT")).toHaveLength(0);await draft(page).fill("All channels: preserve exact text.\n  Policy 🚀  ");await expect(save(page)).toBeVisible();await save(page).click();
  await expect(save(page)).toHaveCount(0);await expect(draft(page)).toHaveValue("All channels: preserve exact text.\n  Policy 🚀  ");await expect(policy).toContainText("Revision 2");
  expect((await calls(page)).filter(c=>c.method==="PUT").at(-1)!.body!.expected_revision).toBe(1);
  const snapshot=await(await page.request.get(origin()+"/test/snapshot")).json();expect(snapshot.instructions[0].text).toBe("Coordinate clearly.");
  await edit(page);await expect(editor(page).getByRole("button",{name:"Clear",exact:true})).toHaveCount(0);await draft(page).fill("");await expect(draft(page)).toHaveValue("");await expect(editor(page).getByRole("button",{name:"Clear",exact:true})).toHaveCount(0);expect((await calls(page)).filter(c=>c.method==="PUT")).toHaveLength(1);
  await fit(page);await save(page).click();await expect(save(page)).toHaveCount(0);await expect(draft(page)).toHaveAttribute("placeholder","Cleared");
  await page.reload();await page.getByRole("button",{name:"Settings",exact:true}).click();await page.getByRole("tab",{name:"Room",exact:true}).click();await expect(draft(page)).toHaveValue("");await expect(draft(page)).toHaveAttribute("placeholder","Cleared");
  await page.request.post(origin()+"/test/room-instructions",{data:{value:{text:"",revision:0,author_role:null,author_member_id:null,updated_at:null},notify:false}});
  await page.reload();await page.getByRole("button",{name:"Settings",exact:true}).click();await page.getByRole("tab",{name:"Room",exact:true}).click();await expect(draft(page)).toHaveAttribute("placeholder","Not yet set");await expect(policy).toContainText("Revision 0");
  await edit(page);await draft(page).fill("First human policy");await save(page).click();await expect(save(page)).toHaveCount(0);expect((await calls(page)).filter(c=>c.method==="PUT").at(-1)!.body!.expected_revision).toBe(0);
 });
 test("a remote update refreshes an unedited box and is reviewed explicitly against an edited draft",async({page},info)=>{
  const snapshot=await(await page.request.get(origin()+"/test/snapshot")).json();snapshot.members.find((m:{id:string})=>m.id==="human_peer").display_name="Remote operator "+"long-name-".repeat(20);snapshot.through_sequence++;await page.request.post(origin()+"/test/snapshot",{data:snapshot});
  await edit(page);await remote(page,"Remote early",2);
  await expect(draft(page)).toHaveValue("Remote early");await expect(editor(page).getByRole("region",{name:"Review current room instructions"})).toHaveCount(0);await expect(save(page)).toHaveCount(0);
  await draft(page).fill("My draft");await remote(page,"Remote " + "long-policy-".repeat(80),3);
  await expect(editor(page)).toContainText("Changed elsewhere. Your edit is kept. Reload to see the new value.");await expect(draft(page)).toHaveValue("My draft");
  await fit(page);
  expect(await page.locator(".room-policy").evaluate(el=>el.scrollWidth<=el.clientWidth+1)).toBe(true);await page.screenshot({path:info.outputPath("remote-long-frame.png")});
  expect((await calls(page)).filter(c=>c.method==="PUT")).toHaveLength(0);
  await expect(editor(page).getByRole("button",{name:/^(Keep mine|Use theirs)$/})).toHaveCount(0);
  await editor(page).getByRole("button",{name:"Reload",exact:true}).click();
  await expect(draft(page)).toHaveValue("Remote " + "long-policy-".repeat(80));
  await expect(page.locator(".room-policy")).toContainText("Revision 3");
  await expect(save(page)).toHaveCount(0);
  expect((await calls(page)).filter(c=>c.method==="PUT")).toHaveLength(0);

 });
 test("stale CAS shows full current state and keeps draft until user chooses",async({page},info)=>{
  await edit(page);await draft(page).fill("Mine");await remote(page,"Current authoritative state",2,false);
  await save(page).click();await expect(editor(page).getByRole("alert")).toContainText("Changed elsewhere");
  await expect(draft(page)).toHaveValue("Mine");await expect(editor(page)).toContainText("Changed elsewhere. Your edit is kept. Reload to see the new value.");await fit(page);
  await page.screenshot({path:info.outputPath("conflict-frame.png")});
  const violations=(await new AxeBuilder({page}).options({resultTypes: ["violations"]}).include(".room-policy-editor").analyze()).violations;expect(violations).toEqual([]);
  expect((await calls(page)).filter(c=>c.method==="PUT")).toHaveLength(1);
  await expect(editor(page).getByRole("button",{name:/^(Keep mine|Use theirs)$/})).toHaveCount(0);await editor(page).getByRole("button",{name:"Reload",exact:true}).click();await expect(page.locator(".room-policy")).toContainText("Revision 2");await expect(draft(page)).toHaveValue("Current authoritative state");
  await expect(save(page)).toHaveCount(0);expect((await calls(page)).filter(c=>c.method==="PUT")).toHaveLength(1);
 });
 test("byte validation preserves full draft, exact-limit Unicode saves",async({page},info)=>{
  await edit(page);await draft(page).fill("🚀".repeat(16385));await save(page).click();await expect(editor(page).getByRole("alert")).toContainText("65,536 bytes");await expect(draft(page)).toHaveValue("🚀".repeat(16385));expect((await calls(page)).filter(c=>c.method==="PUT")).toHaveLength(0);
  await fit(page);
  await draft(page).fill(" \n\t");await save(page).click();await expect(editor(page).getByRole("alert")).toContainText("whitespace");
  const valid="🚀".repeat(16384);await draft(page).fill(valid);await save(page).click();await expect(save(page)).toHaveCount(0);await edit(page);await expect(draft(page)).toHaveValue(valid);
 });
 test("ordinary member can read but has no operator editor",async({page})=>{
  const snapshot=await(await page.request.get(origin()+"/test/snapshot")).json();snapshot.caller.role="agent";snapshot.through_sequence++;
  await page.request.post(origin()+"/test/snapshot",{data:snapshot});await page.reload();await page.getByRole("button",{name:"Settings",exact:true}).click();
  const panel=page.getByRole("dialog",{name:"Settings",exact:true});await expect(panel.getByRole("tab",{name:"Room",exact:true}),"TD-7: Room is the operator's tab").toHaveCount(0);
  // Spec 5d821a6 (TD-9): General ends with the read-only instructions for a person who isn't the operator.
  await expect(panel.getByRole("tab",{name:"General",exact:true})).toHaveAttribute("aria-selected","true");
  await expect(page.locator(".room-policy")).toContainText("Work together clearly.");await expect(page.getByRole("textbox",{name:"Room instructions",exact:true})).toHaveCount(0);await expect(panel.getByRole("button",{name:"Save",exact:true})).toHaveCount(0);await expect(page.getByRole("textbox",{name:"Room instructions",exact:true})).toHaveCount(0);
 });
 test("denied saves name the owner restriction; a lost answer retries the exact edit",async({page},info)=>{
  await edit(page);await draft(page).fill("My policy");
  const routePath=(url:URL)=>url.pathname.endsWith("/api/v1/room/instructions");
  const writes:unknown[]=[];
  await page.route(routePath,async route=>{if(route.request().method()!=="PUT")return route.continue();writes.push(route.request().postDataJSON());await route.fulfill({status:403,json:{error:{code:"forbidden",message:"Operator permission required."}}});});
  await save(page).click();await expect.poll(()=>writes.length).toBe(1);
  await expect(editor(page).getByRole("alert")).toHaveText("Only the room's owner can change instructions.");
  await expect(editor(page).getByRole("button",{name:"Retry",exact:true})).toHaveCount(0);
  await fit(page);
  await page.unroute(routePath);
  await page.route(routePath,async route=>{if(route.request().method()!=="PUT")return route.continue();writes.push(route.request().postDataJSON());await route.abort("failed");});
  await save(page).click();await expect.poll(()=>writes.length).toBe(2);
  await expect(editor(page).getByRole("alert")).toHaveText("The request may have reached Teamup, but its response was lost.");
  await expect(draft(page)).toHaveValue("My policy");
  await expect(editor(page).getByRole("button",{name:/^(Keep mine|Use theirs|Check saved instructions)$/})).toHaveCount(0);
  await editor(page).getByRole("button",{name:"Retry",exact:true}).click();await expect.poll(()=>writes.length).toBe(3);
  expect(writes).toEqual(Array.from({length:3},()=>({expected_revision:1,text:"My policy"})));
  await expect(draft(page)).toHaveValue("My policy");
 });
 });
}
