import {expectComposerText} from "./composer-editor-helpers";
import {openSettings as openRoomSettings} from "./phone-controls";
import {beginBrowserRename} from "./trusted-browser-helpers";
const trustedClientsURL = (url: URL) => url.pathname.endsWith("/trusted-clients");
const trustedPolicyURL = (url: URL) => url.pathname.endsWith("/trusted-clients/policy");
const pairingCodeURL = (url: URL) => url.pathname.endsWith("/pairing-code");
import {expect, test, type Page} from "./csp-test";
const mock=`http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}`, prefix="/test-launch/";
async function fixture(page:Page,p=prefix){return (await page.request.get(`${mock}/test/auth?prefix=${encodeURIComponent(p)}`)).json();}
async function pair(page:Page,name="My browser",p=prefix){
 const state=await fixture(page,p);await page.goto(`${mock}${p}`);
 await page.getByRole("textbox",{name:"Enter code",exact:true}).fill(state.code);
 await page.getByRole("button",{name:"Pair browser",exact:true}).click();
 await page.getByRole("textbox",{name:"Browser name",exact:true}).fill(name);
 await page.getByRole("button",{name:"Save and continue",exact:true}).click();
 await expect(page.locator(".connection")).toHaveAttribute("data-state","connected");return state;
}
async function settings(page:Page){await openRoomSettings(page);await page.getByRole("tab",{name:"Access",exact:true}).click();await expect(page.getByRole("region",{name:"Trusted browsers",exact:true})).toBeVisible();}
async function visibility(page:Page,value:"hidden"|"visible"){await page.evaluate(value=>{Object.defineProperty(document,"visibilityState",{configurable:true,value});document.dispatchEvent(new Event("visibilitychange"));},value);}
test.beforeEach(async({request})=>{await request.post(`${mock}/test/reset`);await request.post(`${mock}/test/seed-demo`);});
test("public entry pairs once and returns with only a locator, no legacy request or bearer storage",async({page})=>{
 const paths:string[]=[];page.on("request",request=>paths.push(new URL(request.url()).pathname));
 await page.goto(`${mock}${prefix}#old-secret`);await expect(page.getByRole("button",{name:"Pair browser",exact:true})).toBeVisible();
 expect(paths.some(path=>path.includes("/api/")||path.endsWith("/bootstrap"))).toBe(false);expect(new URL(page.url()).hash).toBe("");
 const state=await pair(page);const path=new URL(page.url()).pathname;expect(path).toBe(prefix);
 const storage=await page.evaluate(()=>({local:{...localStorage},session:{...sessionStorage},cookies:document.cookie}));
 expect(Object.values(storage.local)).toContain(state.path);expect(JSON.stringify(storage)).not.toContain("fixture-credential");expect(storage.cookies).not.toContain("teamup_fixture");
 const calls=(await fixture(page)).calls;const activation=calls.findIndex((call:{path:string})=>call.path.endsWith("browser-session:activate"));const firstRoom=calls.findIndex((call:{path:string})=>call.path.includes("/api/"));expect(activation).toBeGreaterThan(-1);expect(firstRoom).toBeGreaterThan(activation);
 await page.goto(`${mock}${prefix}`);await expect(page.locator(".connection")).toHaveAttribute("data-state","connected");expect(new URL(page.url()).pathname).toBe(prefix);
 await settings(page);await expect(page.locator(".trusted-browser-name")).toHaveText("My browser");
});
test("legal c-shaped public prefixes and nested authenticated paths remain distinct",async({page})=>{
 const p=`/projects/c/${"a".repeat(43)}/`;await page.request.post(`${mock}/test/auth`,{data:{prefix:p}});await pair(page,"Prefixed browser",p);
 expect(new URL(page.url()).pathname).toBe(p);await page.goto(`${mock}${p}`);await expect(page.locator(".connection")).toHaveAttribute("data-state","connected");
});
test("two browsers rename, conflict, revoke another browser and self-revoke",async({page,browser})=>{
 await pair(page,"First browser");const context=await browser.newContext();const other=await context.newPage();await pair(other,"Second browser");
 await settings(page);await settings(other);
 await (await beginBrowserRename(page,"Second browser")).fill("Renamed second");await page.getByRole("button",{name:"Save",exact:true}).click();await expect(page.getByText("Renamed second",{exact:true})).toBeVisible();
 await (await beginBrowserRename(other,"First browser")).fill("Conflicted edit");await other.getByRole("button",{name:"Save",exact:true}).click();await expect(other.getByRole("alert")).toContainText("changed elsewhere");
 await page.locator(".trusted-browser-list > li").filter({hasText:"Renamed second"}).getByRole("button",{name:"Revoke Renamed second",exact:true}).click();await page.getByRole("dialog",{name:"Revoke Renamed second?",exact:true}).getByRole("button",{name:"Revoke",exact:true}).click();await expect(other.getByRole("dialog",{name:"Browser connection",exact:true})).toBeVisible();
 await expect(page.locator(".connection")).toHaveAttribute("data-state","connected");await page.locator(".trusted-browser-list > li").filter({hasText:"First browser"}).getByRole("button",{name:"Revoke First browser",exact:true}).click();await page.getByRole("dialog",{name:"Revoke First browser?",exact:true}).getByRole("button",{name:"Revoke",exact:true}).click();await expect(page.getByRole("link",{name:"Open project address",exact:true})).toBeVisible();await context.close();
});
test("uncertain pair does not resubmit and retains exact manual repair",async({page})=>{
 await page.goto(`${mock}${prefix}`);const state=await fixture(page);let attempts=0;
 await page.route("**/pair",async route=>{attempts++;await route.fetch();await route.abort("failed");});
 await page.getByRole("textbox",{name:"Enter code",exact:true}).fill(state.code);await page.getByRole("button",{name:"Pair browser",exact:true}).click();
 await expect(page.getByRole("alert")).toHaveText("Pairing may have worked. Go back to the project, or enter the new code.");expect(attempts).toBe(1);expect((await fixture(page)).view.clients).toHaveLength(1);await expect(page.getByRole("button",{name:"Pair browser",exact:true})).toBeEnabled();expect(attempts).toBe(1);
});
test("visible return gates acknowledgments, resync and uploads behind activation while retaining draft",async({page})=>{
 await pair(page);
 if (page.viewportSize()!.width < 600) {await page.getByRole("button",{name:"Members",exact:true}).click();await page.getByRole("button",{name:"Close",exact:true}).click();}
 await page.getByRole("textbox",{name:"Message",exact:true}).fill("Kept draft");
 // Let reads admitted by the initial ready generation finish before the
 // hidden/visible boundary. The assertion below is about work admitted by
 // visible return, not an older hosts read completing late.
 await expect.poll(async()=>((await fixture(page)).calls as {path:string}[]).filter(call=>call.path.endsWith("/api/v1/hosts")).length).toBeGreaterThanOrEqual(1);
 await visibility(page,"hidden");
 const before=(await fixture(page)).calls.length;let release!:()=>void;const held=new Promise<void>(done=>{release=done;});let entered!:()=>void;const scheduled=new Promise<void>(done=>{entered=done;});
 await page.route("**/browser-session:activate",async route=>{entered();await held;await route.continue();});await visibility(page,"visible");await scheduled;
 const whileHeld=(await fixture(page)).calls.slice(before);expect(whileHeld.filter((call:{path:string})=>call.path.includes("/api/")||call.path.endsWith("browser-presence"))).toEqual([]);
 release();await expect(page.getByRole("dialog",{name:"Browser connection",exact:true})).toHaveCount(0);await expectComposerText(page.getByRole("textbox",{name:"Message",exact:true}), "Kept draft");const after=(await fixture(page)).calls.slice(before);expect(after[0].path).toMatch(/browser-session:activate$/);expect(after.some((call:{path:string})=>call.path.endsWith("api/v1/snapshot"))).toBe(true);
});
test("background use never renews activation; expired return stops foreground calls",async({page})=>{
 const state=await pair(page);const first=(await fixture(page)).view.clients[0];await visibility(page,"hidden");
 await page.evaluate(async()=>{await fetch("pairing-code");await fetch("browser-session");});const unchanged=(await fixture(page)).view.clients[0];expect(unchanged.last_activated_at).toBe(first.last_activated_at);
 await page.request.post(`${mock}/test/auth`,{data:{expire:first.id}});const before=(await fixture(page)).calls.length;await visibility(page,"visible");await expect(page.getByRole("dialog",{name:"Browser connection",exact:true})).toContainText("unused too long");const calls=(await fixture(page)).calls.slice(before);expect(calls.some((call:{path:string})=>call.path.includes("/api/"))).toBe(false);expect(calls.filter((call:{path:string})=>call.path.endsWith("browser-session:activate"))).toHaveLength(1);expect(state.path).toContain("/c/");
});
test("launcher activation loss re-activates silently once, with no overlay and no reconnect activation loop",async({page})=>{
 await pair(page);const activations=async()=>((await fixture(page)).calls as {path:string}[]).filter(call=>call.path.endsWith("browser-session:activate")).length;
 expect(await activations()).toBe(1);await page.request.post(`${mock}/test/auth`,{data:{restart:true}});
 await expect.poll(activations,{timeout:20_000}).toBe(2);await page.waitForTimeout(3000);expect(await activations()).toBe(2);
 await expect(page.getByRole("dialog",{name:"Browser connection",exact:true})).toHaveCount(0);await expect(page.locator(".connection")).toHaveAttribute("data-state","connected");
});
test("lockout feedback preserves trusted use and settings at narrow width",async({page},info)=>{
 await page.setViewportSize({width:320,height:640});await pair(page,"Long remembered browser "+"名".repeat(80));
 for(let index=0;index<10;index++)await page.request.post(`${mock}${prefix}pair`,{headers:{Origin:mock},data:{name:"Wrong code browser",code:"ZZZZ-ZZZZ"}});
 await settings(page);await expect(page.locator(".pairing-code-state")).toHaveText(/^Locked · Reopens in \d+:\d\d$/);await expect(page.getByLabel("Current pairing code",{exact:true})).toHaveCount(0);await expect(page.getByText(/Reopens/)).toBeVisible();expect(await page.evaluate(()=>document.documentElement.scrollWidth)).toBeLessThanOrEqual(320);
});

test("direct root entry pairs and remembers the root project separately",async({page})=>{
 await page.request.post(`${mock}/test/auth`,{data:{prefix:"/"}});await pair(page,"Direct browser","/");expect(new URL(page.url()).pathname).toBe("/");await page.goto(`${mock}/`);await expect(page.locator(".connection")).toHaveAttribute("data-state","connected");
});
test("stale remembered path and wrong-project proof stay manual without activation or room traffic",async({page})=>{
 const state=await fixture(page);const key=`teamup:browser-locator:${JSON.stringify([state.project_id,prefix])}`,stale=`${prefix}c/${"x".repeat(43)}/`;
 await page.addInitScript(({key,stale})=>localStorage.setItem(key,stale),{key,stale});await page.goto(`${mock}${prefix}`);await expect(page.getByRole("alert")).toHaveText("Pair this browser again with the current code.");
 expect((await fixture(page)).calls.some((call:{path:string})=>call.path.includes("/api/")||call.path.endsWith(":activate"))).toBe(false);
 await page.route("**/browser-session",route=>route.fulfill({json:{project_id:"wrong-project",client_id:`wcl_${"a".repeat(32)}`,activation_required:true}}));await page.reload();await expect(page.getByRole("alert")).toHaveText("Pair this browser again with the current code.");expect((await fixture(page)).calls.some((call:{path:string})=>call.path.endsWith(":activate"))).toBe(false);
});
test("unavailable storage gives honest manual pairing and in-memory continuation",async({page})=>{
 await page.addInitScript(()=>Object.defineProperty(window,"localStorage",{configurable:true,get(){throw new DOMException("blocked","SecurityError");}}));
 const state=await fixture(page);await page.goto(`${mock}${prefix}`);await expect(page.getByRole("status")).toHaveText("This browser can't save the address. Reloading may need pairing again.");
 await page.getByRole("textbox",{name:"Enter code",exact:true}).fill(state.code);await page.getByRole("button",{name:"Pair browser",exact:true}).click();await page.getByRole("textbox",{name:"Browser name",exact:true}).fill("Manual browser");await page.getByRole("button",{name:"Save and continue",exact:true}).click();await expect(page.locator(".connection")).toHaveAttribute("data-state","connected");await expect(page.getByRole("status").filter({hasText:"This browser can't save the address. Reloading may need pairing again."})).toBeVisible();expect(new URL(page.url()).pathname).toBe(prefix);
});
test("rapid hidden returns coalesce into one activation and never remount the draft or show the overlay",async({page})=>{
 await pair(page);const draft=page.getByRole("textbox",{name:"Message",exact:true});await draft.fill("Same draft node");const identity=await draft.elementHandle();
 let count=0;let release!:()=>void;const held=new Promise<void>(done=>release=done);let entered!:()=>void;const first=new Promise<void>(done=>entered=done);
 await page.route("**/browser-session:activate",async route=>{count++;entered();await held;await route.continue();});
 await visibility(page,"hidden");await visibility(page,"visible");await first;await visibility(page,"hidden");await visibility(page,"visible");await visibility(page,"hidden");await visibility(page,"visible");
 await expect(page.getByRole("dialog",{name:"Browser connection",exact:true})).toHaveCount(0);expect(await identity!.evaluate(node=>node.isConnected)).toBe(true);
 const response=page.waitForResponse(response=>response.url().endsWith("browser-session:activate"));release();await response;
 await expect(page.getByRole("dialog",{name:"Browser connection",exact:true})).toHaveCount(0);await expectComposerText(draft, "Same draft node");expect(await identity!.evaluate(node=>node===document.querySelector("#composer-text"))).toBe(true);expect(count).toBe(1);
});

test("policy UI retains int64 days, explicit conflicts and the existing draft",async({page})=>{
 await pair(page);await page.getByRole("textbox",{name:"Message",exact:true}).fill("Policy keeps this draft");await settings(page);
 let submitted="";
 await page.route(trustedPolicyURL,async route=>{submitted=route.request().postData()??"";const state=await fixture(page);await route.fulfill({status:200,contentType:"application/json",body:`{"revision":${state.view.revision+1},"default_expire_after_days":9223372036854775807}`});});
 // Choosing a preset saves at once. The stored value the server answers with (int64 max) is not a preset, so it shows as the current value, exactly.
 const automatic=page.getByRole("switch",{name:"Automatically revoke if inactive",exact:true});await automatic.click();await page.getByRole("combobox",{name:"After",exact:true}).selectOption("7");
 await expect.poll(()=>submitted).toContain('"default_expire_after_days":7');
 await expect(page.getByRole("combobox",{name:"After",exact:true}).locator("option:checked")).toHaveText("9223372036854775807 days (current)");
 await page.getByRole("dialog",{name:"Settings",exact:true}).getByRole("button",{name:"Close",exact:true}).click();await expectComposerText(page.getByRole("textbox",{name:"Message",exact:true}), "Policy keeps this draft");
});
test("network loss on return is retried once silently, then offers explicit retry without revocation or further automatic activation",async({page})=>{
 await pair(page);await page.getByRole("textbox",{name:"Message",exact:true}).fill("Network keeps this draft");await visibility(page,"hidden");let attempts=0;
 await page.route("**/browser-session:activate",async route=>{attempts++;if(attempts<=2)await route.abort("failed");else await route.continue();});
 await visibility(page,"visible");await expect(page.getByRole("dialog",{name:"Browser connection",exact:true})).toContainText("Can't reach the room.");expect(attempts).toBe(2);expect((await fixture(page)).view.clients).toHaveLength(1);
 await page.waitForTimeout(2500);expect(attempts).toBe(2);
 await page.getByRole("button",{name:"Try again",exact:true}).click();await expect(page.getByRole("dialog",{name:"Browser connection",exact:true})).toHaveCount(0);expect(attempts).toBe(3);await expectComposerText(page.getByRole("textbox",{name:"Message",exact:true}), "Network keeps this draft");
});

test("retained composer multipart waits for successful return activation",async({page})=>{
 await pair(page);await page.getByRole("textbox",{name:"Message",exact:true}).fill("Queued multipart");await page.getByLabel("Choose attachments",{exact:true}).setInputFiles({name:"activation.txt",mimeType:"text/plain",buffer:Buffer.from("gated attachment")});await expect(page.getByRole("button",{name:"Send message",exact:true})).toBeEnabled();
 await visibility(page,"hidden");let release!:()=>void,entered!:()=>void;const held=new Promise<void>(done=>release=done),scheduled=new Promise<void>(done=>entered=done);
 await page.route("**/browser-session:activate",async route=>{entered();await held;await route.continue();});await visibility(page,"visible");await scheduled;
 let uploads=0;page.on("request",request=>{if(request.method()==="POST"&&new URL(request.url()).pathname.endsWith("/api/v1/messages"))uploads++;});
 // Exercise the retained form handler while the UI is inert, so the transport
 // boundary itself must hold the real multipart operation, not just clicks.
 await page.locator("form.composer").evaluate(form=>(form as HTMLFormElement).requestSubmit());await expect(page.getByRole("button",{name:"Sending…",exact:true,includeHidden:true})).toHaveCount(1);expect(uploads).toBe(0);
 release();await expect.poll(async()=>(await(await page.request.get(`${mock}/test/last-message`)).json())?.content?.text).toBe("Queued multipart");expect(uploads).toBe(1);
});

test("auth repair owns keyboard focus over retained Settings and restores draft focus after retry",async({page})=>{
 await pair(page);const draft=page.getByRole("textbox",{name:"Message",exact:true});await draft.fill("Focus stays with this draft");await draft.focus();await visibility(page,"hidden");let attempts=0;
 await page.route("**/browser-session:activate",async route=>{if(++attempts<=2)await route.abort("failed");else await route.continue();});await visibility(page,"visible");const retry=page.getByRole("button",{name:"Try again",exact:true});await expect(retry).toBeFocused();await page.keyboard.press("Enter");await expect(page.getByRole("dialog",{name:"Browser connection",exact:true})).toHaveCount(0);await expect(draft).toBeFocused();await expectComposerText(draft, "Focus stays with this draft");
 await settings(page);const current=(await fixture(page)).view.clients[0];await page.request.post(`${mock}/test/auth`,{data:{restart:true,expire:current.id}});const repair=page.getByRole("link",{name:"Open project address",exact:true});await expect(repair).toBeFocused();await page.keyboard.press("Tab");await expect(repair).toBeFocused();await page.keyboard.press("Shift+Tab");await expect(repair).toBeFocused();await page.keyboard.press("Enter");
 // The refused activation was the expired client's, so the launcher removed it: the project address now asks to pair again.
 await expect(page.getByRole("textbox",{name:"Enter code",exact:true})).toBeVisible();expect(current.id).toMatch(/^wcl_/);
});

test("untrusted authenticated bookmark returns to ordinary repair without an HTTP suffix",async({page})=>{
 const state=await fixture(page);await page.goto(`${mock}${state.path}`);await expect(page.getByRole("textbox",{name:"Enter code",exact:true})).toBeVisible();await expect(page.getByRole("alert")).not.toContainText(/\(\d{3}\)/);expect(new URL(page.url()).pathname).toBe(prefix);expect((await fixture(page)).calls.some((call:{path:string})=>call.path.includes("/api/")||call.path.endsWith(":activate"))).toBe(false);
});
test("rename retains allowed FEFF characters and uses server whitespace semantics",async({page})=>{
 await pair(page);await settings(page);const name="\ufeffLaptop\ufeff";await (await beginBrowserRename(page,"My browser")).fill(name);await page.getByRole("button",{name:"Save",exact:true}).click();await expect(page.locator(".trusted-browser-name")).toHaveJSProperty("textContent",name);expect((await fixture(page)).view.clients[0].name).toBe(name);
});

test("Settings name box shows Save and Cancel only when edited, Revoke Cancel keeps focus, and an unchanged normalized Save avoids a write",async({page},info)=>{
 await page.setViewportSize({width:info.project.name==="phone"?320:1280,height:800});await pair(page);await settings(page);
 const region=page.getByRole("region",{name:"Trusted browsers",exact:true});
 const displayed=region.locator(".trusted-browser-name");
 await expect(displayed).toHaveText("My browser");await expect(region.getByRole("button",{name:"Save",exact:true})).toHaveCount(0);await expect(region.getByRole("button",{name:"Cancel",exact:true})).toHaveCount(0);
 const name=await beginBrowserRename(page,"My browser");await name.fill("Edited");await expect(region.getByRole("button",{name:"Save",exact:true})).toBeVisible();await region.getByRole("button",{name:"Cancel",exact:true}).focus();await page.keyboard.press("Enter");await expect(displayed).toHaveText("My browser");await expect(name).toHaveCount(0);await expect(region.getByRole("button",{name:"Rename My browser",exact:true})).toBeFocused();await expect(region.getByRole("button",{name:"Save",exact:true})).toHaveCount(0);
 const before=await fixture(page);let writes=0;page.on("request",request=>{if(request.method()==="PUT"&&new URL(request.url()).pathname.includes("/trusted-clients/"))writes++;});
 await (await beginBrowserRename(page,"My browser")).fill("\u2003My browser\u2003");await page.keyboard.press("Enter");await expect(displayed).toHaveText("My browser");await expect(name).toHaveCount(0);expect(writes).toBe(0);expect((await fixture(page)).view.revision).toBe(before.view.revision);
 await (await beginBrowserRename(page,"My browser")).fill("Renamed browser");await page.keyboard.press("Enter");await expect(displayed).toHaveText("Renamed browser");expect(writes).toBe(1);
 const revoke=region.locator(".trusted-browser-list > li").filter({hasText:"Renamed browser"}).getByRole("button",{name:"Revoke Renamed browser",exact:true});await revoke.click();await page.getByRole("dialog",{name:"Revoke Renamed browser?",exact:true}).getByRole("button",{name:"Cancel",exact:true}).focus();await page.keyboard.press("Enter");await expect(revoke).toBeFocused();expect((await fixture(page)).view.clients).toHaveLength(1);

});

test("Settings errors dismiss by origin and recover without discarding edits or draft",async({page},info)=>{
 const captureErrors=async(state:string)=>{for(const colorScheme of ["light","dark"] as const){await page.emulateMedia({colorScheme});expect(await page.evaluate(()=>document.documentElement.scrollWidth)).toBeLessThanOrEqual(page.viewportSize()!.width);}await page.emulateMedia({colorScheme:"light"});};
 await page.setViewportSize({width:info.project.name==="phone"?320:1280,height:800});await pair(page);const draft=page.getByRole("textbox",{name:"Message",exact:true});await draft.fill("Retained Settings draft");
 let badList=true,badCode=true;
 // both read origins use the same room-problem wording.
 // Deliver list first so identical notices remain distinguishable by origin;
 // retain their nodes to prove Retry removes only the list notice.
 let releaseCode!:()=>void;const codeGate=new Promise<void>(done=>releaseCode=done);
 await page.route(trustedClientsURL,route=>route.request().method()==="GET"&&badList?route.fulfill({json:{invalid:true}}):route.continue());
 await page.route(pairingCodeURL,async route=>{if(!badCode)return route.continue();await codeGate;return route.fulfill({status:503,json:{error:{message:"Pairing code read failed"}}});});
 await settings(page);const region=page.getByRole("region",{name:"Trusted browsers",exact:true});
 const roomProblem="Something went wrong. Try again.";
 const errors=region.getByRole("alert").filter({hasText:roomProblem});
 await expect(errors).toHaveCount(1);const listError=errors.first(),listNode=await listError.elementHandle();
 releaseCode();await expect(errors).toHaveCount(2);const codeError=errors.last(),codeNode=await codeError.elementHandle();
 for(const error of [listError,codeError]){await expect(error).toBeVisible();await expect(error).toContainText("Couldn't update browser access");await expect(error).not.toContainText("Reload it.");}
 await captureErrors("list-code");
 badList=false;await listError.getByRole("button",{name:"Try again",exact:true}).click();
 await expect.poll(()=>listNode!.evaluate(node=>node.isConnected)).toBe(false);
 await expect(errors).toHaveCount(1);expect(await codeNode!.evaluate(node=>node.isConnected)).toBe(true);
 await expect(codeError).toBeVisible();await expect(region.getByText("My browser",{exact:true})).toBeVisible();
 let readCalls=0;page.on("request",request=>{if(request.method()==="GET"&&/\/(trusted-clients|pairing-code)$/.test(new URL(request.url()).pathname))readCalls++;});
 const beforeClose=readCalls;await codeError.getByRole("button",{name:"Dismiss error",exact:true}).click();await expect(codeError).toHaveCount(0);expect(readCalls).toBe(beforeClose);
 // Reopen Settings explicitly to obtain the current failed-read notice, then
 // retry only that read; successful code recovery must clear its own notice.
 await page.getByRole("dialog",{name:"Settings",exact:true}).getByRole("button",{name:"Close",exact:true}).click();await settings(page);await expect(codeError).toBeVisible();badCode=false;await codeError.getByRole("button",{name:"Try again",exact:true}).click();await expect(codeError).toHaveCount(0);
 const input=await beginBrowserRename(page,"My browser");await input.fill("");await input.press("Enter");const rowError=region.getByRole("alert").filter({hasText:"Browser name must"});await expect(rowError).toBeVisible();await captureErrors("row");await rowError.getByRole("button",{name:"Dismiss error",exact:true}).click();await expect(rowError).toHaveCount(0);await expect(input).toHaveValue("");await input.press("Enter");await expect(rowError).toBeVisible();const cancel=region.getByRole("button",{name:"Cancel",exact:true});const current=region.getByText("This browser",{exact:true});for(const colorScheme of ["light","dark"] as const){await page.emulateMedia({colorScheme});const [cancelBox,currentBox]=await Promise.all([cancel.boundingBox(),current.boundingBox()]);expect(cancelBox).not.toBeNull();expect(currentBox).not.toBeNull();const xOverlap=Math.min(cancelBox!.x+cancelBox!.width,currentBox!.x+currentBox!.width)-Math.max(cancelBox!.x,currentBox!.x),yOverlap=Math.min(cancelBox!.y+cancelBox!.height,currentBox!.y+currentBox!.height)-Math.max(cancelBox!.y,currentBox!.y);expect(xOverlap>0&&yOverlap>0).toBe(false);}await cancel.click();await expect(rowError).toHaveCount(0);
 await page.route(trustedPolicyURL,route=>route.fulfill({status:500,contentType:"application/json",body:'{"error":{"message":"Could not save the policy."}}'}));
 const automatic=region.getByRole("switch",{name:"Automatically revoke if inactive",exact:true});await automatic.click();const policyError=region.getByRole("alert").filter({hasText:roomProblem});await expect(policyError).toBeVisible();await captureErrors("policy");await policyError.getByRole("button",{name:"Dismiss error",exact:true}).click();await expect(policyError).toHaveCount(0);await expect(automatic).not.toBeChecked();
 for(const colorScheme of ["light","dark"] as const){await page.emulateMedia({colorScheme});expect(await page.evaluate(()=>document.documentElement.scrollWidth)).toBeLessThanOrEqual(page.viewportSize()!.width);}
 await page.getByRole("dialog",{name:"Settings",exact:true}).getByRole("button",{name:"Close",exact:true}).click();await expectComposerText(draft, "Retained Settings draft");
});
