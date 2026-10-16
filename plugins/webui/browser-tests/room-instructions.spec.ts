import {test, expect, type Page} from "@playwright/test";
import AxeBuilder from "@axe-core/playwright";
const origin = () => new URL(test.info().project.use.baseURL as string).origin;
async function openSettings(page:Page,theme:string) {
  await page.addInitScript(value=>localStorage.setItem("teamup.webui.theme",value),theme);
  const auth=await(await page.request.get(origin()+"/test/auth")).json();
  const paired=await page.request.post(origin()+auth.public_prefix+"pair",{headers:{Origin:origin()},data:{name:"Policy test",code:auth.code}});expect(paired.ok()).toBe(true);
  await page.goto(origin()+(await paired.json()).authenticated_path);
  await page.getByRole("button",{name:"Settings",exact:true}).click();
  await expect(page.getByRole("button",{name:"Edit room instructions",exact:true})).toBeVisible();
}
const editor=(page:Page)=>page.getByRole("dialog",{name:"Room instructions",exact:true});
const draft=(page:Page)=>editor(page).getByRole("textbox",{name:"Room instructions",exact:true});
async function edit(page:Page){await page.getByRole("button",{name:"Edit room instructions",exact:true}).click();await expect(draft(page)).toBeFocused();}
async function remote(page:Page,text:string,revision:number,notify=true){await page.request.post(origin()+"/test/room-instructions",{data:{value:{text,revision,author_role:"operator",author_member_id:"human_peer",updated_at:"2026-10-16T08:00:00Z"},notify}});}
async function calls(page:Page){return await(await page.request.get(origin()+"/test/room-instruction-calls")).json() as {method:string;body?:{text:string;expected_revision:number}}[];}
async function fit(page:Page){
 const dialog=editor(page);await expect(dialog).toBeVisible();
 expect(await dialog.evaluate(el=>el.scrollWidth<=el.clientWidth+1)).toBe(true);
 const box=await dialog.boundingBox();expect(box!.x).toBeGreaterThanOrEqual(0);expect(box!.x+box!.width).toBeLessThanOrEqual(page.viewportSize()!.width+1);
 const save=dialog.getByRole("button",{name:"Save",exact:true});await expect(save).toBeInViewport();
}
for(const theme of ["light","dark"]){
 test.describe(theme,()=>{
 test.beforeEach(async({page},info)=>{await page.request.post(origin()+"/test/reset");if(info.project.name==="phone")await page.setViewportSize({width:320,height:800});await openSettings(page,theme);});
 test("read, no-op, edit, explicit clear, revision zero and reload",async({page},info)=>{
  const policy=page.locator("fieldset.room-policy");await expect(policy).toContainText("Work together clearly.");
  await policy.screenshot({path:info.outputPath("default.png")});await page.screenshot({path:info.outputPath("settings-frame.png")});
  await edit(page);await editor(page).getByRole("button",{name:"Save",exact:true}).click();expect((await calls(page)).filter(c=>c.method==="PUT")).toHaveLength(0);
  await edit(page);await draft(page).press("End");await draft(page).press("Enter");await expect(editor(page)).toBeVisible();expect((await calls(page)).filter(c=>c.method==="PUT")).toHaveLength(0);await draft(page).fill("All channels: preserve exact text.\n  Policy 🚀  ");await editor(page).getByRole("button",{name:"Save",exact:true}).click();
  await expect(editor(page)).not.toBeVisible();await expect(policy).toContainText("Policy 🚀");await expect(policy).toContainText("Revision 2");
  const snapshot=await(await page.request.get(origin()+"/test/snapshot")).json();expect(snapshot.instructions[0].text).toBe("Coordinate clearly.");
  await edit(page);await editor(page).getByRole("button",{name:"Clear",exact:true}).click();await expect(draft(page)).toHaveValue("");expect((await calls(page)).filter(c=>c.method==="PUT")).toHaveLength(1);
  await fit(page);await editor(page).screenshot({path:info.outputPath("clear-draft.png")});await editor(page).getByRole("button",{name:"Save",exact:true}).click();await expect(policy).toContainText("Cleared");
  await page.reload();await page.getByRole("button",{name:"Settings",exact:true}).click();await expect(policy).toContainText("Revision 3");await expect(policy).toContainText("Cleared");
  await page.request.post(origin()+"/test/room-instructions",{data:{value:{text:"",revision:0,author_role:null,author_member_id:null,updated_at:null},notify:false}});
  await page.reload();await page.getByRole("button",{name:"Settings",exact:true}).click();await expect(policy).toContainText("Not yet set");await policy.screenshot({path:info.outputPath("uninitialized.png")});
  await edit(page);await draft(page).fill("First human policy");await editor(page).getByRole("button",{name:"Save",exact:true}).click();await expect(policy).toContainText("Revision 1");
 });
 test("remote update retains unchanged and dirty draft with explicit review",async({page},info)=>{
  const snapshot=await(await page.request.get(origin()+"/test/snapshot")).json();snapshot.members.find((m:{id:string})=>m.id==="human_peer").display_name="Remote operator "+"long-name-".repeat(20);snapshot.through_sequence++;await page.request.post(origin()+"/test/snapshot",{data:snapshot});
  await edit(page);await remote(page,"Remote " + "long-policy-".repeat(80),2);
  await expect(editor(page).getByRole("region",{name:"Review current room instructions"})).toBeVisible();await expect(draft(page)).toHaveValue("Work together clearly.");await expect(draft(page)).toBeFocused();
  await draft(page).fill("My draft");await fit(page);
  expect(await page.locator("fieldset.room-policy").evaluate(el=>el.scrollWidth<=el.clientWidth+1)).toBe(true);await editor(page).screenshot({path:info.outputPath("remote-long.png")});await page.screenshot({path:info.outputPath("remote-long-frame.png")});
  expect((await calls(page)).filter(c=>c.method==="PUT")).toHaveLength(0);
  await editor(page).getByRole("button",{name:"Keep my draft",exact:true}).click();await expect(draft(page)).toHaveValue("My draft");
  await editor(page).getByRole("button",{name:"Save",exact:true}).click();await expect(editor(page)).not.toBeVisible();
  const writes=(await calls(page)).filter(c=>c.method==="PUT");expect(writes[0].body).toEqual({expected_revision:2,text:"My draft"});
  await expect(page.getByText("Changed elsewhere",{exact:true})).not.toBeVisible();
 });
 test("stale CAS shows full current state and keeps draft until user chooses",async({page},info)=>{
  await edit(page);await draft(page).fill("Mine");await remote(page,"Current authoritative state",2,false);
  await editor(page).getByRole("button",{name:"Save",exact:true}).click();await expect(editor(page).getByRole("status")).toContainText("Changed elsewhere");
  await expect(draft(page)).toHaveValue("Mine");await expect(editor(page)).toContainText("Current authoritative state");await fit(page);
  await editor(page).screenshot({path:info.outputPath("conflict.png")});await page.screenshot({path:info.outputPath("conflict-frame.png")});
  const violations=(await new AxeBuilder({page}).include(".room-policy-dialog").analyze()).violations;expect(violations).toEqual([]);
  expect((await calls(page)).filter(c=>c.method==="PUT")).toHaveLength(1);
  await editor(page).getByRole("button",{name:"Use current",exact:true}).click();await expect(draft(page)).toHaveValue("Current authoritative state");
  await editor(page).getByRole("button",{name:"Save",exact:true}).click();await expect(editor(page)).not.toBeVisible();expect((await calls(page)).filter(c=>c.method==="PUT")).toHaveLength(1);
 });
 test("byte validation preserves full draft, exact-limit Unicode saves",async({page},info)=>{
  await edit(page);await draft(page).fill("🚀".repeat(16385));await editor(page).getByRole("button",{name:"Save",exact:true}).click();await expect(editor(page).getByRole("alert")).toContainText("65,536 bytes");await expect(draft(page)).toHaveValue("🚀".repeat(16385));expect((await calls(page)).filter(c=>c.method==="PUT")).toHaveLength(0);
  await fit(page);await editor(page).screenshot({path:info.outputPath("byte-error.png")});
  await draft(page).fill(" \n\t");await editor(page).getByRole("button",{name:"Save",exact:true}).click();await expect(editor(page).getByRole("alert")).toContainText("whitespace");
  const valid="🚀".repeat(16384);await draft(page).fill(valid);await editor(page).getByRole("button",{name:"Save",exact:true}).click();await expect(editor(page)).not.toBeVisible();await edit(page);await expect(draft(page)).toHaveValue(valid);
 });
 test("ordinary member can read but has no operator editor",async({page})=>{
  const snapshot=await(await page.request.get(origin()+"/test/snapshot")).json();snapshot.caller.role="agent";snapshot.through_sequence++;
  await page.request.post(origin()+"/test/snapshot",{data:snapshot});await page.reload();await page.getByRole("button",{name:"Settings",exact:true}).click();
  await expect(page.locator("fieldset.room-policy")).toContainText("Work together clearly.");await expect(page.getByRole("button",{name:"Edit room instructions",exact:true})).not.toBeVisible();
 });
 test("denied and uncertain saves stay visible without retry",async({page},info)=>{
  await edit(page);await draft(page).fill("My policy");let writes=0;
  await page.route("**/api/v1/room/instructions",async route=>{if(route.request().method()!=="PUT")return route.continue();writes++;await route.fulfill({status:403,contentType:"application/json",body:JSON.stringify({error:{message:"Operator permission required."}})});});
  await editor(page).getByRole("button",{name:"Save",exact:true}).click();await expect(editor(page).getByRole("alert")).toContainText("Operator permission");await fit(page);await editor(page).screenshot({path:info.outputPath("denied.png")});expect(writes).toBe(1);
  await page.unroute("**/api/v1/room/instructions");await page.route("**/api/v1/room/instructions",async route=>{if(route.request().method()!=="PUT")return route.continue();writes++;await route.abort("failed");});
  await editor(page).getByRole("button",{name:"Save",exact:true}).click();await expect(editor(page).getByRole("alert")).toContainText("unknown");await expect(draft(page)).toHaveValue("My policy");await expect(editor(page).getByRole("button",{name:"Save",exact:true})).toBeDisabled();expect(writes).toBe(2);
  await expect(editor(page).getByRole("button",{name:"Keep my draft",exact:true})).toBeDisabled();
  await editor(page).getByRole("button",{name:"Refresh",exact:true}).click();await expect(editor(page).getByRole("button",{name:"Keep my draft",exact:true})).toBeEnabled();
  await editor(page).getByRole("button",{name:"Keep my draft",exact:true}).click();await expect(draft(page)).toHaveValue("My policy");expect(writes).toBe(2);
 });
 });
}
