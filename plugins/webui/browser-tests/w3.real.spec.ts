import {expect, test, type Page, type Locator} from "./csp-test";
import {dirname, resolve} from "node:path";
import {fileURLToPath} from "node:url";
import {W3Room} from "./w3-real-fixture";
import {personRow, closeMemberCard} from "./member-card-helpers";
import {failure} from "./w1w2-helpers";

const plugin=resolve(dirname(fileURLToPath(import.meta.url)),"..");
let room: W3Room;
test.beforeAll(async({},info)=>{test.setTimeout(180000);room=new W3Room(`w3-${info.project.name}-${info.workerIndex}`,plugin);await room.setup(plugin);});
test.afterAll(async()=>{if(room)await room.cleanup();});
const fact=(card:Locator,label:string)=>card.locator(".fact").filter({has:card.page().locator("dt",{hasText:new RegExp(`^${label}$`)})});
const chips=(card:Locator)=>card.locator(".member-card-chips");
const workerLabels=["Start","Stop","Clear conversation","Compact","Stop current task"]; // WU-10: Change model is the card's ✎ now
async function menu(page:Page,name:string,expected:string[]) {
  const row=personRow(page,name);await row.hover();await row.getByRole("button",{name:`Actions for ${name}`,exact:true}).click();
  // Menu mounting is asynchronous; assert readiness before the exact action set,
  // including the empty-worker-actions case. Preserve order and every action.
  const opened=page.getByRole("menu");await expect(opened).toBeVisible();
  await expect.poll(async()=> (await opened.getByRole("menuitem").allTextContents())
    .filter(label=>workerLabels.includes(label.trim())).map(x=>x.trim())).toEqual(expected.filter(x=>x!=="Change model"));
  await page.keyboard.press("Escape");
}
async function reported(page:Page,name:string,patch:Record<string,unknown>={}) {
  const created=await room.create(name);await room.report(created.member_id,patch);await room.load(page);return created;
}
async function openedHistory(page:Page,name:string) {
  // WU-6/WU-8: the card's Commands button opens the panel on its Commands tab; the history is that tab's list.
  const card=await room.card(page,name);await card.getByRole("button",{name:"Conversation",exact:true}).click();await page.getByRole("tab",{name:"Actions",exact:true}).click();
  const panel=page.getByRole("dialog",{name,exact:true});await expect(panel.getByRole("tab",{name:"Actions"})).toHaveAttribute("aria-selected","true");return panel;
}
async function resultHint(page:Page,member:string,outcome:string,text:string,result?:unknown) {
  // Observe the real pending read before making the terminal hint: the page
  // must have a previous value, rather than mistaking initial load for a result.
  const read=page.waitForResponse(r=>new URL(r.url()).pathname.endsWith(`/workers/${member}/commands`)&&new URL(r.url()).searchParams.get("limit")==="1");
  const command=await room.command(member);const response=await read;
  expect((await response.json()).items[0]).toMatchObject({command_id:command.command_id,state:"pending"});
  await room.finish(command.command_id,outcome,text,result);return command;
}
async function lastsTenSeconds(page:Page,alert:Locator) {
  const shown=Date.now();await expect(alert).toBeVisible();
  // Both sides of the ±1 s boundary; a toast that vanishes immediately fails.
  await page.waitForTimeout(8900);await expect(alert).toBeVisible();
  await expect(alert).toHaveCount(0,{timeout:2100});
  expect(Date.now()-shown).toBeGreaterThanOrEqual(9000);expect(Date.now()-shown).toBeLessThanOrEqual(11000);
}

test("W3-1 R-18: Creating row, card and pending age",async({page})=>{
 const name="W3 Creating",created=await room.create(name,true);await room.load(page);
 expect((await room.coreCall<any>("GET",`/v1/members/${created.member_id}`,undefined,room.operator)).body.worker).toBeNull();
 await expect(personRow(page,name).locator(".person-badge")).toHaveText("Creating…");
 const card=await room.card(page,name);await expect(chips(card).getByText("Creating…",{exact:true})).toBeVisible();
 await expect(card).toContainText(`Creating ${name}…`);await expect(card).toContainText(/Waiting for the agent manager · .+/);
});
test("W3-2 R-18/D-R21: Not reported yet has no worker actions",async({page})=>{
 const name="W3 Unreported";await room.create(name);await room.load(page);
 await expect(personRow(page,name).locator(".person-badge")).toHaveText("Not reported yet");
 const card=await room.card(page,name);await expect(chips(card).getByText("Not reported yet",{exact:true})).toBeVisible();await closeMemberCard(page);await menu(page,name,[]);
});
for(const [id,state,sub,badge,actions] of [
 [3,"starting",null,"Starting",["Stop"]],
 [4,"running","idle","Idle",["Stop","Clear conversation","Change model"]],
 [5,"running","busy","Busy",["Stop","Change model"]],
 [7,"stopped",null,"Stopped",["Start"]],
] as const)test(`W3-${id} R-18/D-R21: ${badge} row, card and exact actions`,async({page})=>{
 // R-42/R-52: the fixture explicitly offers model changes, including while busy.
 expect(room.offers.find(offer=>offer.adapter==="claude-stream-json")?.capabilities.change_model).toBe(true);
 const name=`W3 ${badge}`;await reported(page,name,{state,sub_state:sub});
 await expect(personRow(page,name).locator(".person-badge")).toHaveText(badge);
 const card=await room.card(page,name);await expect(chips(card).getByText(badge,{exact:true})).toBeVisible();
 await closeMemberCard(page);await menu(page,name,[...actions]);
});
test("W3-6 R-18: recovering warning follows worker.state and clears",async({page})=>{
 const name="W3 Recovering",created=await reported(page,name,{state:"recovering",sub_state:null,recovering_since:new Date().toISOString()});
 const card=await room.card(page,name);await expect(chips(card).getByText("Recovering",{exact:true})).toBeVisible();
 const reason="Can't reach Claude Code. Still trying.";
 await room.report(created.member_id,{state:"recovering",sub_state:null,recovering_since:new Date().toISOString(),reason});
 await expect(chips(card).getByText("Recovering",{exact:true})).toBeVisible();await expect(card.locator(".member-card-reason")).toHaveText(reason);await expect(fact(card,"Reason")).toHaveCount(0);
 await room.report(created.member_id,{state:"recovering",sub_state:null,recovering_since:new Date().toISOString(),reason:null});
 await expect(chips(card).getByText("Recovering",{exact:true})).toBeVisible();await expect(card).not.toContainText(reason);
 await closeMemberCard(page);await menu(page,name,["Stop"]);
});
test("W3-8 R-18/D-R21: needs-you reason, no Reason fact and exact actions",async({page})=>{
 const name="W3 Needs you",reason="Sign in to Codex on this machine, then press Start.";
 await reported(page,name,{state:"needs_you",sub_state:null,reason});const card=await room.card(page,name);
 await expect(chips(card).getByText("Needs you",{exact:true})).toBeVisible();await expect(card.locator(".member-card-reason")).toHaveText(reason);await expect(fact(card,"Reason")).toHaveCount(0);
 await closeMemberCard(page);await menu(page,name,["Start","Stop","Clear conversation"]);
});
test("W3-10 R-20: pending model retains reported pair until host report and done",async({page})=>{
 const name="W3 Model",created=await reported(page,name);const card=await room.card(page,name);
 const command=await room.command(created.member_id,"change_model",{model:"next-model",effort:"low"});
 await expect(card.getByText("Changing model…",{exact:true})).toBeVisible();await expect(fact(card,"Model")).toHaveText(`Model${room.model} · medium`);
 await room.report(created.member_id,{model:"next-model",effort:"low"});await room.finish(command.command_id);
 await expect(fact(card,"Model")).toHaveText("Modelnext-model · low");await expect(card.getByText("Changing model…",{exact:true})).toHaveCount(0);
});
test("W3-11 R-21/R-23: refused hint alert lasts 10 seconds and never replays on reload",async({page})=>{
 const name="W3 Refusal",created=await reported(page,name);const card=await room.card(page,name);
 const text="The worker is already running.",title=`Start · Refused: ${text}`,alert=card.getByRole("alert").filter({hasText:title});
 await resultHint(page,created.member_id,"refused",text);await expect(alert).toHaveAttribute("data-tone","error");await expect(alert).toHaveText(title);
 await lastsTenSeconds(page,alert);
 await resultHint(page,created.member_id,"refused",text);await expect(alert).toBeVisible();await page.reload();
 await expect(page.locator(".connection")).toHaveAttribute("data-state","connected");
 if(page.viewportSize()!.width<640)await page.getByRole("button",{name:"Members",exact:true}).click();
 const reloaded=await room.card(page,name);await expect(reloaded.getByRole("alert").filter({hasText:title})).toHaveCount(0);
});
test("W3-12 R-21: unknown result is a warning for 10 seconds",async({page})=>{
 const name="W3 Unknown",created=await reported(page,name);const card=await room.card(page,name);
 const title="Start · Result unknown: The host receipt is uncertain.";await resultHint(page,created.member_id,"unknown","The host receipt is uncertain.");
 const alert=card.getByRole("alert").filter({hasText:title});await expect(alert).toHaveAttribute("data-tone","warning");await expect(alert).toHaveText(title);await lastsTenSeconds(page,alert);
});
async function seed25(name:string) {
 const created=await room.create(name);await room.report(created.member_id);
 for(let i=0;i<24;i++){const cmd=await room.command(created.member_id);await room.finish(cmd.command_id,"done",`History result ${i}`);}
 const first=await room.history(created.member_id);expect(first.items).toHaveLength(20);expect(first.has_more).toBe(true);
 const last=await room.history(created.member_id,20,first.items.at(-1).command_id);expect(last.items).toHaveLength(5);expect(last.has_more).toBe(false);
 return {...created,first,last};
}
async function assertHistory(card:Locator,items:any[],senders:Record<string,string>={}) {
 // Locate by the first exact line, then its immediate item container; no CSS
 // class owned by the future implementation is assumed.
 const lines=card.getByText(/^(Create|Start) · Done$/);await expect(lines).toHaveCount(items.length);
 await expect(lines).toHaveText(items.map(c=>`${c.kind==="create"?"Create":"Start"} · Done`));
 for(let i=0;i<items.length;i++){
  const item=lines.nth(i).locator("..");
  await expect(item.locator("time")).toHaveAttribute("datetime",new Date(items[i].created_at).toISOString());
  await expect(item).toContainText(` · ${senders[items[i].command_id]??"by the command line"}`);
  // R-21/W3-13, Alice dev-notes b5b112c: blank results have no third line.
  if(items[i].result_text?.trim())await expect(item.getByText(items[i].result_text,{exact:true})).toBeVisible();
  else await expect(item.locator(":scope > *")).toHaveCount(2);
 }
}
test("W3-13 R-21: 25 commands page newest-first, 20 then 5 with exact lines",async({page})=>{
 const name="W3 Pages",created=await seed25(name);await room.load(page);const card=await openedHistory(page,name);
 await assertHistory(card,created.first.items);const more=card.getByRole("button",{name:"Show more",exact:true});await expect(more).toBeVisible();
 const read=page.waitForResponse(r=>new URL(r.url()).pathname.endsWith(`/workers/${created.member_id}/commands`)&&new URL(r.url()).searchParams.get("before")===created.first.items.at(-1).command_id);
 await more.click();expect((await read).status()).toBe(200);await assertHistory(card,[...created.first.items,...created.last.items]);await expect(more).toHaveCount(0);
});
test("W3-14 R-21: live History retains second page and resolves removed and operator senders",async({page})=>{
 const name="W3 Live history",created=await seed25(name);const removed=await room.removedSender(created.member_id);
 await room.load(page);const card=await openedHistory(page,name);await card.getByRole("button",{name:"Show more",exact:true}).click();
 const old=(await room.history(created.member_id,100)).items;await assertHistory(card,old,{[removed.command_id]:"by a removed member"});
 const command=await room.command(created.member_id);await room.finish(command.command_id,"done","New live result");
 const all=(await room.history(created.member_id,100)).items;
 await assertHistory(card,all,{[removed.command_id]:"by a removed member"});await expect(card.getByRole("button",{name:"Show more",exact:true})).toHaveCount(0);
});
test("W3-15 R-21: empty History and failed read retain its button",async({page})=>{
 // Alice msg_02fwsca3j3wyknvqnn0gmdq664, contract 6c8d6b2: both
 // empty and 500 arms are fault-injected on an otherwise real-core session.
 // P8 migration smoke separately covers a real worker with no history.
 const name="W3 Empty history",created=await reported(page,name);
 await test.info().attach("W3-15-method.json",{body:JSON.stringify({empty:"fault-injected",error:"fault-injected 500",authority:"6c8d6b2",route:`GET /v1/workers/${created.member_id}/commands?limit=20`}),contentType:"application/json"});
 let fail=false;
 await page.route(url=>url.pathname.endsWith(`/workers/${created.member_id}/commands`)&&url.searchParams.get("limit")==="20",route=>fail?route.fulfill({status:500,json:{error:{code:"internal_error",message:"fixture read failure"}}}):route.fulfill({json:{items:[],has_more:false}}));
 const card=await openedHistory(page,name);await expect(card.getByText("No actions yet.",{exact:true})).toBeVisible();
 // WU-8: leaving Commands discards its pages; selecting it again re-reads. A failed read shows Try again, which re-reads the first page.
 await card.getByRole("tab",{name:"Conversation"}).click();fail=true;await card.getByRole("tab",{name:"Actions"}).click();
 await expect(card.getByText(`Couldn't load the actions. ${failure}`,{exact:true})).toBeVisible();
 fail=false;await card.getByRole("button",{name:"Try again",exact:true}).click();await expect(card.getByText("No actions yet.",{exact:true})).toBeVisible();
});
test("W3-16 R-22: partial undo appears in alert and History, internal detail stays hidden",async({page})=>{
 const name="W3 Rollback",created=await reported(page,name);const card=await room.card(page,name);
 const read=page.waitForResponse(r=>new URL(r.url()).pathname.endsWith(`/workers/${created.member_id}/commands`)&&new URL(r.url()).searchParams.get("limit")==="1");
 const command=await room.command(created.member_id,"clear");expect((await(await read).json()).items[0].state).toBe("pending");
 const text="The clear failed. Couldn't undo: restarting the previous conversation (Claude Code returned an error).";
 await room.finish(command.command_id,"failed",text,{type:"undo",undone:["diagnostic undone step"],not_undone:[{step:"stop_old",reason:"app_error",detail:"diagnostic detail secret"}]});
 const alert=card.getByRole("alert").filter({hasText:`Clear conversation · Failed: ${text}`});await expect(alert).toContainText(text);
 expect((await alert.innerText()).split("Couldn't undo:")).toHaveLength(2);
 await expect(alert).not.toContainText("diagnostic");await expect(alert).not.toContainText("stop_old");await expect(alert).not.toContainText("app_error");
 await card.getByRole("button",{name:"Conversation",exact:true}).click();await page.getByRole("tab",{name:"Actions",exact:true}).click();
 const panel=page.getByRole("dialog",{name,exact:true});
 const item=panel.getByText("Clear conversation · Failed",{exact:true}).locator("..");await expect(item.getByText(text,{exact:true})).toHaveCount(1);
 expect((await item.innerText()).split("Couldn't undo:")).toHaveLength(2);
 await expect(item).not.toContainText("diagnostic");await expect(item).not.toContainText("stop_old");await expect(item).not.toContainText("app_error");
});
test("W3-17 R-24: clear confirmation exact text, Cancel sends nothing, Clear sends clear",async({page})=>{
 const name="W3 Clear",created=await reported(page,name);const commands:string[]=[];
 page.on("request",r=>{if(r.method()==="POST"&&new URL(r.url()).pathname.endsWith(`/workers/${created.member_id}/commands`))commands.push(r.postDataJSON().kind);});
 async function open(){const row=personRow(page,name);await row.hover();await row.getByRole("button",{name:`Actions for ${name}`,exact:true}).click();await page.getByRole("menuitem",{name:"Clear conversation",exact:true}).click();return page.getByRole("dialog",{name:`Clear ${name}?`,exact:true});}
 let dialog=await open();await expect(dialog.getByText(`${name} starts a new conversation. The old conversation is kept by Claude Code.`,{exact:true})).toBeVisible();
 await dialog.getByRole("button",{name:"Cancel",exact:true}).click();await expect(dialog).toHaveCount(0);expect(commands).toEqual([]);
 dialog=await open();const response=page.waitForResponse(r=>r.request().method()==="POST"&&new URL(r.url()).pathname.endsWith(`/workers/${created.member_id}/commands`));
 await dialog.getByRole("button",{name:"Clear",exact:true}).click();const admitted=await response;expect(admitted.status()).toBe(201);expect(admitted.request().postDataJSON()).toMatchObject({kind:"clear",args:{}});expect(commands).toEqual(["clear"]);
});
// Last: disconnecting the shared protocol host is an intentional state change.
test("W3-9 R-19/D-R21: host offline shows last reported time and keeps only room controls",async({page})=>{
 const name="W3 Offline",created=await reported(page,name);const doc=(await room.coreCall<any>("GET",`/v1/members/${created.member_id}`,undefined,room.operator)).body;
 room.teamup("plugin","disable","fu.host","--json");
 const row=personRow(page,name);await expect(row.getByText("Agent manager offline",{exact:true})).toBeVisible();const card=await room.card(page,name);
 const offline=chips(card).locator(".ui-badge").filter({hasText:"Agent manager offline · last reported"});await expect(offline).toHaveCount(1);
 await expect(offline.locator("time")).toHaveAttribute("datetime",new Date(doc.worker.reported_at).toISOString());
 await expect(chips(card).locator("[data-historical]")).toContainText("Idle");await closeMemberCard(page);await menu(page,name,[]);
 await row.hover();
 await row.getByRole("button",{name:`Actions for ${name}`,exact:true}).click();
 await expect(page.getByRole("menuitem",{name:"Pause room delivery",exact:true})).toBeVisible();await expect(page.getByRole("menuitem",{name:"Remove from room",exact:true})).toBeVisible();
});

// Failure-only diagnostics (Alice ruling 2026-11-04). Case bodies and oracles stay unchanged.
const w316NodeEvents: Array<Record<string, unknown>> = [];
test.beforeEach(async ({page}, info) => {
 if (!info.title.startsWith("W3-16 R-22:")) return;
 w316NodeEvents.length = 0;
 page.on("request", req => { const u=new URL(req.url()); if(u.pathname.includes("/commands")||u.pathname.endsWith("/snapshot")||u.pathname.endsWith("/events"))w316NodeEvents.push({kind:"request",at:Date.now(),method:req.method(),path:u.pathname.replace(/^\/c\/[^/]+\/api/, ""),limit:u.searchParams.get("limit")}); });
 page.on("response", res => { const u=new URL(res.url()); if(u.pathname.includes("/commands")||u.pathname.endsWith("/snapshot")||u.pathname.endsWith("/events"))w316NodeEvents.push({kind:"response",at:Date.now(),path:u.pathname.replace(/^\/c\/[^/]+\/api/, ""),limit:u.searchParams.get("limit"),status:res.status()}); });
 page.on("pageerror",error=>w316NodeEvents.push({kind:"pageerror",at:Date.now(),message:error.message}));
 await page.addInitScript(() => {
  const records:Array<Record<string,unknown>>=[]; (window as any).__tessW316={records,timeOrigin:performance.timeOrigin};
  let serial=0; const ids=new WeakMap<Element,number>();const id=(e:Element|null)=>{if(!e)return null;if(!ids.has(e))ids.set(e,++serial);return ids.get(e)};
  const desc=(e:Element|null)=>e?{id:id(e),tag:e.tagName,role:e.getAttribute("role"),text:(e.textContent??"").trim().slice(0,100),connected:e.isConnected}:null;
  const emit=(v:Record<string,unknown>)=>{if(records.length<4000)records.push({at:performance.now(),wall:Date.now(),...v})};
  const read=()=>{
   const card=document.querySelector(".member-card, .member-sheet");
   const history=Array.from(card?.querySelectorAll("button")??[]).find(x=>x.textContent?.trim()==="History")??null;
   const r=history?.getBoundingClientRect();const connection=document.querySelector(".connection");
   return {focus:desc(document.activeElement),card:desc(card),history:desc(history),expanded:history?.getAttribute("aria-expanded"),box:r?{x:r.x,y:r.y,width:r.width,height:r.height}:null,connectionState:connection?.getAttribute("data-state"),connectionText:connection?.textContent,lossNotice:Array.from(document.querySelectorAll(".ui-notice-stack .ui-alert")).map(x=>x.textContent?.slice(0,160))};
  };
  for(const kind of ["pointerdown","pointerup","click","focusin","focusout"])for(const capture of [true,false])document.addEventListener(kind,event=>{
   const e=event as PointerEvent;emit({kind,capture,eventTime:event.timeStamp,target:desc(event.target instanceof Element?event.target:null),pointer:{x:e.clientX,y:e.clientY},state:read()});
  },{capture,passive:true});
  let previous="";setInterval(()=>{const state=read();const key=JSON.stringify(state);if(key!==previous){previous=key;emit({kind:"state-change",state})}},250);
  try{new PerformanceObserver(list=>{for(const entry of list.getEntries())emit({kind:"longtask",start:entry.startTime,duration:entry.duration,name:entry.name})}).observe({entryTypes:["longtask"]})}catch(error){emit({kind:"longtask-unavailable",error:String(error)})}
  emit({kind:"observer-installed"});
 });
});
test.afterEach(async ({page}, info) => {
 if (!info.title.startsWith("W3-16 R-22:")) return;
 if (info.status !== "failed" && info.status !== "timedOut") return;
 const browser=await page.evaluate(()=>(window as any).__tessW316).catch(error=>({readError:String(error)}));
 await info.attach("W3-16-observations.json",{body:JSON.stringify({purpose:"failure diagnostics only; original assertions and timeout unchanged",browser,node:w316NodeEvents},null,2),contentType:"application/json"});
});
