import {expect, test, type Page, type Locator} from "./csp-test";
import {dirname, resolve} from "node:path";
import {fileURLToPath} from "node:url";
import {WorkerBrowserRoom} from "./worker-card-states-real-fixture";
import {cardEdit, openMemberCard, personRow} from "./member-card-helpers";

// Real core, committed shipping assets, model-free protocol host; no native app.
const plugin=resolve(dirname(fileURLToPath(import.meta.url)),"..");
const codex="codex-app-server",claude="claude-stream-json";
const labels=["Start","Stop","Stop current task","Clear conversation","Compact","Change model","Change auto-compact limit"];
let room:WorkerBrowserRoom,serial=0;
test.beforeAll(async({},info)=>{test.setTimeout(180000);room=new WorkerBrowserRoom(`worker-actions-${info.project.name}-${info.workerIndex}`,plugin);await room.setup(plugin);});
test.beforeEach(async()=>{await room.resetOffers();});
test.afterAll(async()=>{if(room)await room.cleanup();});
const select=(dialog:Locator,label:string)=>dialog.getByRole("combobox",{name:label,exact:true});
const field=(dialog:Locator,label:string)=>dialog.getByRole("textbox",{name:label,exact:true});
const fact=(page:Page,card:Locator,label:string)=>card.locator(".fact").filter({has:page.locator("dt",{hasText:new RegExp(`^${label}$`)})});
async function worker(page:Page,adapter=codex,patch:Record<string,unknown>={}) {
 const name=`Action worker ${++serial}`,created=await room.create(name,false,adapter);
 await room.report(created.member_id,{adapter,model:adapter===codex?"gpt-5.6":room.model,...patch});
 await room.load(page);return {...created,name};
}
let lastMenuFor="";
async function openMenu(page:Page,name:string) {
 lastMenuFor=name;
 const row=personRow(page,name);await row.hover();await row.getByRole("button",{name:`Actions for ${name}`,exact:true}).click();
 const menu=page.getByRole("menu");await expect(menu).toBeVisible();return menu;
}
// the menu holds the Run actions; Change model and Change auto-compact limit are the card's ✎ now.
// `expected` keeps the old combined list: its Change entries are checked as ✎ on the card, in the same order.
async function exactActions(menu:Locator,expected:string[]) {
 const edits=["Change model","Change auto-compact limit"],page=menu.page();
 await expect.poll(async()=>(await menu.getByRole("menuitem").allTextContents()).map(x=>x.trim()).filter(x=>labels.includes(x))).toEqual(expected.filter(x=>!edits.includes(x)));
 for(const label of edits)await expect(menu.getByRole("menuitem",{name:label,exact:true})).toHaveCount(0);
 await page.keyboard.press("Escape");
 const card=await openMemberCard(page,personRow(page,lastMenuFor));
 await expect.poll(async()=>(await card.getByRole("button").allTextContents()).length>=0&&(await Promise.all(edits.map(async label=>await card.getByRole("button",{name:label==="Change model"?/^Model: /:/^Auto-compact: /}).count()>0?label:""))).filter(Boolean)).toEqual(expected.filter(x=>edits.includes(x)));
 await page.keyboard.press("Escape");await expect(card).toHaveCount(0);
 const row=personRow(page,lastMenuFor);await row.hover();await row.getByRole("button",{name:`Actions for ${lastMenuFor}`,exact:true}).click();await expect(page.getByRole("menu")).toBeVisible();
}
async function choose(page:Page,name:string,label:string) {
 if(label.startsWith("Change ")){await cardEdit(page,name,label as "Change model"|"Change auto-compact limit");return page.locator("dialog[open][data-open]");}
 const menu=await openMenu(page,name);await menu.getByRole("menuitem",{name:label,exact:true}).click();
 return page.locator("dialog[open][data-open]");
}
async function add(page:Page,mode:"create"|"add_existing",template="w3codex") {
 await room.load(page);await page.getByRole("button",{name:"Add agent",exact:true}).click();
 const title=mode==="create"?"Create agent":"Add existing conversation";
 await page.getByRole("menuitem",{name:title,exact:true}).click();
 const dialog=page.getByRole("dialog",{name:title,exact:true});
 await expect(select(dialog,"Template").locator(`option[value="${template}"]`)).toHaveCount(1);
 await select(dialog,"Template").selectOption(template);
 await field(dialog,"Name").fill(`Action worker form ${++serial}`);
 if(mode==="add_existing")await select(dialog,"Conversation").selectOption(`existing-${template==="w3codex"?codex:claude}`);
 return dialog;
}
async function submit(page:Page,dialog:Locator,button:string,member?:string) {
 const path=member?`/workers/${member}/commands`:"/workers";
 const response=page.waitForResponse(r=>r.request().method()==="POST"&&new URL(r.url()).pathname.endsWith(path));
 await dialog.getByRole("button",{name:button,exact:true}).click();
 const admitted=await response;expect(admitted.status()).toBe(201);
 return {input:admitted.request().postDataJSON(),body:await admitted.json()};
}
async function defaultChoice(dialog:Locator) {
 await expect(select(dialog,"Auto-compact").locator("option:checked")).toHaveText("At Codex's default");
 await expect(field(dialog,"Compact at (tokens)")).toBeVisible();await expect(field(dialog,"Compact at (tokens)")).toBeDisabled();await expect(field(dialog,"Compact at (tokens)")).toHaveValue("");
}
async function setLimit(dialog:Locator,value:string) {
 await select(dialog,"Auto-compact").selectOption({label:"At a set limit"});
 const input=field(dialog,"Compact at (tokens)");await expect(input).toHaveAttribute("type","text");await expect(input).toHaveAttribute("inputmode","numeric");await input.fill(value);
}

test("Codex idle actions in exact order",async({page})=>{
 const {name}=await worker(page);await exactActions(await openMenu(page,name),["Stop","Clear conversation","Compact","Change model","Change auto-compact limit"]);
});
test("Claude idle omits Compact",async({page})=>{
 const {name}=await worker(page,claude);await exactActions(await openMenu(page,name),["Stop","Clear conversation","Change model","Change auto-compact limit"]);
});
test("Codex busy Stop current task cancel and exact command; Claude omits it",async({page})=>{
 // both adapters offer change_model; busy status does not remove it.
 for(const adapter of [codex,claude])expect(room.offers.find(offer=>offer.adapter===adapter)?.capabilities.change_model).toBe(true);
 const {name,member_id}=await worker(page,codex,{sub_state:"busy"});
 await exactActions(await openMenu(page,name),["Stop current task","Stop","Change model","Change auto-compact limit"]);
 await page.getByRole("menuitem",{name:"Stop current task",exact:true}).click();
 let dialog=page.getByRole("dialog",{name:`Stop current task for ${name}?`,exact:true});
 await expect(dialog.getByText("Codex stops what it's doing now. The conversation is kept.",{exact:true})).toBeVisible();
 const before=await room.history(member_id);const posts:unknown[]=[];
 page.on("request",r=>{if(r.method()==="POST"&&new URL(r.url()).pathname.endsWith(`/workers/${member_id}/commands`))posts.push(r.postDataJSON());});
 await dialog.getByRole("button",{name:"Cancel",exact:true}).click();await expect(dialog).toHaveCount(0);
 expect(posts).toEqual([]);expect(await room.history(member_id)).toEqual(before);
 dialog=await choose(page,name,"Stop current task");const sent=await submit(page,dialog,"Stop current task",member_id);
 expect(sent.input).toEqual({kind:"stop_task",args:{},idempotency_key:expect.any(String)});
 await room.finish(sent.body.command_id);await expect(dialog).toHaveCount(0);
 const other=await room.create(`Action worker Claude busy ${++serial}`);await room.report(other.member_id,{sub_state:"busy"});
 await exactActions(await openMenu(page,`Action worker Claude busy ${serial}`),["Stop","Change model","Change auto-compact limit"]);
 // removing the adapter offer removes Change model for both busy workers.
 await page.keyboard.press("Escape");
 await room.setOffers(room.offers.map(offer=>({...offer,capabilities:{...offer.capabilities,change_model:false}})));
 await room.load(page);
 await exactActions(await openMenu(page,name),["Stop current task","Stop","Change auto-compact limit"]);
 await page.keyboard.press("Escape");
 await exactActions(await openMenu(page,`Action worker Claude busy ${serial}`),["Stop","Change auto-compact limit"]);

});
test("Compact title, body, cancel and exact command",async({page})=>{
 const {name,member_id}=await worker(page);let dialog=await choose(page,name,"Compact");
 await expect(dialog).toHaveAccessibleName(`Compact ${name}'s conversation?`);
 await expect(dialog.getByText("Codex shortens it to save space.",{exact:true})).toBeVisible();
 const before=await room.history(member_id);const posts:unknown[]=[];
 page.on("request",r=>{if(r.method()==="POST"&&new URL(r.url()).pathname.endsWith(`/workers/${member_id}/commands`))posts.push(r.postDataJSON());});
 await dialog.getByRole("button",{name:"Cancel",exact:true}).click();await expect(dialog).toHaveCount(0);expect(posts).toEqual([]);expect(await room.history(member_id)).toEqual(before);
 dialog=await choose(page,name,"Compact");const sent=await submit(page,dialog,"Compact",member_id);
 expect(sent.input).toEqual({kind:"compact",args:{},idempotency_key:expect.any(String)});
 await room.finish(sent.body.command_id);await expect(dialog).toHaveCount(0);
});
for(const mode of ["create","add_existing"] as const)for(const value of ["auto",200000] as const)
test(`${mode} sends ${value} with default preselection`,async({page})=>{
 const dialog=await add(page,mode);await defaultChoice(dialog);
 const preceding=select(dialog,mode==="create"?"Effort":"Conversation");
 expect(await preceding.evaluate((node,other)=>Boolean(node.compareDocumentPosition(other as Node)&Node.DOCUMENT_POSITION_FOLLOWING),await select(dialog,"Auto-compact").elementHandle())).toBe(true);
 if(value!=="auto")await setLimit(dialog,String(value));
 const sent=await submit(page,dialog,mode==="create"?"Create":"Add");
 expect(sent.input.kind).toBe(mode);expect(sent.input.args.autocompact).toBe(value);
 expect(sent.input.args.template).toBe("w3codex");
 if(mode==="add_existing")expect(sent.input.args).toMatchObject({adapter:codex,conversation:`existing-${codex}`});
 await room.finish(sent.body.command.command_id);await expect(dialog).toHaveCount(0);
 // Release the fixed offered conversation before the next case reuses it.
 if(mode==="add_existing") {
  const removal=await room.command(sent.body.member_id,"remove",{conversation:"keep"});
  await room.finish(removal.command_id);
 }
});
for(const mode of ["create","add_existing"] as const)
test(`${mode} rejects each invalid limit without a command`,async({page})=>{
 const dialog=await add(page,mode),posts:unknown[]=[];
 page.on("request",r=>{if(r.method()==="POST"&&new URL(r.url()).pathname.endsWith("/workers"))posts.push(r.postDataJSON());});
 for(const value of ["99999","1000001","abc",""]) {
  await setLimit(dialog,value);await expect(dialog.getByRole("button",{name:mode==="create"?"Create":"Add",exact:true})).toBeDisabled();
  await expect(dialog.getByRole("alert").filter({hasText:"Enter 100,000 to 1,000,000 tokens."})).toHaveText("Enter 100,000 to 1,000,000 tokens.");
 }
 expect(posts).toEqual([]);
});
for(const mode of ["create","add_existing"] as const)
test(`${mode} without a range has no field and sends auto`,async({page})=>{
 await room.setOffers(room.offers.map(offer=>{const copy={...offer};if(copy.adapter===codex)delete copy.autocompact;return copy;}));
 const dialog=await add(page,mode);await expect(select(dialog,"Auto-compact")).toBeDisabled();await expect(select(dialog,"Auto-compact").locator("option:checked")).toHaveText("Not offered by Codex");await expect(field(dialog,"Compact at (tokens)")).toBeVisible();await expect(field(dialog,"Compact at (tokens)")).toBeDisabled();await expect(field(dialog,"Compact at (tokens)")).toHaveValue("");
 const sent=await submit(page,dialog,mode==="create"?"Create":"Add");expect(sent.input.args.autocompact).toBe("auto");
 await room.finish(sent.body.command.command_id);await expect(dialog).toHaveCount(0);
 // Release the fixed offered conversation before the next case reuses it.
 if(mode==="add_existing") {
  const removal=await room.command(sent.body.member_id,"remove",{conversation:"keep"});
  await room.finish(removal.command_id);
 }
});
for(const value of [200000,"auto",null] as const)
test(`card auto-compact fact for ${value}`,async({page})=>{
 const {name}=await worker(page,codex,{autocompact:value,...(value===null?{state:"stopped",sub_state:null}:{})});
 const card=await room.card(page,name),row=fact(page,card,"Auto-compact");
 if(value===null)await expect(row).toContainText("Not reported"); // offered ✎ with no value shows Not reported
 else {
  await expect(row).toHaveText(`Auto-compact${value==="auto"?"default":"200k tokens"}`);
  await expect(fact(page,card,"Model").locator("xpath=following-sibling::*[1]")).toContainText("Auto-compact");
 }
});
for(const value of [null,"auto",300000] as const)for(const outcome of ["done","refused"] as const)
test(`prefill ${value}, ${outcome}, stopped also offers limit`,async({page})=>{
 const {name,member_id}=await worker(page,codex,{autocompact:value,...(value===null?{state:"stopped",sub_state:null}:{})});
 const dialog=await choose(page,name,"Change auto-compact limit");await expect(dialog).toHaveAccessibleName(`Change ${name}'s auto-compact limit`);
 await expect(dialog.getByText("Applies when the agent next starts.",{exact:true})).toBeVisible();
 const choice=select(dialog,"Auto-compact"),button=dialog.getByRole("button",{name:"Change limit",exact:true});
 if(value===null){await expect(choice.locator("option:checked")).toHaveText("Choose");await expect(choice.locator("option:checked")).toHaveJSProperty("disabled",true);await expect(button).toBeDisabled();}
 else if(value==="auto"){await defaultChoice(dialog);await expect(button).toBeEnabled();}
 else {await expect(choice.locator("option:checked")).toHaveText("At a set limit");await expect(field(dialog,"Compact at (tokens)")).toHaveValue("300000");}
 await setLimit(dialog,"200000");const sent=await submit(page,dialog,"Change limit",member_id);
 expect(sent.input).toEqual({kind:"change_autocompact",args:{autocompact:200000},idempotency_key:expect.any(String)});
 const refusal="The auto-compact limit for Codex must be between 300000 and 1000000 tokens.";
 if(outcome==="refused")await room.setOffers(room.offers.map(offer=>({...offer,autocompact:{min:300000,max:1000000}})));
 await room.finish(sent.body.command_id,outcome,outcome==="refused"?refusal:"");
 if(outcome==="done")await expect(dialog).toHaveCount(0);
 else {await expect(dialog.getByRole("alert").filter({hasText:refusal})).toHaveText(refusal);await expect(dialog).toBeVisible();}
});
for(const mode of ["create","add_existing"] as const)for(const mixed of [false,true])
test(`${mode} unavailable Codex, mixed=${mixed}, live recovery`,async({page})=>{
 const reason="Couldn't read Codex's models. Try again in a moment.";
 const available=room.offers;
 room.templates(!mixed);
 await room.setOffers(available.map(offer=>offer.adapter===codex?{...offer,available:false,models:[],candidates:[],default_model:null,default_effort:null,unavailable_reason:reason}:offer));
 await room.load(page);await page.getByRole("button",{name:"Add agent",exact:true}).click();
 const title=mode==="create"?"Create agent":"Add existing conversation";await page.getByRole("menuitem",{name:title,exact:true}).click();
 const dialog=page.getByRole("dialog",{name:title,exact:true}),picker=select(dialog,"Template");
 const status=dialog.getByRole("status"),codexChoice=picker.locator('option[value="w3codex"]');
 await expect(status).toBeEmpty();
 await expect(picker).toBeEnabled();
 await expect(picker.locator("option")).toHaveText([mixed?"w3":"Choose a template",`w3codex · ${reason}`]);
 await expect(codexChoice).toHaveJSProperty("disabled",true);
 await expect(picker).toHaveValue(mixed?"w3":"");
 if(mixed)await expect(picker.locator("option:checked")).toHaveJSProperty("disabled",false);
 else {
  await expect(picker.locator("option:checked")).toHaveJSProperty("disabled",true);
  await expect(dialog.getByRole("button",{name:mode==="create"?"Create":"Add",exact:true})).toBeDisabled();
 }
 await field(dialog,"Name").fill("Retained while recovering");
 const refresh=page.waitForResponse(r=>r.request().method()==="GET"&&new URL(r.url()).pathname.endsWith("/hosts"));
 await room.setOffers(available);await refresh;
 await expect(dialog).toBeVisible();
 await expect(codexChoice).toHaveText("w3codex");
 await expect(codexChoice).toHaveJSProperty("disabled",false);
 await expect(status).toBeEmpty();
 await expect(field(dialog,"Name")).toHaveValue("Retained while recovering");
});
