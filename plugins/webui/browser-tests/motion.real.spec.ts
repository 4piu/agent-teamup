import {expectComposerText} from "./composer-editor-helpers";
import {test,expect,type Page} from "./csp-test";
import {dirname,resolve} from "node:path";
import {fileURLToPath} from "node:url";
import AxeBuilder from "./axe";
import {WorkerviewRoom,type WVWorker} from "./workerview-fixture";
import {personRow,openMemberCard} from "./member-card-helpers";
import {compactPhone} from "./phone-controls";
import {messageAction} from "./message-actions";
import {clearDefaultRecipients} from "./composer-helpers";
import {boundsFindings} from "./bounds";
import {setChoiceByHit} from "./choice-hit";
import {armMotion,takeMotion,checkMotion,checkMirrored} from "./motion-sampler";
test.setTimeout(120000);
const plugin=resolve(dirname(fileURLToPath(import.meta.url)),"..");
let room:WorkerviewRoom,worker:WVWorker;
test.beforeEach(async({page},info)=>{
  test.skip((info.project.name==="phone")!==info.title.endsWith("390"),"one matching viewport project per case");
  room=new WorkerviewRoom(`motion-${info.testId.replace(/\W/g,"").slice(-16)}`,plugin);
  await room.setup(plugin);worker=await room.create("popover-motion motion worker");room.seed(worker,1,60);
  await room.load(page);
});
test.afterEach(async()=>{const owned=room;room=undefined!;await owned?.cleanup();});
async function closePhonePane(page:Page) {
  if(page.viewportSize()!.width<=640 && await page.getByRole("button",{name:"Close side panel",exact:true}).isVisible()){
    await page.getByRole("button",{name:"Close side panel",exact:true}).dispatchEvent("click");
    await expect(page.locator(".drawer-scrim")).not.toBeVisible();
  }
}
async function openSettings(page:Page) {
  await closePhonePane(page);
  const phone=compactPhone(page);
  // The real room can report a release update while the motion test runs.
  await page.getByRole("button",{name:phone?/^More(?:, update available)?$/:/^Settings(?:, update available)?$/}).click();
  if (phone) await page.getByRole("menuitem",{name:/^Settings(?:, update available)?$/}).click();
  await expect(page.getByRole("dialog",{name:"Settings",exact:true})).toBeVisible();
}
async function choice(page:Page,value:"System"|"Normal"|"Fast"|"Off",leave=false) {
  await openSettings(page);const dialog=page.getByRole("dialog",{name:"Settings",exact:true});
  const group=dialog.getByRole("radiogroup",{name:"Animations",exact:true});
  await expect(group,"permanent fail-before: Appearance has Animations").toBeVisible();
  await setChoiceByHit(group.getByRole("radio",{name:value,exact:true}));
  if(!leave){await dialog.getByRole("button",{name:"Close",exact:true}).click();await expect(dialog).toHaveCount(0);}
  return group;
}
async function actions(page:Page) {
  await room.showMembers(page);const row=personRow(page,worker.name);await row.hover();
  await row.getByRole("button",{name:`Actions for ${worker.name}`,exact:true}).click();
  await expect(page.getByRole("menu")).toBeVisible();
}
for(const width of [1440,390]) {
 test(`Normal mirrored motion and fixed placement ${width}`,async({page},info)=>{
  test.setTimeout(180000);await page.setViewportSize({width,height:900});await choice(page,"Normal");
  const surfaces:{name:string;selector:string;open:()=>Promise<unknown>;close:()=>Promise<unknown>;start:number;end:number}[]=[
   {name:"conversation",selector:".worker-conversation-panel",open:()=>room.open(page,worker),close:()=>page.getByRole("dialog",{name:worker.name,exact:true}).getByRole("button",{name:"Close",exact:true}).click(),start:180,end:180},
   {name:width===390?"member sheet":"member popover",selector:".member-card,.member-sheet",open:async()=>{await room.showMembers(page);await openMemberCard(page,personRow(page,worker.name));},close:()=>page.keyboard.press("Escape"),start:width===390?180:120,end:120},
   {name:"menu",selector:'[role="menu"]',open:()=>actions(page),close:()=>page.keyboard.press("Escape"),start:120,end:120},
   {name:"Settings panel",selector:".settings-panel",open:()=>openSettings(page),close:()=>page.getByRole("dialog",{name:"Settings",exact:true}).getByRole("button",{name:"Close",exact:true}).click(),start:180,end:180},
   {name:"channel-details panel",selector:".details-panel:not(.settings-panel)",open:async()=>{await closePhonePane(page);await page.getByRole("button",{name:/^(Edit channel|Channel details)$/}).click();},close:()=>page.locator(".details-panel:not(.settings-panel)").getByRole("button",{name:"Close",exact:true}).click(),start:180,end:180},
   {name:"dialog",selector:'.ui-dialog:not(.details-panel):not(.worker-conversation-panel):not(.member-sheet)',open:async()=>{await actions(page);await page.getByRole("menuitem",{name:"Edit details",exact:true}).click();},close:()=>page.keyboard.press("Escape"),start:180,end:120}
  ];
  for(const s of surfaces){
   await armMotion(page,s.selector);await s.open();const opened=await takeMotion(page,info,`${s.name}-open`);checkMotion(opened,s.start,false);
   if(s.name==="conversation") {
    const list=page.locator(".worker-conversation-scroller");
    await list.evaluate(el=>{el.scrollTop=Math.min(120,el.scrollHeight-el.clientHeight);el.dispatchEvent(new Event("scroll",{bubbles:true}));});
    await expect.poll(()=>list.evaluate(el=>el.scrollTop),{message:"scrolled conversation precondition"}).toBeGreaterThan(0);
   }
   await armMotion(page,s.selector);await s.close();const closed=await takeMotion(page,info,`${s.name}-close`);checkMotion(closed,s.end,true);checkMirrored(opened,closed);
   if(s.name==="conversation") {
    const offsets=closed.frames.flatMap(f=>f.parts.flatMap((p:any)=>p.scrolls)).filter((v:any)=>v!==null);
    expect(offsets.length,"closing element records reading position").toBeGreaterThan(1);
    expect(Math.min(...offsets),"reading position preserved during slide out").toBeGreaterThan(0);
    expect(Math.max(...offsets)-Math.min(...offsets),"no scroll jump in closing element").toBeLessThanOrEqual(.5);
   }
  }
  if(width===390) {
   for(const [name,selector] of [["Channels","#channel-panel"],["Members","#roster-panel"]]) {
    await closePhonePane(page);
    await armMotion(page,selector);await page.getByRole("button",{name,exact:true}).click();
    checkMotion(await takeMotion(page,info,`${name}-pane-open`),180,false);
    await armMotion(page,selector);await page.getByRole("button",{name:"Close side panel",exact:true}).dispatchEvent("click");
    checkMotion(await takeMotion(page,info,`${name}-pane-close`),180,true);
    await armMotion(page,".drawer-scrim");await page.getByRole("button",{name,exact:true}).click();
    checkMotion(await takeMotion(page,info,`${name}-scrim-open`),180,false);
    await armMotion(page,".drawer-scrim");await page.getByRole("button",{name:"Close side panel",exact:true}).dispatchEvent("click");
    checkMotion(await takeMotion(page,info,`${name}-scrim-close`),180,true);
   }
  } else {
   await page.mouse.move(0,0);await page.locator(":focus").evaluateAll(els=>els.forEach(el=>(el as HTMLElement).blur()));
   await armMotion(page,".tooltip-layer");await page.getByRole("button",{name:"Settings",exact:true}).hover();
   await expect(page.locator(".tooltip-layer")).toBeVisible();checkMotion(await takeMotion(page,info,"tooltip-open"),120,false);
   await armMotion(page,".tooltip-layer");await page.mouse.move(0,0);checkMotion(await takeMotion(page,info,"tooltip-close"),120,true);
  }
  expect(await boundsFindings(page,`popover-motion ${width}`)).toEqual([]);
 });
 test(`page-drawn recipient and mention lists ${width}`,async({page},info)=>{
  await page.setViewportSize({width,height:900});await choice(page,"Normal");await closePhonePane(page);
  await clearDefaultRecipients(page);
  const box=page.getByRole("textbox",{name:"Message",exact:true});
  const lists=[
   {name:"recipient picker",selector:".recipient-picker",geometry:"fixed" as const,open:()=>page.getByRole("button",{name:"Add recipient",exact:true}).click(),close:()=>page.keyboard.press("Escape")},
   {name:"member suggestions",selector:".mention-popover",geometry:"bottom-anchored" as const,open:async()=>{await box.fill("");await box.pressSequentially("@popover-motion");},close:()=>box.press("Escape")},
   {name:"channel suggestions",selector:".mention-popover",geometry:"bottom-anchored" as const,open:async()=>{await box.fill("");await box.pressSequentially("#glo");},close:()=>box.press("Escape")}
  ];
  for(const list of lists){
   await armMotion(page,list.selector);await list.open();
   const opened=await takeMotion(page,info,`${list.name}-open`);checkMotion(opened,120,false,list.geometry);
   if(list.name==="recipient picker"){
    const placed=await page.locator(list.selector).evaluate(el=>{
     const r=el.getBoundingClientRect(),v=window.visualViewport;
     return {left:r.left,top:r.top,right:r.right,bottom:r.bottom,x:v?.offsetLeft??0,y:v?.offsetTop??0,width:v?.width??innerWidth,height:v?.height??innerHeight};
    });
    expect(placed.left).toBeGreaterThanOrEqual(placed.x);expect(placed.top).toBeGreaterThanOrEqual(placed.y);
    expect(placed.right).toBeLessThanOrEqual(placed.x+placed.width);expect(placed.bottom).toBeLessThanOrEqual(placed.y+placed.height);
   }
   await armMotion(page,list.selector);await list.close();
   const closed=await takeMotion(page,info,`${list.name}-close`);checkMotion(closed,120,true,list.geometry);checkMirrored(opened,closed);
   await box.fill("");
  }
  // A real room message supplies the existing Reactions popup; the worker is fake and both gates are released.
  await room.say(worker);await room.waitState(worker.member,"running","busy");
  room.release(worker,"edit");room.release(worker,"finish");await room.waitState(worker.member,"running","idle");
  const row=page.locator("[data-message-id]").filter({hasText:"(WORKERVIEW) scripted shell and edit"}).first();
  await row.scrollIntoViewIfNeeded();await expect(row).toBeVisible();
  const selector='[role="dialog"][aria-label="Reactions"]';
  await armMotion(page,selector);await messageAction(page,row,"Add reaction");
  const opened=await takeMotion(page,info,"Reactions-open");checkMotion(opened,120,false);
  await expect(page.getByRole("searchbox",{name:"Search emoji",exact:true})).toBeVisible();
  await armMotion(page,selector);await page.keyboard.press("Escape");
  const closed=await takeMotion(page,info,"Reactions-close");checkMotion(closed,120,true);checkMirrored(opened,closed);
 });
 test(`closing releases input and focus immediately ${width}`,async({page},info)=>{
  await page.setViewportSize({width,height:900});await choice(page,"Normal");
  await actions(page);
  await page.getByRole("menu").evaluate(el=>Promise.all(el.getAnimations().map(a=>a.finished.catch(()=>{}))));
  const trigger=personRow(page,worker.name).getByRole("button",{name:`Actions for ${worker.name}`,exact:true});
  const point=await page.getByRole("menu").evaluate(el=>{
   const r=el.getBoundingClientRect(),button=document.createElement("button");
   button.id="popover-motion-underlay";button.textContent="Motion underlay";
   Object.assign(button.style,{position:"fixed",left:`${r.x+r.width/2-24}px`,top:`${r.y+r.height/2-20}px`,width:"48px",height:"40px",zIndex:String(Number(getComputedStyle(document.documentElement).getPropertyValue("--z-toast"))-1)});
   button.addEventListener("click",()=>{const w=window as any;w.__popoverMotionClick={at:performance.now(),closing:!!document.querySelector('[data-ending-style],[data-closing]')};});
   document.body.append(button);return {x:r.x+r.width/2,y:r.y+r.height/2};
  });
  await armMotion(page,'[role="menu"]');await page.keyboard.press("Escape");
  expect(await trigger.evaluate(el=>document.activeElement===el),"focus returns before close finishes").toBe(true);
  await page.mouse.click(point.x,point.y);
  const click=await page.evaluate(()=>(window as any).__popoverMotionClick);
  expect(click,"underlying control receives the physical click").toBeTruthy();expect(click.closing,"click occurred while close was painted").toBe(true);
  const closed=await takeMotion(page,info,"input-released-close");checkMotion(closed,120,true);
  await page.locator("#popover-motion-underlay").evaluate(el=>el.remove());
  // Interrupt a second close by reopening the same menu, before its endpoint.
  await actions(page);
  await page.getByRole("menu").evaluate(el=>Promise.all(el.getAnimations().map(a=>a.finished.catch(()=>{}))));
  const popupID=await page.getByRole("menu").getAttribute("id");expect(popupID).toBeTruthy();
  await page.getByRole("menu").evaluate(el=>{(window as any).__popoverMotionReopenElement=el;});
  await page.keyboard.press("Escape");
  // Observe actual close progress, then read and reopen atomically inside that frame.
  const {before,after,reopened}=await trigger.evaluate((el,id)=>new Promise<{before:number;after:number;reopened:boolean}>((resolve,reject)=>{
   const timeout=setTimeout(()=>reject(new Error("no painted mid-close opacity within 1 second")),1000);
   const sample=()=>{
    const popup=document.getElementById(id!);const opacity=popup?Number(getComputedStyle(popup).opacity):NaN;
    if(opacity>0&&opacity<1){
     (el as HTMLElement).click();
     queueMicrotask(()=>{clearTimeout(timeout);const current=document.getElementById(id!);resolve({before:opacity,after:current?Number(getComputedStyle(current).opacity):-1,reopened:el.getAttribute("aria-expanded")==="true"});});
    }else requestAnimationFrame(sample);
   };requestAnimationFrame(sample);
  }),popupID);
  await expect(page.getByRole("menu")).toBeVisible();
  expect(reopened,"reopen state committed before the continuity sample").toBe(true);
  expect(before,"interruption occurs during close").toBeGreaterThan(0);expect(before).toBeLessThan(1);
  expect(Math.abs(after-before),"reopen continues from current opacity").toBeLessThan(.25);
  const identity=await page.evaluate(id=>({
   same:document.getElementById(id!)===(window as any).__popoverMotionReopenElement,
   count:document.querySelectorAll(`[id="${CSS.escape(id!)}"]`).length,
   copies:document.querySelectorAll('[data-ui-exit],[data-ui-exit-copy]').length,
  }),popupID);
  expect(identity,"reopen retains exactly one live element without a closing copy").toEqual({same:true,count:1,copies:0});
  await page.keyboard.press("Escape");await expect(page.getByRole("menu")).toHaveCount(0);
  // page-drawn suggestions reverse on their original element too.
  await closePhonePane(page);
  const box=page.getByRole("textbox",{name:"Message",exact:true});
  // Type the seeded worker mention to exercise the keyboard input path.
  const mention="@popover-motion";
  await expectComposerText(box, "");
  await box.pressSequentially(mention);const suggestions=page.locator(".mention-picker");
  await expect(suggestions).toBeVisible();
  await suggestions.evaluate(el=>{(window as any).__popoverMotionSuggestion=el;return Promise.all(el.getAnimations().map(a=>a.finished.catch(()=>{})));});
  await box.evaluate((el,prefix)=>{(window as any).__popoverMotionMentionContinuity=new Promise<{before:number;after:number}>((resolve,reject)=>{
   const old=(window as any).__popoverMotionSuggestion as HTMLElement;
   const timer=setTimeout(()=>reject(new Error("no painted mention mid-close frame")),1000);
   const sample=()=>{
    const opacity=Number(getComputedStyle(old).opacity);
    if(old.isConnected&&opacity>0&&opacity<1){
     clearTimeout(timer);
     // Same input path as a Backspace, delivered in the sampled frame so
     // automation transport cannot consume the short close interval.
     const setter=Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype,"value")!.set!;
     setter.call(el,prefix);el.dispatchEvent(new InputEvent("input",{bubbles:true,inputType:"deleteContentBackward"}));
     queueMicrotask(()=>resolve({before:opacity,after:Number(getComputedStyle(old).opacity)}));
    }else requestAnimationFrame(sample);
   };requestAnimationFrame(sample);
  });},mention.slice(0,-1));
  await box.press("Escape");
  const continuity=await page.evaluate(()=> (window as any).__popoverMotionMentionContinuity as Promise<{before:number;after:number}>);
  await expect(suggestions).toBeVisible();await expect(suggestions).not.toHaveAttribute("data-closing","");
  expect(await suggestions.evaluate(el=>el===(window as any).__popoverMotionSuggestion)).toBe(true);
  await expect(suggestions).toHaveCount(1);
  expect(Math.abs(continuity.after-continuity.before)).toBeLessThan(.25);
  // Record the setter-driven selection through a real typed key before the final single Escape.
  await box.pressSequentially(mention.slice(-1));await expectComposerText(box, mention);
  await box.press("Escape");await expect(suggestions).toHaveCount(0);await box.fill("");
 });
 test(`live settings Fast Off System and persistence ${width}`,async({page},info)=>{
  await page.setViewportSize({width,height:900});await page.emulateMedia({reducedMotion:"no-preference"});
  await openSettings(page);let settings=page.getByRole("dialog",{name:"Settings",exact:true});
  const group=settings.getByRole("radiogroup",{name:"Animations",exact:true});
  await expect(group).toBeVisible();await expect(group.getByRole("radio")).toHaveCount(4);await expect(group.getByRole("radio",{name:"System",exact:true})).toBeChecked();
  expect(await settings.locator('.ui-form-label-text').allTextContents()).toEqual(expect.arrayContaining(["Theme","Accent colour","Animations"]));
  const labels=await settings.locator('.ui-form-label-text').allTextContents();expect(labels.indexOf("Animations")).toBe(labels.indexOf("Accent colour")+1);
  await settings.getByRole("button",{name:"Close",exact:true}).click();await expect(settings).toHaveCount(0);
  for(const mode of ["Normal","Fast"] as const){
   await choice(page,mode,true);
   const short=await page.getByRole("dialog",{name:"Settings",exact:true}).evaluate(el=>{
    const seconds=(s:string)=>s.split(",").map(v=>parseFloat(v)*(v.trim().endsWith("ms")?1:1000));
    return {choice:seconds(getComputedStyle(el.querySelector(".choice-mark")!).transitionDuration),switch:seconds(getComputedStyle(el.querySelector(".switch-track")!,"::after").transitionDuration)};
   });
   for(const durations of Object.values(short))for(const duration of durations)expect(duration,"short control durations follow selected speed").toBeCloseTo(mode==="Fast"?60:120,0);
   await page.getByRole("dialog",{name:"Settings",exact:true}).getByRole("button",{name:"Close",exact:true}).click();
   await expect(page.getByRole("dialog",{name:"Settings",exact:true})).toHaveCount(0);
   await armMotion(page,'[role="menu"]');await actions(page);const rec=await takeMotion(page,info,`${mode}-open`);checkMotion(rec,mode==="Fast"?60:120,false);
   await armMotion(page,'[role="menu"]');await page.keyboard.press("Escape");checkMotion(await takeMotion(page,info,`${mode}-close`),mode==="Fast"?60:120,true);
  }
  for(const mode of ["Off","System"] as const){
   await choice(page,mode);await page.emulateMedia({reducedMotion:"reduce"});
   await actions(page);expect(await page.getByRole("menu").evaluate(el=>el.getAnimations().filter(a=>a.playState==="running"||a.pending).length)).toBe(0);
   await page.keyboard.press("Escape");
   expect(await page.locator('[role="menu"]:visible').count(),"Off closes immediately").toBe(0);
  }
  await page.emulateMedia({reducedMotion:"no-preference"});await armMotion(page,'[role="menu"]');await actions(page);checkMotion(await takeMotion(page,info,"system-restores-normal"),120,false);await page.keyboard.press("Escape");
  await page.emulateMedia({reducedMotion:"reduce"});await choice(page,"Normal");await armMotion(page,'[role="menu"]');await actions(page);checkMotion(await takeMotion(page,info,"explicit-normal-overrides-reduce"),120,false);await page.keyboard.press("Escape");
  await choice(page,"Fast");await armMotion(page,'[role="menu"]');await actions(page);checkMotion(await takeMotion(page,info,"explicit-fast-overrides-reduce"),60,false);await page.keyboard.press("Escape");
  await choice(page,"Off");
  await room.say(worker);await room.waitState(worker.member,"running","busy");
  const view=await room.open(page,worker);const running=view.locator(".worker-conversation-icon.running").first();
  await expect(running,"fixture has a running tool icon").toBeVisible();
  expect(await running.evaluate(el=>el.getAnimations().filter(a=>a.playState==="running"||a.pending).length),"Off stops ongoing worker spin").toBe(0);
  await view.getByRole("button",{name:"Close",exact:true}).click();
  for(const mode of ["Normal","Fast"] as const){
   await choice(page,mode);const panel=await room.open(page,worker);
   const chevron=panel.locator(".worker-conversation-chevron").first();await expect(chevron).toBeVisible();
   const duration=await chevron.evaluate(el=>getComputedStyle(el).transitionDuration.split(",").map(v=>parseFloat(v)*(v.trim().endsWith("ms")?1:1000)));
   for(const ms of duration)expect(ms,"existing chevrons follow the chosen speed").toBeCloseTo(mode==="Fast"?60:120,0);
   await panel.getByRole("button",{name:"Close",exact:true}).click();await expect(panel).toHaveCount(0);
  }
  await choice(page,"Off");room.release(worker,"edit");room.release(worker,"finish");await room.waitState(worker.member,"running","idle");
  await page.reload();await expect(page.locator('.connection')).toHaveAttribute('data-state','connected');
  await openSettings(page);settings=page.getByRole("dialog",{name:"Settings",exact:true});await expect(settings.getByRole("radiogroup",{name:"Animations",exact:true}).getByRole("radio",{name:"Off",exact:true})).toBeChecked();
  expect(await new AxeBuilder({page}).include('[role="dialog"]').analyze().then(r=>r.violations)).toEqual([]);
 });
}
