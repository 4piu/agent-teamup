import {seedDemoWorker} from "./worker-preconditions";
// Alice 3fffafb, R-46 (msg_20mgwacebxjmbq12th04r6mktc): Name/Description alert rows
// stay mounted when empty. Error oracles target nonempty alerts and retain strict uniqueness.
import {openPaired} from "./auth-helpers";
import AxeBuilder from "@axe-core/playwright";
import {expect, test, type APIRequestContext, type Locator, type Page} from "@playwright/test";
// P6 R-11/R-46: drive the actual dialogs and inspect the shared HTTP ingress
// ledger. Successful commands close; pending/unknown requests stay frozen.
const mock = `http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}`;
type Step = {kind:string; state?:string; result_text?:string; hold?:boolean; lose?:boolean};
async function load(page: Page) {
  await openPaired(page); await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
  if (page.viewportSize()!.width < 640) await page.getByRole("button", {name:"Members", exact:true}).click();
}
const script = (request:APIRequestContext, steps:Step[]) => request.post(`${mock}/test/worker-script`, {data:steps});
const posts = async (request:APIRequestContext, kind="create") => ((await (await request.get(`${mock}/test/worker-posts`)).json()).posts as Array<{kind:string; args:Record<string,unknown>; idempotency_key:string; command_id:string; reply:string}>).filter(post => post.kind === kind);
// Keep the predecessor's two independent ingress/admission counts.
async function commands(request:APIRequestContext) {
  const snapshot = await (await request.get(`${mock}/test/snapshot`)).json();
  const members = snapshot.members.filter((member:{kind:string}) => member.kind === "agent");
  const pages = await Promise.all(members.map(async (member:{id:string}) => (await (await request.get(`${mock}/test/room/api/v1/workers/${member.id}/commands?limit=100`)).json()).items));
  return pages.flat().filter((command:{kind:string}) => command.kind === "create");
}
async function addAgent(page:Page) {
  await page.getByRole("button", {name:"Add agent", exact:true}).click();await page.getByRole("menuitem", {name:"Create agent", exact:true}).click();
  const dialog = page.getByRole("dialog", {name:"Create agent", exact:true});
  await expect(dialog.getByRole("combobox", {name:"Template", exact:true})).toHaveValue("claude");
  return dialog;
}
async function start(dialog:Locator, name:string) {
  await dialog.getByRole("textbox", {name:"Name", exact:true}).fill(name);
  await dialog.getByRole("button", {name:"Create", exact:true}).click();
}
const entry = (dialog:Locator) => ["Template", "Model", "Effort"].map(name => dialog.getByRole("combobox", {name,exact:true})).concat(["Folder", "Name", "Description"].map(name => dialog.getByRole("textbox", {name,exact:true})));
async function expectFrozen(dialog:Locator) {
  for (const control of entry(dialog)) await expect(control).toBeDisabled();
  await expect(dialog.getByRole("button", {name:"Cancel", exact:true})).toBeEnabled();
  await expect(dialog.getByRole("button", {name:"Add another", exact:true})).toHaveCount(0);
  await expect(dialog.getByRole("button", {name:"Create", exact:true})).toBeDisabled();
}
async function tryToChange(page:Page, dialog:Locator, request:APIRequestContext, uncertain=false) {
  const controls = entry(dialog), values = () => Promise.all(controls.map(control => control.inputValue()));
  const before = await values(), sentBefore = {posts:await posts(request),commands:await commands(request)};
  for (const control of controls) {
    await control.click({force:true}); await page.keyboard.press("ArrowDown"); await page.keyboard.type("changed");
    expect(await control.evaluate((element:HTMLElement) => {element.focus(); return document.activeElement === element;})).toBe(false);
  }
  // R-11: an explicit submit after a lost reply is the permitted same-key retry.
  if (!uncertain) await dialog.locator("form").evaluate((form:HTMLFormElement) => form.requestSubmit());
  await page.waitForTimeout(300);
  expect(await values()).toEqual(before); expect({posts:await posts(request),commands:await commands(request)}).toEqual(sentBefore);
}
async function closeWithEnter(page:Page, dialog:Locator, request:APIRequestContext, count:number, admitted=count) {
  const before = await posts(request);
  await dialog.getByRole("button", {name:"Cancel", exact:true}).focus(); await page.keyboard.press("Enter");
  await expect(dialog).toHaveCount(0); await page.waitForTimeout(300);
  expect(await posts(request)).toHaveLength(count); expect(await commands(request)).toHaveLength(admitted); expect(await posts(request)).toEqual(before);
}
async function finish(request:APIRequestContext, kind="create") {
  const latest = (await posts(request,kind)).at(-1)!;
  await request.post(`${mock}/test/finish-command`, {data:{command_id:latest.command_id,state:"done"}});
}
const failure = "Claude Code is not installed";
const unknown = "The result is unknown; check the agent's card in People before trying again.";
test.beforeEach(async ({request}) => {await request.post(`${mock}/test/reset`); await request.post(`${mock}/test/seed-demo`); await script(request,[]);});
test.afterAll(async ({request}) => {await request.post(`${mock}/test/reset`);});

test("P6 R-11/R-46: delayed admission freezes every control and sends one command", async ({page,request}) => {
  await script(request,[{kind:"create",hold:true}]); await load(page); const dialog = await addAgent(page); await start(dialog,"first agent");
  await expect.poll(async () => (await (await request.get(`${mock}/test/held-commands`)).json()).held).toBe(1);
  await expectFrozen(dialog); await tryToChange(page,dialog,request);
  await request.post(`${mock}/test/release-held-command`);
  await expect(dialog.getByRole("status").filter({hasText:"Waiting for the host"})).toContainText("Creating first agent…");
  const sent = await posts(request); expect(sent).toHaveLength(1); expect(sent[0].args).toMatchObject({template:"claude",display_name:"first agent"});
  await finish(request); await expect(dialog).toHaveCount(0); expect(await posts(request)).toHaveLength(1);
  await expect(page.locator("#roster-panel .person").filter({hasText:"first agent"})).toBeVisible();
});

test("P6 R-46: success closes and reopening starts a fresh entry without sending", async ({page,request}) => {
  await script(request,[{kind:"create",state:"done"},{kind:"create",state:"done"}]); await load(page);
  let dialog = await addAgent(page); await start(dialog,"one"); await expect(dialog).toHaveCount(0);
  dialog = await addAgent(page);
  const name = dialog.getByRole("textbox", {name:"Name",exact:true}); await expect(name).toHaveValue("");
  await expect(dialog.getByRole("combobox", {name:"Template",exact:true})).toHaveValue("claude");
  for (const control of [dialog.getByRole("combobox", {name:"Template",exact:true}),name]) await expect(control).toBeEnabled();
  await page.waitForTimeout(500); expect(await posts(request)).toHaveLength(1); await expect(dialog.getByRole("button", {name:"Cancel",exact:true})).toBeVisible();
  await start(dialog,"two"); await expect(dialog).toHaveCount(0);
  expect((await posts(request)).map(post => post.args.display_name)).toEqual(["one","two"]);
});

test("P6 R-46: failure shows its exact reason, unlocks kept fields and deliberate retry sends one new command", async ({page,request}) => {
  await script(request,[{kind:"create",state:"failed",result_text:failure},{kind:"create",state:"done"}]); await load(page);
  const dialog = await addAgent(page); await dialog.getByRole("textbox", {name:"Description",exact:true}).fill("kept description"); await start(dialog,"first");
  await expect(dialog.getByRole("alert").filter({hasText:/\S/})).toHaveText(failure);
  await expect(dialog.getByRole("alert").filter({hasText:/\S/})).toHaveAttribute("data-tone","error");
  for (const control of [dialog.getByRole("combobox", {name:"Template",exact:true}),dialog.getByRole("textbox", {name:"Name",exact:true})]) await expect(control).toBeEnabled();
  await expect(dialog.getByRole("button", {name:"Cancel",exact:true})).toBeVisible();
  await expect(dialog.getByRole("textbox", {name:"Name",exact:true})).toHaveValue("first");
  await expect(dialog.getByRole("textbox", {name:"Description",exact:true})).toHaveValue("kept description");
  await page.waitForTimeout(500); expect(await posts(request)).toHaveLength(1);
  await start(dialog,"second"); await expect(dialog).toHaveCount(0);
  expect((await posts(request)).map(post => post.args.display_name)).toEqual(["first","second"]);
});

test("P6 R-46: cancelling a failure sends nothing; reopening requires a deliberate new entry", async ({page,request}) => {
  await script(request,[{kind:"create",state:"failed",result_text:failure},{kind:"create",state:"done"}]); await load(page);
  let dialog = await addAgent(page); await start(dialog,"kept name"); await expect(dialog.getByRole("alert").filter({hasText:/\S/})).toHaveText(failure);
  await expect(dialog.getByRole("button", {name:"Dismiss error",exact:true})).toHaveCount(0);
  await closeWithEnter(page,dialog,request,1); dialog = await addAgent(page);
  await expect(dialog.getByRole("textbox", {name:"Name",exact:true})).toHaveValue("");
  await start(dialog,"kept name"); await expect(dialog).toHaveCount(0);
  expect((await posts(request)).map(post => post.args.display_name)).toEqual(["kept name","kept name"]);
});

test("P6 R-46: pending add stays frozen until done with no duplicate", async ({page,request}) => {
  await load(page); const dialog = await addAgent(page); await start(dialog,"pending");
  await expect(dialog.getByRole("status").filter({hasText:"Waiting for the host"})).toContainText("Creating pending…"); await expectFrozen(dialog); await tryToChange(page,dialog,request);
  await finish(request); await expect(dialog).toHaveCount(0); expect(await posts(request)).toHaveLength(1);
});

test("P6 R-10/R-46: unknown outcome stays frozen with no Add another or duplicate", async ({page,request}) => {
  await script(request,[{kind:"create",state:"unknown",result_text:unknown}]); await load(page);
  const dialog = await addAgent(page); await start(dialog,"unknown");
  await expect(dialog.getByRole("alert").filter({hasText:/\S/})).toHaveText(unknown);
  await expect(dialog.getByRole("alert").filter({hasText:/\S/})).toHaveClass(/result-unknown/);
  await expect(dialog.getByRole("button", {name:"Dismiss error",exact:true})).toHaveCount(0);
  await expectFrozen(dialog); await tryToChange(page,dialog,request); await page.waitForTimeout(500);
  expect(await posts(request)).toHaveLength(1); await closeWithEnter(page,dialog,request,1);
});

test("P6 R-11: lost admission stays frozen and explicit retry repeats the same request and key", async ({page,request}) => {
  await script(request,[{kind:"create",lose:true}]); await load(page);
  const failed:string[]=[]; page.on("requestfailed", req => {if (new URL(req.url()).pathname.endsWith("/api/v1/workers")) failed.push(req.failure()?.errorText ?? "failed");});
  const dialog = await addAgent(page); await start(dialog,"lost");
  const retry = dialog.getByRole("button", {name:"Retry the same change",exact:true}); await expect(retry).toBeVisible();
  for (const control of entry(dialog)) await expect(control).toBeDisabled();
  await tryToChange(page,dialog,request,true); await page.waitForTimeout(800);
  await expect(dialog.getByRole("alert").filter({hasText:/\S/})).toBeVisible();
  const sent = await posts(request);
  test.info().annotations.push({type:"create POSTs received",description:JSON.stringify(sent)},{type:"browser request failures",description:JSON.stringify(failed)});
  expect(sent).toHaveLength(1); expect(sent[0]).toMatchObject({reply:"truncated"});
  expect(await commands(request)).toHaveLength(1);
  expect(sent[0].idempotency_key).toBeTruthy(); expect(sent[0].command_id).toBeTruthy(); expect(failed.length).toBeGreaterThanOrEqual(1);
  await retry.click(); await expect.poll(async () => (await posts(request)).length).toBe(2);
  const retried = await posts(request); expect(retried[1].args).toEqual(retried[0].args); expect(retried[1].idempotency_key).toBe(retried[0].idempotency_key); expect(retried[1].command_id).toBe(retried[0].command_id);
  await closeWithEnter(page,dialog,request,2,1);
});

async function changeModel(page:Page) {
  await page.locator("#roster-panel .person").filter({hasText:"opencode-worker a1b2c3"}).getByRole("button", {name:"Actions for opencode-worker a1b2c3"}).click();
  await page.getByRole("menuitem", {name:"Change model",exact:true}).click();
  return page.getByRole("dialog", {name:"Change opencode-worker a1b2c3's model",exact:true});
}
// Explicit service-backed model-list refresh/retry/dismiss is retired. Its
// surviving cache property is in applied-model; command error properties follow.
test("P6 R-27/R-46: failed model command retries deliberately and cancelling sends nothing", async ({page,request}) => {
  await seedDemoWorker(page, "mem_worker1", "idle");
  await script(request,[{kind:"change_model",state:"failed",result_text:"The app didn't confirm the change."},{kind:"change_model",state:"failed",result_text:"offline"}]);
  await load(page); const dialog = await changeModel(page);
  await dialog.getByRole("button", {name:"Change model",exact:true}).click();
  await expect(dialog.getByRole("alert")).toContainText("The app didn't confirm the change.");
  const before = (await posts(request,"change_model")).length;
  await dialog.getByRole("button", {name:"Change model",exact:true}).click();
  await expect(dialog.getByRole("alert")).toContainText("offline");
  expect(await posts(request,"change_model")).toHaveLength(before+1);
  await dialog.getByRole("button", {name:"Cancel",exact:true}).click(); await page.waitForTimeout(800);
  expect(await posts(request,"change_model")).toHaveLength(before+1);
});

test("P6 R-46: repeated model failures retain exact text and narrow error geometry", async ({page,request}, info) => {
  await seedDemoWorker(page, "mem_worker1", "idle");
  test.skip(info.project.name !== "desktop", "one project captures both narrow widths");
  await script(request,[{kind:"change_model",state:"failed",result_text:"catalog unavailable"},{kind:"change_model",state:"failed",result_text:"catalog unavailable"}]);
  await load(page); const dialog = await changeModel(page); await dialog.getByRole("button", {name:"Change model",exact:true}).click();
  const alert = dialog.getByRole("alert"); await expect(alert).toContainText("catalog unavailable"); const firstError = await alert.innerText();
  await expect(dialog.getByRole("combobox", {name:"Model",exact:true})).toBeEnabled();
  for (const colorScheme of ["light","dark"] as const) {
    await page.emulateMedia({colorScheme});
    for (const width of [390,320]) {
      await page.setViewportSize({width,height:760});
      const retry = await dialog.getByRole("button", {name:"Change model",exact:true}).boundingBox(), cancel = await dialog.getByRole("button", {name:"Cancel",exact:true}).boundingBox();
      expect(retry && cancel, `${colorScheme} ${width}px`).toBeTruthy();
      expect(Math.abs((retry!.y+retry!.height/2)-(cancel!.y+cancel!.height/2)), `${colorScheme} ${width}px`).toBeLessThan(4);
      expect((await new AxeBuilder({page}).options({resultTypes: ["violations"]}).include(".ui-dialog").analyze()).violations).toEqual([]);

    }
  }
  expect(await posts(request,"change_model")).toHaveLength(1);
  await dialog.getByRole("button", {name:"Change model",exact:true}).click(); await expect(alert).toHaveText(firstError);
  expect(await posts(request,"change_model")).toHaveLength(2);
});

test("P6 R-46: model command actions stay on one row at 390 and 320px without clipping reason", async ({page,request}) => {
  await seedDemoWorker(page, "mem_worker1", "idle");
  await script(request,[{kind:"change_model",state:"failed",result_text:"this worker's app cannot change models"}]);
  await page.setViewportSize({width:390,height:760}); await load(page); const dialog = await changeModel(page);
  await dialog.getByRole("button", {name:"Change model",exact:true}).click(); await expect(dialog.getByRole("alert")).toContainText("this worker's app cannot change models");
  for (const width of [390,320]) {
    await page.setViewportSize({width,height:760});
    const retry = await dialog.getByRole("button", {name:"Change model",exact:true}).boundingBox(), cancel = await dialog.getByRole("button", {name:"Cancel",exact:true}).boundingBox();
    const reason = dialog.getByRole("alert"); expect(retry && cancel && await reason.boundingBox(),`${width}px`).toBeTruthy();
    expect(Math.abs((retry!.y+retry!.height/2)-(cancel!.y+cancel!.height/2)),`${width}px`).toBeLessThan(4);
    expect(retry!.x,`${width}px`).toBeGreaterThan(cancel!.x);
    expect(await reason.evaluate(p => p.scrollWidth <= p.clientWidth+1),`${width}px`).toBe(true);
  }
});

for (const colorScheme of ["light","dark"] as const) for (const width of [undefined,320] as const) {
  test(`P6 R-46: result states in ${colorScheme}${width ? ` at ${width}px` : ""} pass axe and are captured`, async ({page,request},info) => {
  await seedDemoWorker(page, "mem_worker1", "idle");
    test.skip(width===320 && info.project.name!=="phone", "320px captured once in phone project");
    await page.emulateMedia({colorScheme}); if(width) await page.setViewportSize({width,height:760});
    const shoot = async (dialog:Locator, name:string) => {
      expect((await new AxeBuilder({page}).options({resultTypes: ["violations"]}).include(".ui-dialog").withTags(["wcag2a","wcag2aa","wcag21a","wcag21aa","wcag22aa"]).analyze()).violations,name).toEqual([]);
      await dialog.screenshot({path:info.outputPath(`${name}-${colorScheme}-${width??info.project.name}.png`)});
      await page.screenshot({path:info.outputPath(`${name}-${colorScheme}-${width??info.project.name}-full.png`)});
    };
    await script(request,[{kind:"create",state:"failed",result_text:failure},{kind:"create",state:"unknown",result_text:unknown},{kind:"create"},{kind:"change_model",state:"failed",result_text:"this worker's app cannot change models"}]);
    await load(page); let dialog = await addAgent(page); await start(dialog,"A long agent name that needs to fit inside the dialog without ov");
    await expect(dialog.getByRole("alert").filter({hasText:/\S/})).toHaveText(failure); await shoot(dialog,"create-failed");
    await dialog.getByRole("button", {name:"Create",exact:true}).click(); await expect(dialog.getByRole("alert").filter({hasText:/\S/})).toHaveText(unknown); await shoot(dialog,"create-unknown");
    await dialog.getByRole("button", {name:"Cancel",exact:true}).click(); dialog = await addAgent(page); await start(dialog,"Reviewer");
    await expect(dialog.getByRole("status").filter({hasText:"Waiting for the host"})).toContainText("Creating Reviewer…"); await shoot(dialog,"create-pending"); await finish(request); await expect(dialog).toHaveCount(0);
    dialog = await changeModel(page); await dialog.getByRole("button", {name:"Change model",exact:true}).click();
    await expect(dialog.getByRole("alert")).toContainText("this worker's app cannot change models"); await shoot(dialog,"model-command-failed");
  });
}
