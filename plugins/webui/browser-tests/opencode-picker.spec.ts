import {openPaired} from "./auth-helpers";
import {expect,test,type APIRequestContext,type Locator,type Page} from "@playwright/test";
import {readFileSync} from "node:fs";
import {dirname,join} from "node:path";
import {fileURLToPath} from "node:url";
// P6-1 tests capability rendering only; native OpenCode remains P6-3.
const mock=`http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT??4179}`;
const catalog=JSON.parse(readFileSync(join(dirname(fileURLToPath(import.meta.url)),"opencode-catalog.json"),"utf8")) as {models:Array<{model:string;reasoning_efforts:string[]}>};
async function addOpenCode(page:Page,request:APIRequestContext){
 await openPaired(page);await expect(page.locator(".connection")).toHaveAttribute("data-state","connected");
 const {hosts}=await(await request.get(`${mock}/test/room/api/v1/hosts`)).json();const host=hosts[0];const adapter=host.report.adapters.find((a:{adapter:string})=>a.adapter==="opencode-service");adapter.models=catalog.models.map(m=>({model:m.model,efforts:m.reasoning_efforts}));adapter.default_model=catalog.models[0].model;adapter.default_effort=null;await request.post(`${mock}/test/hosts`,{data:{hosts}});
 if(page.viewportSize()!.width<640)await page.getByRole("button",{name:"Members",exact:true}).click();await page.getByRole("button",{name:"Add agent",exact:true}).click();await page.getByRole("menuitem", {name:"Create agent", exact:true}).click();const dialog=page.getByRole("dialog",{name:"Create agent",exact:true});await dialog.getByRole("combobox",{name:"Template",exact:true}).selectOption("opencode");await expect(dialog.getByText("App: OpenCode",{exact:true})).toBeVisible();await expect(model(dialog)).toBeVisible();await dialog.getByRole("textbox",{name:"Name",exact:true}).fill("OpenCode catalog");return dialog;
}
const model=(dialog:Locator)=>dialog.getByRole("combobox",{name:"Model",exact:true});
const offered=(dialog:Locator)=>model(dialog).locator('option:not([value=""])').evaluateAll(options=>options.map(option=>(option as HTMLOptionElement).value));
const posts=async(request:APIRequestContext)=>(await(await request.get(`${mock}/test/worker-posts`)).json()).posts;
test.beforeEach(async({request})=>{await request.post(`${mock}/test/reset`);await request.post(`${mock}/test/seed-demo`);});
test.afterAll(async({request})=>{await request.post(`${mock}/test/reset`);});
test("P6 R-15/R-46: every reported model is offered with distinct provider-qualified IDs",async({page,request})=>{
 const dialog=await addOpenCode(page,request);const ids=await offered(dialog);expect([...ids].sort()).toEqual(catalog.models.map(m=>m.model).sort());for(const id of ["opencode/kimi-k3","opencode-go/kimi-k3"])await expect(model(dialog).locator(`option[value="${id}"]`)).toHaveCount(1);
});
test("P6 R-46: chosen provider-qualified model is exactly the admitted value",async({page,request})=>{
 const dialog=await addOpenCode(page,request);await model(dialog).selectOption("opencode-go/kimi-k3");await expect(model(dialog)).toHaveValue("opencode-go/kimi-k3");await dialog.getByRole("combobox",{name:"Effort",exact:true}).selectOption("max");await dialog.getByRole("button",{name:"Create",exact:true}).click();await expect.poll(async()=>(await posts(request)).length).toBe(1);expect((await posts(request))[0]).toMatchObject({kind:"create",args:{template:"opencode",model:"opencode-go/kimi-k3",effort:"max"}});
});
test("P6 R-46: efforts follow the selected model and require a listed choice",async({page,request})=>{
 const dialog=await addOpenCode(page,request),effort=dialog.getByRole("combobox",{name:"Effort",exact:true});await model(dialog).selectOption("opencode/deepseek-v4.1-flash-free");await expect(effort).toBeVisible();await expect(effort).toHaveValue("");expect((await effort.locator("option").allInnerTexts()).slice(1)).toEqual(catalog.models.find(m=>m.model==="opencode/deepseek-v4.1-flash-free")!.reasoning_efforts);await expect(effort.locator("option").first()).toHaveText("Choose effort");await expect(dialog.getByRole("button",{name:"Create",exact:true})).toBeDisabled();
 await model(dialog).selectOption("opencode/mimo-v2.6-flash-free");await expect(effort).toBeVisible();await expect(effort).toBeDisabled();await expect(effort.locator("option")).toHaveText(["Not offered by this model"]);await model(dialog).selectOption("opencode/kimi-k3");await effort.selectOption("high");await model(dialog).selectOption("opencode-go/kimi-k3");await expect(effort).toHaveValue("");const texts=await effort.locator("option").allInnerTexts();expect(texts[0]).toBe("Choose effort");expect(texts.slice(1)).toEqual(["max"]);await expect(dialog).not.toContainText(/not supported|unsupported/i);await expect(dialog.getByRole("button",{name:"Create",exact:true})).toBeDisabled();expect(await posts(request)).toHaveLength(0);await effort.selectOption("max");await dialog.getByRole("button",{name:"Create",exact:true}).click();await expect.poll(async()=>(await posts(request)).length).toBe(1);expect((await posts(request))[0].args).toMatchObject({template:"opencode",model:"opencode-go/kimi-k3",effort:"max"});expect((await posts(request))[0].args).not.toHaveProperty("reasoning_effort");
});
test("P6 R-46: a model without levels keeps disabled Effort and sends null",async({page,request})=>{
 const dialog=await addOpenCode(page,request);await model(dialog).selectOption("opencode/mimo-v2.6-flash-free");const effort=dialog.getByRole("combobox",{name:"Effort",exact:true});await expect(effort).toBeVisible();await expect(effort).toBeDisabled();await expect(effort.locator("option")).toHaveText(["Not offered by this model"]);await dialog.getByRole("button",{name:"Create",exact:true}).click();await expect.poll(async()=>(await posts(request)).length).toBe(1);expect((await posts(request))[0].args).toMatchObject({model:"opencode/mimo-v2.6-flash-free",effort:null});
});
test("P6 R-46: plain labels fit and every native-select model remains reachable",async({page,request})=>{
 const dialog=await addOpenCode(page,request);await expect(dialog).not.toContainText(/harness|opencode-service|catalog|unsupported|reasoning_effort|model_selection|availability/i);expect(await dialog.evaluate(e=>e.scrollWidth-e.clientWidth)).toBeLessThanOrEqual(0);expect((await dialog.boundingBox())!.width).toBeLessThanOrEqual(page.viewportSize()!.width);const last=catalog.models.at(-1)!.model;await model(dialog).selectOption(last);await expect(model(dialog)).toHaveValue(last);await expect(model(dialog)).toBeInViewport();
});
