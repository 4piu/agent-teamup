import AxeBuilder from "@axe-core/playwright";
import {expect,test,webkit} from "./csp-test";

const url=`http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}/test-launch/?ui-primitives=1`;
const tags=["wcag2a","wcag2aa","wcag21a","wcag21aa","wcag22aa"];
test.beforeEach(async({page})=>{await page.goto(url);await expect(page.getByRole("heading",{name:"Web UI primitives"})).toBeVisible();});

test("primitives are keyboard accessible in light and dark",async({page},info)=>{
 await expect(page.getByText("Disconnected. Run teamup start.",{exact:true}).first()).toBeVisible();
 for(const theme of ["light","dark"]){await page.evaluate(value=>document.documentElement.dataset.theme=value,theme);await page.waitForTimeout(50);expect((await new AxeBuilder({page}).options({resultTypes: ["violations"]}).withTags(tags).analyze()).violations).toEqual([]);await page.screenshot({path:info.outputPath(`ui-primitives-${theme}-${page.viewportSize()!.width}.png`),fullPage:true});}
 await page.locator("#ui-popover").focus();await page.keyboard.press("Enter");await expect(page.getByRole("dialog",{name:"Helpful details"})).toBeVisible();
 await page.keyboard.press("Escape");await expect(page.locator("#ui-popover")).toBeFocused();
 await page.locator("#ui-menu").focus();await page.keyboard.press("ArrowDown");await expect(page.getByRole("menu")).toBeVisible();
 await expect(page.getByRole("menuitem",{name:"Edit profile"})).toBeFocused();await page.keyboard.press("End");await expect(page.getByRole("menuitem",{name:"Remove"})).toBeFocused();
 await page.keyboard.press("e");await expect(page.getByRole("menuitem",{name:"Edit profile"})).toBeFocused();await page.keyboard.press("Enter");await expect(page.locator("#chosen")).toHaveText("edit");
 await page.locator("#ui-dialog").focus();await page.keyboard.press("Enter");await expect(page.getByRole("dialog",{name:"Native dialog"})).toBeVisible();await page.keyboard.press("Escape");await expect(page.locator("#ui-dialog")).toBeFocused();
 await page.locator("#ui-checkbox").focus();await page.keyboard.press("Space");await expect(page.locator("#ui-checkbox")).toBeChecked();
 await page.locator("#ui-switch").focus();await page.keyboard.press("Space");await expect(page.locator("#ui-switch")).toBeChecked();
 await page.locator("#ui-radio-two").focus();await page.keyboard.press("Space");await expect(page.locator("#ui-radio-two")).toBeChecked();
 await page.locator("#ui-select").focus();await page.keyboard.press("ArrowDown");await expect(page.locator("#ui-select")).toHaveValue("two");
 await page.getByRole("tab",{name:"Second"}).focus();await expect(page.getByRole("tab",{name:"Second"})).toBeFocused();
});

test("Popover and Menu retain no nodes or listeners after 50 cycles",async({page,browserName},info)=>{
 test.setTimeout(120_000);
 test.skip(browserName!=="chromium"||info.project.name!=="desktop","Chromium exposes the DOM/listener retention counters");
 const cdp=await page.context().newCDPSession(page);const counters=async()=>{await cdp.send("HeapProfiler.collectGarbage");await cdp.send("HeapProfiler.collectGarbage");return cdp.send("Memory.getDOMCounters");};
 const cycle=async(selector:string,role:"dialog"|"menu")=>{await page.locator(selector).click();await expect(page.getByRole(role)).toBeVisible();await page.keyboard.press("Escape");await expect(page.getByRole(role)).toHaveCount(0);};
 const cases=[["#ui-popover","dialog"],["#ui-menu","menu"]] as const;
 for(const [selector,role] of cases)for(let i=0;i<50;i++)await cycle(selector,role);await page.waitForTimeout(250);const before=await counters();
 for(const [selector,role] of cases)for(let i=0;i<50;i++)await cycle(selector,role);await page.waitForTimeout(250);const after=await counters();
 expect({retainedNodes:Math.max(0,after.nodes-before.nodes),retainedListeners:Math.max(0,after.jsEventListeners-before.jsEventListeners)}).toEqual({retainedNodes:0,retainedListeners:0});
});

test("CSP stays unchanged with zero violations in Chromium and WebKit",async({page,browserName},info)=>{
 test.skip(browserName!=="chromium"||info.project.name!=="desktop","one cross-engine oracle is sufficient");
 const check=async(p:import("@playwright/test").Page)=>{await p.addInitScript(()=>{(window as unknown as {__csp:string[]}).__csp=[];document.addEventListener("securitypolicyviolation",event=>(window as unknown as {__csp:string[]}).__csp.push(event.violatedDirective));});const response=await p.goto(url);await p.locator("#ui-menu").click();await p.getByRole("menu").waitFor();const csp=response?.headers()["content-security-policy"]??"";expect(csp).toContain("style-src 'self'");expect(csp).toContain("script-src 'self'");expect(csp).not.toMatch(/unsafe-inline|nonce-/);expect(await p.evaluate(()=>(window as unknown as {__csp:string[]}).__csp)).toEqual([]);};
 await check(page);const browser=await webkit.launch({args:[]});const context=await browser.newContext();const other=await context.newPage();try{await check(other);}finally{await browser.close();}
});

test("Sheet traps focus and closes on Esc, the backdrop and a swipe down from the handle",async({page})=>{
 const open=async()=>{await page.locator("#ui-sheet").click();await expect(page.getByRole("dialog",{name:"Message actions"})).toBeVisible();};
 await open();
 const sheet=page.getByRole("dialog",{name:"Message actions"});
 for(let i=0;i<5;i++)await page.keyboard.press("Tab");
 expect(await sheet.evaluate(element=>element.contains(document.activeElement))).toBe(true);
 await page.keyboard.press("Escape");await expect(sheet).toHaveCount(0);await expect(page.locator("#ui-sheet")).toBeFocused();
 await open();await page.mouse.click(5,5);await expect(sheet).toHaveCount(0);
 await open();
 // This case drives a physical swipe from measured coordinates: read them after
 // the opening transform finishes, so the handle cannot move away before down.
 await sheet.evaluate(el=>Promise.all(el.getAnimations().map(a=>a.finished.catch(()=>{}))));
 const handle=await sheet.locator(".ui-sheet-grab").boundingBox();
 await page.mouse.move(handle!.x+handle!.width/2,handle!.y+handle!.height/2);await page.mouse.down();await page.mouse.move(handle!.x+handle!.width/2,handle!.y+20);await page.mouse.up();
 await expect(sheet).toBeVisible();
 await page.mouse.move(handle!.x+handle!.width/2,handle!.y+handle!.height/2);await page.mouse.down();await page.mouse.move(handle!.x+handle!.width/2,handle!.y+handle!.height/2+120,{steps:5});await page.mouse.up();
 await expect(sheet).toHaveCount(0);
 await open();await sheet.getByRole("button",{name:"Reply"}).click();await expect(page.locator("#chosen")).toHaveText("Sheet reply");await expect(sheet).toHaveCount(0);
});

test("a list row opens from anywhere on it, and its trailing actions are reached by Tab without opening it",async({page})=>{
 const row=page.locator(".ui-list-row").first(),other=page.locator(".ui-list-row").nth(1);
 await row.click({position:{x:300,y:40}});await expect(page).toHaveURL(/#row-one$/);
 await other.click({position:{x:200,y:20}});await expect(page.locator("#chosen")).toHaveText("Opened attachment");
 await page.locator("#chosen").evaluate(element=>{element.textContent="Nothing selected";});
 await page.getByRole("link",{name:/^Codex-PM: AT-84/}).focus();await page.keyboard.press("Tab");
 await page.getByRole("button",{name:"Attachment.png: 2.4 MB"}).focus();await page.keyboard.press("Tab");await expect(page.getByRole("button",{name:"Download Attachment.png"})).toBeFocused();
 await page.keyboard.press("Tab");await expect(page.getByRole("button",{name:"Delete Attachment.png"})).toBeFocused();
 await page.getByRole("button",{name:"Download Attachment.png"}).click();await expect(page.locator("#chosen")).toHaveText("Nothing selected");
 await page.getByRole("link",{name:/^Codex-PM: AT-84/}).focus();await expect(row).not.toHaveCSS("outline-style","solid");await page.keyboard.press("Tab");await expect(page.getByRole("button",{name:"Attachment.png: 2.4 MB"})).toBeFocused();await expect(other).toHaveCSS("outline-style","solid");
});

test("Alert actions fire and an Alert dismisses",async({page})=>{
 await page.getByRole("button",{name:"Try again"}).click();await expect(page.locator("#chosen")).toHaveText("Try again");
 await page.getByRole("button",{name:"Use theirs"}).click();await expect(page.locator("#chosen")).toHaveText("Use theirs");
 await page.getByRole("button",{name:"Dismiss"}).click();await expect(page.locator("#chosen")).toHaveText("Dismissed");
 await expect(page.getByRole("region",{name:"Notices"}).getByRole("alert")).toHaveCount(1);
});
