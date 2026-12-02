import {expect,test} from "@playwright/test";
import {appendFileSync,chmodSync,readFileSync,writeFileSync} from "node:fs";
import {dirname,join,resolve} from "node:path";
import {fileURLToPath} from "node:url";
import {WorkerviewRoom,panel,edge,scroller,prompt} from "./workerview-fixture";
import {personRow,openMemberCard,closeMemberCard} from "./member-card-helpers";

const plugin=resolve(dirname(fileURLToPath(import.meta.url)),"..");
let room:WorkerviewRoom;
test.beforeEach(async({},info)=>{
  room=new WorkerviewRoom(`wv-${info.project.name}-${info.testId.replace(/\W/g,"").slice(-16)}`,plugin);
  await room.setup(plugin);
});
test.afterEach(async({},info)=>{
  if(room){writeFileSync(join(room.evidence,"case.json"),JSON.stringify({title:info.title,status:info.status,errors:info.errors.map(e=>e.message)},null,2));await room.cleanup();}
});

test("B-1 real host: shell then edit reaches row, card, conversation and idle",async({page})=>{
  const w=await room.create("WORKERVIEW scripted worker");await room.load(page);
  const view=await room.open(page,w);
  await room.say(w);
  const shell="Running printf WORKERVIEW_SHELL";
  await expect(view.getByText(`${w.name} is working · ${shell}`,{exact:true})).toBeVisible({timeout:3000});
  await expect(view.getByText("printf WORKERVIEW_SHELL",{exact:true})).toBeVisible({timeout:3000});
  await view.getByRole("button",{name:"Close",exact:true}).click();
  await room.showMembers(page);const row=personRow(page,w.name);
  await expect(row.getByText(shell,{exact:true})).toBeVisible();
  await expect(row.getByText(shell,{exact:true})).toHaveAttribute("title",shell);
  const card=await openMemberCard(page,row);await expect(card.getByText(shell,{exact:true})).toBeVisible();await closeMemberCard(page);
  const again=await room.open(page,w);room.release(w,"edit");
  await expect(again.getByText(`${w.name} is working · Editing workerview.txt`,{exact:true})).toBeVisible({timeout:3000});
  await expect(again.getByText("workerview.txt",{exact:true})).toBeVisible({timeout:3000});
  expect(readFileSync(join(room.project,"workerview.txt"),"utf8")).toBe("WORKERVIEW_EDIT");
  await again.getByRole("button",{name:"Close",exact:true}).click();await room.showMembers(page);
  await expect(row.getByText("Editing workerview.txt",{exact:true})).toBeVisible();
  const editCard=await openMemberCard(page,row);await expect(editCard.getByText("Editing workerview.txt",{exact:true})).toBeVisible();await closeMemberCard(page);
  const last=await room.open(page,w);room.release(w,"finish");await room.waitState(w.member,"running","idle");
  await expect(last.getByText(`${w.name} is idle`,{exact:true})).toBeVisible();
  await expect(last.getByText("WORKERVIEW complete",{exact:true})).toBeVisible();
  // WU-16: shell then edit is a run of two tools; it is one closed group line once the worker is idle.
  const group=last.getByRole("button",{name:"Used 2 tools",exact:true});await expect(group).toHaveAttribute("aria-expanded","false");
  await expect(last.getByRole("button",{name:"Details",exact:true})).toHaveCount(0);await group.click();
  await expect(last.getByRole("button",{name:"Details",exact:true})).toHaveCount(2);
  await last.getByRole("button",{name:"Details",exact:true}).first().click();
  await expect(last.getByRole("button",{name:"Details",exact:true}).first()).toHaveAttribute("aria-expanded","true");
  // Closed rows may keep their body mounted but hidden; exactly the opened row shows Input and Output.
  await expect(last.getByText("Input",{exact:true}).filter({visible:true})).toHaveCount(1);await expect(last.getByText("Output",{exact:true}).filter({visible:true})).toHaveCount(1);
  await last.getByRole("button",{name:"Close",exact:true}).click();await room.showMembers(page);
  await expect(row.getByText("Editing workerview.txt",{exact:true})).toHaveCount(0);
});

test("B-2 5000 items page on scroll, evict from far end and consume 600 new items without duplicates",async({page})=>{
  const w=await room.create("WORKERVIEW long worker");await room.say(w);await room.waitState(w.member,"running","busy");
  room.seed(w,1,5000);await room.load(page);const view=await room.open(page,w);
  const visibleItems=()=>view.getByText(/^WORKERVIEW item \d{5}/);
  // All seeded items are plain prompts. Observe committed DOM mutations as
  // well as settled windows so a transient extra page cannot exceed 600.
  await view.evaluate(root=>{
    const sample=()=>{
      const walker=document.createTreeWalker(root,NodeFilter.SHOW_TEXT);let count=0;
      while(walker.nextNode())if(/^WORKERVIEW item \d{5}/.test(walker.currentNode.textContent??""))count++;
      (root as any).__wvMaximum=Math.max((root as any).__wvMaximum??0,count);
    };
    new MutationObserver(sample).observe(root,{childList:true,subtree:true,characterData:true});sample();
  });
  const contiguous=async()=>{
    await expect.poll(()=>visibleItems().count()).toBeLessThanOrEqual(500);
    expect(await view.evaluate(root=>(root as any).__wvMaximum)).toBeLessThanOrEqual(600);
    const numbers=(await visibleItems().allTextContents()).map(t=>Number(t.match(/WORKERVIEW item (\d{5})/)![1]));
    expect(numbers.length).toBeGreaterThan(0);expect(numbers.length).toBeLessThanOrEqual(500);
    expect(numbers).toEqual(Array.from({length:numbers.at(-1)!-numbers[0]+1},(_,i)=>numbers[0]+i));
  };
  await expect(view.getByText(/^WORKERVIEW item 05000/)).toBeVisible();
  const requests:string[]=[];page.on("request",r=>{if(new URL(r.url()).pathname.endsWith(`/workers/${w.member}/conversation`))requests.push(r.url());});
  for(let n=0;n<6;n++) {const before=await visibleItems().first().innerText();await edge(view,"top");await expect.poll(()=>visibleItems().first().innerText()).not.toBe(before);await contiguous();}
  expect(requests.some(r=>new URL(r).searchParams.has("before"))).toBe(true);
  await expect(view.getByRole("button",{name:"Jump to latest",exact:true})).toBeVisible();
  const stoppedReads=requests.length;room.seed(w,5001,600,"",true);
  await page.waitForTimeout(2300);expect(requests.length).toBe(stoppedReads);
  await view.getByRole("button",{name:"Jump to latest",exact:true}).click();await expect(view.getByText(/^WORKERVIEW item 05600/)).toBeVisible();
  // Position inside the loaded page, beyond its older-page trigger region.
  const list=await scroller(view);await list.evaluate(el=>{el.scrollTop=Math.max(el.clientHeight*1.5,el.scrollHeight-el.clientHeight*2);el.dispatchEvent(new Event("scroll",{bubbles:true}));});
  room.seed(w,5601,99,"",true);await expect(view.getByRole("button",{name:"New activity",exact:true})).toBeVisible({timeout:10000});
  await view.getByRole("button",{name:"New activity",exact:true}).click();await expect(view.getByText(/^WORKERVIEW item 05699/)).toBeVisible();
  room.seed(w,5700,501,"",true);await expect(view.getByText(/^WORKERVIEW item 06200/)).toBeVisible({timeout:20000});
  await contiguous();const texts=await visibleItems().allTextContents();expect(new Set(texts).size).toBe(texts.length);
  expect(texts).not.toContain(expect.stringMatching(/^WORKERVIEW item 05000/));
  await expect.poll(()=>list.evaluate(el=>el.scrollHeight-el.clientHeight-el.scrollTop)).toBeLessThanOrEqual(3);
  // Server-returned IDs must also be unique; duplicate page IDs may not silently
  // disappear just because the DOM de-duplicates them.
  const read=await room.coreCall<any>("GET",`/v1/workers/${w.member}/conversation`,undefined,room.operator);
  expect(read.status).toBe(200);const ids=read.body.items.map((i:any)=>i.id);expect(new Set(ids).size).toBe(ids.length);
  room.release(w,"edit");room.release(w,"finish");
});

test("B-2 late result for an evicted call stays aside and leaves a contiguous window",async({page})=>{
  const w=await room.create("WORKERVIEW late result worker");await room.say(w);await room.waitState(w.member,"running","busy");
  const toolID="workerview-dropped-call",summary="WORKERVIEW_LATE_DROPPED_CALL";
  room.seed(w,1,499);
  appendFileSync(w.history,JSON.stringify({type:"assistant",uuid:"late-call-record",message:{role:"assistant",content:[{type:"tool_use",id:toolID,name:"Bash",input:{command:summary}}]}})+"\n");
  room.seed(w,500,100,"",true);
  await room.load(page);const view=await room.open(page,w);
  const items=()=>view.getByText(/^WORKERVIEW item \d{5}/);
  const range=async(first:number,last:number)=>{
    await expect.poll(()=>items().count()).toBe(last-first+1);
    const numbers=(await items().allTextContents()).map(t=>Number(t.match(/WORKERVIEW item (\d{5})/)![1]));
    expect(numbers).toEqual(Array.from({length:last-first+1},(_,i)=>first+i));
    expect(numbers.length).toBeLessThanOrEqual(500);
  };
  await expect(view.getByText(/^WORKERVIEW item 00599/)).toBeVisible();await edge(view,"top");
  await expect(view.getByText(summary,{exact:true})).toBeVisible();await edge(view,"bottom");
  // Four partial after-pages (never a full page, which would replace the
  // window) evict the oldest page, including this call, as a whole.
  for(const start of [600,699,798,897]) {
    room.seed(w,start,99,"",true);
    await expect(view.getByText(new RegExp(`^WORKERVIEW item ${String(start+98).padStart(5,"0")}`))).toBeVisible({timeout:10000});
  }
  await expect(view.getByText(summary,{exact:true})).toHaveCount(0);
  room.seed(w,996,4,"",true);await range(500,999);
  const delivered:any[]=[];
  page.on("response",async response=>{
    const url=new URL(response.url());
    if(url.pathname.endsWith(`/workers/${w.member}/conversation`)&&url.searchParams.has("after")&&response.status()===200) {
      const answer=await response.json();delivered.push(...answer.items);
    }
  });
  appendFileSync(w.history,[{type:"user",uuid:"late-result-record",message:{role:"user",content:[{type:"tool_result",tool_use_id:toolID,content:"WORKERVIEW_LATE_RESULT",is_error:true}]}},prompt(1000)].map(r=>JSON.stringify(r)).join("\n")+"\n");
  // Prove the actual host delivered a result-only update. Dropping it at the
  // reader would otherwise falsely satisfy the hidden-result UI assertion.
  await expect.poll(()=>delivered.find(i=>i.id===toolID),{timeout:10000}).toMatchObject({kind:"tool",tool:{name:"",summary:"",input:"",input_bytes:0,status:"failed",output:"WORKERVIEW_LATE_RESULT"}});
  await expect(view.getByText(/^WORKERVIEW item 01000/)).toBeVisible();
  // One new prompt crosses 500; dropping the oldest 100-item page leaves
  // 600..1000. The result joins no page and creates no empty tool row or gap.
  await range(600,1000);await expect(view.getByRole("button",{name:"Details",exact:true})).toHaveCount(0);
  await expect(view.getByText("WORKERVIEW_LATE_RESULT",{exact:true})).toHaveCount(0);
  await expect(view.getByText(summary,{exact:true})).toHaveCount(0);
  await edge(view,"top");await expect(view.getByText(/^WORKERVIEW item 00500/)).toBeVisible();
  await range(500,999);await expect(view.getByRole("button",{name:"Jump to latest",exact:true})).toBeVisible();
  // The next older page brings the original call back. Its held result must
  // be applied, preserving the call's summary/input and its original position.
  await edge(view,"top");await expect(view.getByText(summary,{exact:true})).toBeVisible();
  await range(401,896);await expect(view.getByRole("button",{name:"Details",exact:true})).toHaveCount(1);
  await expect(view.getByLabel("Failed",{exact:true})).toBeVisible();
  const order=await view.innerText();expect(order.indexOf("WORKERVIEW item 00499")).toBeLessThan(order.indexOf(summary));
  expect(order.indexOf(summary)).toBeLessThan(order.indexOf("WORKERVIEW item 00500"));
  await view.getByRole("button",{name:"Details",exact:true}).click();
  await expect(view.getByText("WORKERVIEW_LATE_RESULT",{exact:true})).toBeVisible();
  await expect(view.getByText("Input",{exact:true})).toBeVisible();
  room.release(w,"edit");room.release(w,"finish");
});

test("B-3 stopped worker has a readable saved conversation",async({page})=>{
  const w=await room.create("WORKERVIEW stopped worker");room.seed(w,1,3);await room.command(w.member,"stop");await room.waitState(w.member,"stopped");
  await room.load(page);const view=await room.open(page,w);
  await expect(view.getByText(`${w.name} isn't running. This is its saved conversation.`,{exact:true})).toBeVisible();
  await expect(view.getByText(/^WORKERVIEW item 00003/)).toBeVisible();
  await expect(view.getByText("Start of the conversation",{exact:true})).toBeVisible();
});

test("B-3 open panel follows host offline and reconnect without reads while offline",async({page})=>{
  const w=await room.create("WORKERVIEW offline worker");room.seed(w,1,3);await room.load(page);const view=await room.open(page,w);
  const calls:string[]=[];page.on("request",r=>{if(new URL(r.url()).pathname.endsWith(`/workers/${w.member}/conversation`))calls.push(r.url());});
  room.teamup("plugin","disable","teamup.session-manager","--yes","--json");
  await expect(view.getByText(`${w.name}'s machine isn't connected.`,{exact:true})).toBeVisible();
  const count=calls.length;await page.waitForTimeout(2300);expect(calls.length).toBe(count);
  await expect(view.getByText(/^WORKERVIEW item 00003/)).toBeVisible();
  room.teamup("plugin","enable","teamup.session-manager","--json");
  await expect(view.getByText(`${w.name}'s machine isn't connected.`,{exact:true})).toHaveCount(0,{timeout:60000});
  await expect.poll(()=>calls.filter(r=>new URL(r).searchParams.has("after")).length).toBe(1);
});

test("B-3 Clear while idle replaces the open panel before its next turn",async({page})=>{
  const w=await room.create("WORKERVIEW cleared worker");room.seed(w,1,3);await room.load(page);const view=await room.open(page,w);
  await expect(view.getByText(/^WORKERVIEW item 00003/)).toBeVisible();await room.command(w.member,"clear");await room.waitState(w.member,"running","idle");
  await expect(view.getByText(`${w.name} started a new conversation.`,{exact:true})).toBeVisible({timeout:10000});
  await expect(view.getByText(/^WORKERVIEW item 00003/)).toHaveCount(0);
  await room.say(w);await expect(view.getByText("printf WORKERVIEW_SHELL",{exact:true})).toBeVisible();room.release(w,"edit");room.release(w,"finish");
});

test("B-3 busy Clear is refused, idle Clear replaces the panel, removal closes it",async({page})=>{
  const w=await room.create("WORKERVIEW busy clear worker");await room.say(w);await room.waitState(w.member,"running","busy");
  await room.load(page);const view=await room.open(page,w);await expect(view.getByText("printf WORKERVIEW_SHELL",{exact:true})).toBeVisible();
  const refused=await room.command(w.member,"clear","refused");expect(refused.result_text).toBe("The worker is busy. Clear it when it's idle.");
  await expect(view.getByText("printf WORKERVIEW_SHELL",{exact:true})).toBeVisible();
  await expect(view.getByText(`${w.name} started a new conversation.`,{exact:true})).toHaveCount(0);
  room.release(w,"edit");room.release(w,"finish");await room.waitState(w.member,"running","idle");
  await room.command(w.member,"clear");await expect(view.getByText(`${w.name} started a new conversation.`,{exact:true})).toBeVisible();
  await expect(view.getByText("printf WORKERVIEW_SHELL",{exact:true})).toHaveCount(0);
  const removed=await room.coreCall<any>("POST",`/v1/workers/${w.member}/commands`,{kind:"remove",args:{conversation:"keep"},idempotency_key:"wv-remove"},room.operator);
  expect(removed.status,JSON.stringify(removed.body)).toBe(201);await expect(view).toHaveCount(0);
  await expect(page.getByRole("heading",{name:"Members",exact:true})).toBeFocused();
});

test("B-3 unreadable history preserves items, shows exact Alert and Try again recovers",async({page})=>{
  const w=await room.create("WORKERVIEW unreadable worker");room.seed(w,1,3);await room.load(page);const view=await room.open(page,w);
  await expect(view.getByText(/^WORKERVIEW item 00003/)).toBeVisible();
  // A live read fails three times while the same panel and prior items stay.
  await room.say(w);await room.waitState(w.member,"running","busy");
  let failed=0;page.on("response",r=>{if(new URL(r.url()).pathname.endsWith(`/workers/${w.member}/conversation`)&&r.status()===422)failed++;});
  chmodSync(w.history,0);
  try {
    for(const count of [1,2]) {await expect.poll(()=>failed,{timeout:7000}).toBe(count);await expect(view.getByRole("alert")).toHaveCount(0);}
    await expect(view.getByRole("alert")).toContainText("Claude Code's history couldn't be read.",{timeout:12000});
    await expect(view.getByText(/^WORKERVIEW item 00003/)).toBeVisible();
    await expect(view.getByRole("button",{name:"Try again",exact:true})).toBeVisible();
    const alert=view.getByRole("alert"),close=view.getByRole("button",{name:"Close",exact:true});
    const a=await alert.boundingBox(),b=await close.boundingBox();await edge(view,"top");
    expect(await alert.boundingBox()).toEqual(a);expect(await close.boundingBox()).toEqual(b);
    chmodSync(w.history,0o600);await view.getByRole("button",{name:"Try again",exact:true}).click();
    await expect(view.getByRole("alert")).toHaveCount(0);await expect(view.getByText(/^WORKERVIEW item 00003/)).toBeVisible();
  } finally {chmodSync(w.history,0o600);room.release(w,"edit");room.release(w,"finish");}
});

test("B-4 desktop and 390px: only items scroll, header and status stay pinned, Details expands in place",async({page})=>{
  const w=await room.create("WORKERVIEW layout worker");room.seed(w,1,100,"**literal prompt**");
  const tool={type:"assistant",uuid:"layout-tool",message:{role:"assistant",content:[{type:"tool_use",id:"layout-tool-id",name:"Bash",input:{command:"printf layout"}}]}};
  const result={type:"user",uuid:"layout-result",message:{role:"user",content:[{type:"tool_result",tool_use_id:"layout-tool-id",content:"layout failed",is_error:true}]}};
  const reply={type:"assistant",uuid:"layout-reply",message:{role:"assistant",content:[{type:"text",text:"**formatted reply** <script>window.workerviewUnsafe=true</script>"}]}};
  const fs=await import("node:fs");fs.appendFileSync(w.history,[tool,result,reply].map(x=>JSON.stringify(x)).join("\n")+"\n");
  await room.load(page);const view=await room.open(page,w);const box=await view.boundingBox();expect(box).not.toBeNull();
  if(test.info().project.name==="phone")expect(box!.width).toBe(390);else expect(box!.width).toBe(560);
  expect(box!.height).toBe(page.viewportSize()!.height);
  const header=view.getByRole("button",{name:"Close",exact:true});const status=view.getByText(`${w.name} is idle`,{exact:true});
  const a=await header.boundingBox(),b=await status.boundingBox();await edge(view,"top");
  expect(await header.boundingBox()).toEqual(a);expect(await status.boundingBox()).toEqual(b);
  const list=await scroller(view);expect(await list.evaluate(el=>el.scrollHeight>el.clientHeight)).toBe(true);
  expect(await page.evaluate(()=>document.documentElement.scrollHeight<=innerHeight+1)).toBe(true);
  await edge(view,"bottom");await expect(view.getByText(/WORKERVIEW item 00100 \*\*literal prompt\*\*/)).toBeVisible();
  await expect(view.locator("strong").filter({hasText:"formatted reply"})).toBeVisible();
  expect(await page.evaluate(()=>Boolean((window as any).workerviewUnsafe))).toBe(false);
  await expect(view.getByLabel("Failed",{exact:true})).toBeVisible();
  const details=view.getByRole("button",{name:"Details",exact:true});await details.click();await expect(details).toHaveAttribute("aria-expanded","true");
  await expect(view.getByText("Input",{exact:true})).toBeVisible();await expect(view.getByText("Output",{exact:true})).toBeVisible();
  expect(await header.boundingBox()).toEqual(a);expect(await status.boundingBox()).toEqual(b);
  await page.screenshot({path:join(room.evidence,"panel.png")});
  await header.click();await room.showMembers(page);await expect(personRow(page,w.name).getByRole("button",{name:`Actions for ${w.name}`,exact:true})).toBeFocused();
});

test("B-5 operator sees Conversation while running or stopped, and never when its host is offline",async({page})=>{
  const w=await room.create("WORKERVIEW menu worker");await room.load(page);
  for(const state of ["running","stopped"]) {
    if(state==="stopped")await room.command(w.member,"stop");
    await room.showMembers(page);await personRow(page,w.name).getByRole("button",{name:`Actions for ${w.name}`,exact:true}).click();
    await expect(page.getByRole("menuitem",{name:"Open conversation",exact:true})).toBeVisible();await page.keyboard.press("Escape");
  }
  room.teamup("plugin","disable","teamup.session-manager","--yes","--json");
  await expect(personRow(page,w.name)).toContainText("Agent manager offline");
  await personRow(page,w.name).getByRole("button",{name:`Actions for ${w.name}`,exact:true}).click();
  await expect(page.getByRole("menuitem",{name:"Open conversation",exact:true})).toHaveCount(0);
});
