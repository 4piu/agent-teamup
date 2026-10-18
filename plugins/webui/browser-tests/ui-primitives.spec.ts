import AxeBuilder from "@axe-core/playwright";
import {expect,test,webkit} from "@playwright/test";

const url="http://127.0.0.1:4179/test-launch/?ui-primitives=1";
const tags=["wcag2a","wcag2aa","wcag21a","wcag21aa","wcag22aa"];
test.beforeEach(async({page})=>{await page.goto(url);await expect(page.getByRole("heading",{name:"Web UI primitives"})).toBeVisible();});

test("primitives are keyboard accessible in light and dark",async({page},info)=>{
 for(const theme of ["light","dark"]){await page.evaluate(value=>document.documentElement.dataset.theme=value,theme);await page.waitForTimeout(50);expect((await new AxeBuilder({page}).withTags(tags).analyze()).violations).toEqual([]);await page.screenshot({path:info.outputPath(`ui-primitives-${theme}-${page.viewportSize()!.width}.png`),fullPage:true});}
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
 await check(page);const browser=await webkit.launch();const context=await browser.newContext();const other=await context.newPage();try{await check(other);}finally{await browser.close();}
});
