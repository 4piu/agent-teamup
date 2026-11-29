import {expect, test, type Page, type APIRequestContext} from "./csp-test";
const port=process.env.TEAMUP_MOCK_PORT??"4179",control=`http://127.0.0.1:${port}`,origin=`http://${process.env.TEAMUP_MOCK_HOST??"at356.test"}:${port}`;
const note="Notifications can't work at this address. Open the page with https, or on this computer.";
async function load(page:Page,request:APIRequestContext){
 await request.post(`${control}/test/reset`);await request.post(`${control}/test/seed-demo`);
 const auth=await(await request.get(`${control}/test/auth`)).json();await page.goto(`${origin}${auth.public_prefix}`);
 await page.getByRole("textbox",{name:"Enter code",exact:true}).fill(auth.code);await page.getByRole("button",{name:"Pair browser",exact:true}).click();await page.getByRole("textbox",{name:"Browser name",exact:true}).fill("AT-356 phone acceptance");await page.getByRole("button",{name:"Save and continue",exact:true}).click();await expect(page.locator(".connection")).toHaveAttribute("data-state","connected");
}
test.afterAll(async({request})=>{await request.post(`${control}/test/reset`);});
test.describe("AT-356 touch-only phone",()=>{
 test.use({viewport:{width:390,height:844},isMobile:true,hasTouch:true});
 for(const theme of ["light","dark"] as const){
  test(`AT-356 B-1 outside tap closes each drawer without click-through ${theme}`,async({page,request},info)=>{
   test.skip(info.project.name==="phone","Own phone configuration");await page.emulateMedia({colorScheme:theme});await load(page,request);
   for(const name of ["Channels","Members"]){
    const toggle=page.getByRole("button",{name,exact:true}),scrim=page.locator(".drawer-scrim"),close=page.getByRole("button",{name:"Close side panel",exact:true});if(await toggle.getAttribute("aria-expanded")==="true"){await close.dispatchEvent("click");await expect(scrim).not.toBeVisible();}
    await toggle.click();await expect(scrim).toBeVisible();await close.dispatchEvent("click");await expect(scrim).not.toBeVisible();await expect(toggle).toBeFocused();
    await toggle.click();await expect(page.locator(".drawer-scrim")).toBeVisible();
    const pane=page.locator(name==="Channels"?"#channel-panel":"#roster-panel"),b=(await pane.boundingBox())!;const x=b.x>1?2:388;
    await page.evaluate(()=>{(window as unknown as {at356Clicks:string[]}).at356Clicks=[];document.addEventListener("click",e=>{(window as unknown as {at356Clicks:string[]}).at356Clicks.push((e.target as Element).className);},{once:true,capture:true});});
    await page.touchscreen.tap(x,500);await expect(scrim).not.toBeVisible();await expect(toggle).toBeFocused();expect(await page.evaluate(()=>(window as unknown as {at356Clicks:string[]}).at356Clicks)).toEqual([expect.stringContaining("drawer-scrim")]);
    expect((await(await request.get(`${control}/test/message-attempts`)).json()).admissions).toBe(0);
   }
  });
  test(`AT-356 B-2 insecure bell answers a touch ${theme}`,async({page,request},info)=>{
   test.skip(info.project.name==="phone","Own phone configuration");await page.emulateMedia({colorScheme:theme});await load(page,request);expect(new URL(page.url()).hostname).not.toMatch(/localhost|^127\./);expect(await page.evaluate(()=>isSecureContext)).toBe(false);
   await page.getByRole("button",{name:"More",exact:true}).tap();
   const notifications=page.getByRole("menuitem",{name:/^Notifications\b/});
   await expect(notifications.locator(".ui-menu-detail")).toHaveText(note);
   await notifications.tap();await expect(notifications.locator(".ui-menu-detail")).toHaveText(note);
   await page.screenshot({path:info.outputPath(`bell-${theme}.png`)});await page.touchscreen.tap(5,400);await expect(page.getByRole("menu")).not.toBeVisible();
   await page.getByRole("button",{name:"More",exact:true}).tap();await expect(notifications.locator(".ui-menu-detail")).toHaveText(note);await page.keyboard.press("Escape");
   await expect(page.locator("#composer-keys")).toHaveCount(0);await expect(page.getByRole("textbox",{name:"Message",exact:true})).not.toHaveAttribute("aria-describedby",/composer-keys/);
  });
  test(`AT-356 B-3 keyboard viewport restores without a gap ${theme}`,async({page,request},info)=>{
   test.skip(info.project.name==="phone","Own phone configuration");await page.emulateMedia({colorScheme:theme});await load(page,request);await page.getByRole("textbox",{name:"Message",exact:true}).focus();
   const cdp=await page.context().newCDPSession(page);await cdp.send("Emulation.setDeviceMetricsOverride",{width:390,height:490,deviceScaleFactor:1,mobile:true});
   await expect.poll(()=>page.evaluate(()=>Math.abs(document.querySelector(".composer")!.getBoundingClientRect().bottom-((visualViewport?.height??innerHeight)+(visualViewport?.offsetTop??0))))).toBeLessThanOrEqual(1);
   const small=(await page.locator("#message-scroller").boundingBox())!.height;await page.screenshot({path:info.outputPath(`keyboard-${theme}.png`)});
   await cdp.send("Emulation.setDeviceMetricsOverride",{width:390,height:844,deviceScaleFactor:1,mobile:true});await expect.poll(()=>page.locator("#message-scroller").evaluate(el=>el.getBoundingClientRect().height)).toBeGreaterThan(small+300);
   await expect.poll(()=>page.locator(".composer").evaluate(el=>Math.abs(el.getBoundingClientRect().bottom-844))).toBeLessThanOrEqual(1);await cdp.detach();
  });
 }
});
for(const width of [1440,390])test(`AT-356 B-4 one outside click dismisses a closed select popover ${width}`,async({page,request},info)=>{
 test.skip(info.project.name==="phone","Own widths");await page.setViewportSize({width,height:844});await load(page,request);
 if(width===390)await page.getByRole("button",{name:"Channels",exact:true}).click();await page.getByRole("button",{name:"Your status",exact:true}).click();const select=page.getByRole("combobox",{name:"Away after idle",exact:true});await expect(select).toBeVisible();const option=await select.locator("option").last().getAttribute("value");await select.selectOption(option!);await select.focus();
 const pop=page.locator(".status-popover"),box=(await pop.boundingBox())!;const y=box.y>20?5:Math.min(830,box.y+box.height+10);await page.mouse.click(width-2,y);await expect(select).toHaveCount(0);
});
