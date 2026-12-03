import {openSettings as openRoomSettings} from "./phone-controls";
import AxeBuilder from "./axe";
import {expect,test,type Page}from "@playwright/test";
const mock=`http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}`,prefix="/test-launch/";
async function code(page:Page){return(await(await page.request.get(`${mock}/test/auth`)).json()).code;}
async function pair(page:Page){await page.goto(`${mock}${prefix}`);await page.getByRole("textbox",{name:"Enter code",exact:true}).fill(await code(page));await page.getByRole("button",{name:"Pair browser",exact:true}).click();await page.getByRole("textbox",{name:"Browser name",exact:true}).fill("Current browser");await page.getByRole("button",{name:"Save and continue",exact:true}).click();await expect(page.locator(".connection")).toHaveAttribute("data-state","connected");}
async function settings(page:Page){await openRoomSettings(page);await page.getByRole("tab",{name:"Access",exact:true}).click();await expect(page.getByRole("region",{name:"Trusted browsers",exact:true})).toBeVisible();}
test.beforeEach(async({request})=>{await request.post(`${mock}/test/reset`);await request.post(`${mock}/test/seed-demo`);});
for(const theme of ["light","dark"]as const)test(`trusted browser default empty error and many-row layout in ${theme}`,async({page},info)=>{
 await page.emulateMedia({colorScheme:theme});await page.setViewportSize({width:320,height:640});await page.goto(`${mock}${prefix}`);
 await expect(page.getByRole("textbox",{name:"Enter code",exact:true})).toBeVisible();await page.screenshot({path:info.outputPath(`pairing-empty-${theme}.png`)});
 await page.getByRole("textbox",{name:"Enter code",exact:true}).fill("ZZZZ-ZZZZ");await page.getByRole("button",{name:"Pair browser",exact:true}).click();await expect(page.getByRole("alert")).toContainText("not correct");await expect(page.getByRole("alert")).not.toContainText(/\(\d{3}\)/);await page.screenshot({path:info.outputPath(`pairing-error-${theme}.png`)});
 const controls=await page.locator(".pairing-form input").evaluateAll(inputs=>inputs.map(input=>({height:input.getBoundingClientRect().height,font:Number.parseFloat(getComputedStyle(input).fontSize)})));for(const control of controls){expect(control.height).toBeGreaterThanOrEqual(32);expect(control.font).toBeGreaterThanOrEqual(14);}
 await pair(page);await settings(page);
 const name=page.locator(".trusted-browser-name");await expect(name).toHaveText("Current browser");
 const geometry=await name.evaluate(element=>({client:element.clientWidth,scroll:element.scrollWidth}));expect(geometry.client).toBeGreaterThan(0);
 const times=await page.locator(".trusted-browser-times time").evaluateAll(elements=>elements.map(element=>{const time=element as HTMLTimeElement;return{client:time.clientWidth,scroll:time.scrollWidth,title:time.title,dateTime:time.dateTime};}));
 for(const time of times){expect(time.scroll).toBeLessThanOrEqual(time.client+1);expect(time.dateTime).toMatch(/^\d{4}-\d{2}-\d{2}T/);expect(time.title).toContain(String(new Date(time.dateTime).getFullYear()));expect(time.title).toMatch(/\d:\d{2}/);}
 await info.attach("default-name-time-control-geometry.json",{body:JSON.stringify({geometry,times,controls},null,2),contentType:"application/json"});
 await page.screenshot({path:info.outputPath(`trusted-default-${theme}.png`)});
 await page.getByRole("dialog",{name:"Settings",exact:true}).getByRole("button",{name:"Close",exact:true}).click();
 for(let index=0;index<140;index++){
  const paired=await page.request.post(`${mock}${prefix}pair`,{headers:{Origin:mock},data:{name:`${index} `+"長いブラウザー名".repeat(12),code:await code(page)}});expect(paired.ok()).toBe(true);
 }
 // API fixture pairing changes this context's cookie; return activates its
 // latest real grant. No synthetic rows or compatibility trust are inserted.
 await page.reload();await expect(page.locator(".connection")).toHaveAttribute("data-state","connected");await settings(page);
 await expect(page.locator(".trusted-browser-list > li")).toHaveCount(141);const last=page.locator(".trusted-browser-list > li").last();await last.scrollIntoViewIfNeeded();await expect(last.locator(".trusted-browser-name")).toBeVisible();
 expect(await page.evaluate(()=>document.documentElement.scrollWidth)).toBeLessThanOrEqual(320);expect((await new AxeBuilder({page}).options({resultTypes: ["violations"]}).withTags(["wcag2a","wcag2aa","wcag21aa"]).analyze()).violations).toEqual([]);
 await page.screenshot({path:info.outputPath(`trusted-many-narrow-${theme}.png`)});
 const lastName=await last.locator(".trusted-browser-name").innerText();
 await last.getByRole("button",{name:`Rename ${lastName}`,exact:true}).click();const input=last.getByRole("textbox");await expect(input).toBeFocused();await input.fill("Keyboard rename");await input.press("Enter");await expect(last.locator(".trusted-browser-name")).toHaveText("Keyboard rename");
 await last.getByRole("button",{name:"Revoke Keyboard rename",exact:true}).click();await expect(page.getByRole("dialog",{name:"Revoke Keyboard rename?",exact:true})).toBeVisible();await page.screenshot({path:info.outputPath(`trusted-revoke-${theme}.png`)});
});
