// Alice 3fffafb, R-46 (msg_20mgwacebxjmbq12th04r6mktc): Name/Description alert rows
// stay mounted when empty. Error oracles target nonempty alerts and retain strict uniqueness.
import {channels} from "../frontend/src/color";
import {expect, test, type Locator} from "@playwright/test";
import {openPaired} from "./auth-helpers";
const mock = `http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}`;
const style = (element: Locator) => element.evaluate(node => {
  const value = getComputedStyle(node);
  return {color:value.color,background:value.backgroundColor,border:value.borderColor,borderWidth:value.borderWidth,radius:value.borderRadius,padding:value.padding,font:value.font,opacity:value.opacity};
});
// Computed colours may come back as rgb(), color(srgb ...) or oklch(): one parser reads them all.
function rgb(value: string) {return channels(value);}
function contrast(a: number[], b: number[]) {
  const luminance = (rgb: number[]) => rgb.map(c => {c/=255;return c<=.04045?c/12.92:((c+.055)/1.055)**2.4;}).reduce((n,c,i)=>n+c*[.2126,.7152,.0722][i],0);
  const first=luminance(a),second=luminance(b);return (Math.max(first,second)+.05)/(Math.min(first,second)+.05);
}
async function bounded(row: Locator, viewport: {width:number;height:number}) {
  const box = (await row.boundingBox())!;expect(box.x).toBeGreaterThanOrEqual(0);expect(box.x+box.width).toBeLessThanOrEqual(viewport.width);expect(box.y+box.height).toBeLessThanOrEqual(viewport.height);
  expect(await row.evaluate(node=>node.scrollWidth<=node.clientWidth)).toBe(true);
  for (const button of await row.locator("button").all()) {const child=(await button.boundingBox())!;expect(child.x).toBeGreaterThanOrEqual(box.x);expect(child.x+child.width).toBeLessThanOrEqual(box.x+box.width);}
}
test.beforeEach(async ({request}) => {await request.post(`${mock}/test/reset`);await request.post(`${mock}/test/seed-demo`);});
test.afterAll(async ({request}) => {await request.post(`${mock}/test/reset`);});
for (const theme of ["light","dark"] as const) {
  test(`P6 R-46: actual dialog Cancel uses outline geometry in ${theme}`, async ({page}, info) => {
    const viewport={width:info.project.name==="phone"?320:1280,height:800};await page.setViewportSize(viewport);await page.emulateMedia({colorScheme:theme});
    await openPaired(page);await expect(page.locator(".connection")).toHaveAttribute("data-state","connected");
    await page.request.post(`${mock}/test/worker-script`, {data:[{kind:"create",state:"failed",result_text:"The configured app is temporarily unavailable; try the existing action again."}]});
    if (info.project.name==="phone") await page.getByRole("button",{name:"Members",exact:true}).click();
    await page.getByRole("button",{name:"Add agent",exact:true}).click();await page.getByRole("menuitem", {name:"Create agent", exact:true}).click();const dialog=page.getByRole("dialog",{name:"Create agent",exact:true});
    await dialog.getByRole("textbox",{name:"Name",exact:true}).fill("geometry");
    // P7 P-10 / a33611e: failing Create preserves the choices scroll position.
    const content=dialog.locator(".add-agent-content"),scrollBeforeCreate=await content.evaluate(node=>node.scrollTop);
    await dialog.getByRole("button",{name:"Create",exact:true}).click();
    await expect(dialog.getByRole("alert").filter({hasText:/\S/})).toContainText("The configured app is temporarily unavailable; try the existing action again.");
    const alert=dialog.getByRole("alert").filter({hasText:/\S/});
    expect(await alert.evaluate(node=>node.closest(".add-agent-content")===null)).toBe(true);
    expect((await alert.boundingBox())!.y+(await alert.boundingBox())!.height).toBeLessThanOrEqual((await dialog.locator(".dialog-actions").boundingBox())!.y);
    expect(await content.evaluate(node=>node.scrollTop)).toBe(scrollBeforeCreate);
    const cancel=dialog.getByRole("button",{name:"Cancel",exact:true});
    // ca46296 M-008 / P7 P-9: compare with the primitive outline variant.
    for (const control of [cancel]) {
      await control.evaluate(node=>{const wrapper=document.createElement("span");wrapper.dataset.reference="true";wrapper.style.position="absolute";wrapper.style.visibility="hidden";const reference=document.createElement("button");reference.className="ui-button";reference.dataset.variant="outline";reference.textContent="Reference";wrapper.append(reference);node.parentElement!.append(wrapper);});
      const wrapper=dialog.locator('[data-reference="true"]'),reference=wrapper.locator("button"),expected=await style(reference);
      const current=await style(control);expect(current.background).toBe(expected.background);expect(current.color).toBe(expected.color);expect(current.padding).toBe(expected.padding);expect(current.radius).toBe(expected.radius);expect(current.border).toBe(expected.border);
      expect((await control.boundingBox())!.height).toBe((await reference.boundingBox())!.height);
      expect(contrast(rgb(current.color),rgb(current.background))).toBeGreaterThanOrEqual(4.5);
      // 7020ecb: outline hover reaches --accent; leave it before the focus arm.
      const accent=await wrapper.evaluate(node=>{const probe=document.createElement("span");probe.style.backgroundColor="var(--accent)";node.append(probe);return getComputedStyle(probe).backgroundColor;});
      await control.hover();await expect.poll(async()=>(await style(control)).background).toBe(accent);
      await page.mouse.move(0,0);await expect.poll(async()=>(await style(control)).background).toBe(expected.background);
      await wrapper.evaluate(node=>node.remove());
    }
    await cancel.focus();await cancel.press("Tab");await page.keyboard.press("Shift+Tab");await expect(cancel).toBeFocused();expect(await cancel.evaluate(node=>getComputedStyle(node).outlineStyle)).not.toBe("none");
    const focus=await cancel.evaluate(node=>{const value=getComputedStyle(node);return {outline:value.outlineColor,background:value.backgroundColor};});expect(contrast(rgb(focus.outline),rgb(focus.background))).toBeGreaterThanOrEqual(3);
    await bounded(dialog.locator(".dialog-actions"),viewport);await bounded(dialog.getByRole("alert").filter({hasText:/\S/}),viewport);
    await dialog.screenshot({path:info.outputPath(`actual-dialog-${theme}.png`)});await page.screenshot({path:info.outputPath(`actual-dialog-${theme}-full.png`)});
    await cancel.click();await expect(dialog).toHaveCount(0);
  });
  test(`selector boundaries and native disabled controls stay intact in ${theme}`, async ({page}, info) => {
    const viewport={width:info.project.name==="phone"?320:1280,height:800};await page.setViewportSize(viewport);await page.emulateMedia({colorScheme:theme});await openPaired(page);await expect(page.locator(".connection")).toHaveAttribute("data-state","connected");
    await page.evaluate(() => {
      // Keep the original sheets/order: inline style injection is disallowed by CSP.
      const saved: Array<{sheet:CSSStyleSheet; original:string[]; owned:Array<{index:number;cssText:string}>}> = [];
      for (const sheet of [...document.styleSheets]) {
        const original=[...sheet.cssRules].map(rule=>rule.cssText);
        const owned=[...sheet.cssRules].flatMap((rule,index)=>rule instanceof CSSStyleRule && rule.selectorText.includes(".ui-dialog:not(.image-viewer)") ? [{index,cssText:rule.cssText}] : []);
        if (!owned.length) continue;
        saved.push({sheet,original,owned});
      }
      if (saved.reduce((count,entry)=>count+entry.owned.length,0)!==3) throw new Error("Expected exactly three owned dialog-control rules before baseline deletion.");
      (window as any).at31SavedRules=saved;
      for (const entry of saved) for (const rule of [...entry.owned].reverse()) entry.sheet.deleteRule(rule.index);
      const dialog=document.createElement("dialog");dialog.className="ui-dialog";dialog.id="boundary-dialog";
      dialog.innerHTML='<h2>Secondary controls</h2><div class="dialog-actions"><button id="secondary">Cancel</button><button id="primary" class="primary">Change model</button></div><div class="validation-error"><p>Could not load the model list: the configured service is temporarily unavailable.</p><button id="retry">Try again</button><button id="icon" class="icon-button" aria-label="Dismiss">×</button></div><div class="dialog-result-actions"><button id="result-retry">Try again</button></div><div class="dialog-actions"><button id="disabled" disabled>Cancel</button><button id="after-disabled">Close</button></div><div class="segmented"><button id="segment" aria-pressed="true">Start new</button></div><div class="dialog-actions"><button id="danger" class="danger">Remove from room</button></div>';
      document.body.append(dialog);dialog.showModal();
      const outside=document.createElement("div");outside.className="dialog-actions";outside.innerHTML='<button id="outside">Cancel</button>';document.body.append(outside);
      const viewer=document.createElement("div");viewer.className="ui-dialog image-viewer";viewer.hidden=true;viewer.innerHTML='<div class="image-viewer-toolbar"><button id="viewer-fit">Fit</button><button id="viewer-icon" class="icon-button">×</button></div>';document.body.append(viewer);
      (window as any).disabledClicks=0;dialog.querySelector("#disabled")!.addEventListener("click",()=>{(window as any).disabledClicks++;});
    });
    const excluded=["primary","danger","icon","segment","outside","viewer-fit","viewer-icon"];
    const before=await Promise.all(excluded.map(id=>style(page.locator(`#${id}`))));
    await page.evaluate(() => {
      const saved=(window as any).at31SavedRules as Array<{sheet:CSSStyleSheet;original:string[];owned:Array<{index:number;cssText:string}>}>;
      if (!saved?.length || saved.reduce((count,entry)=>count+entry.owned.length,0)!==3) throw new Error("Owned dialog-control rules were not retained.");
      for (const entry of saved) {
        if (![...document.styleSheets].includes(entry.sheet)) throw new Error("The owning stylesheet changed before restoration.");
        for (const rule of entry.owned) entry.sheet.insertRule(rule.cssText,rule.index);
        if (JSON.stringify([...entry.sheet.cssRules].map(rule=>rule.cssText))!==JSON.stringify(entry.original)) throw new Error("Restored stylesheet rules or cascade order differ from the original.");
      }
      delete (window as any).at31SavedRules;
    });
    expect(await Promise.all(excluded.map(id=>style(page.locator(`#${id}`))))).toEqual(before);
    const secondary=page.locator("#secondary"),disabled=page.locator("#disabled");
    const enabledStyle=await style(secondary),disabledStyle=await style(disabled);
    expect(disabledStyle.opacity).toBe("0.6");expect(disabledStyle.background).toBe(enabledStyle.background);expect(disabledStyle.color).toBe(enabledStyle.color);
    const background=rgb(disabledStyle.background),ink=rgb(disabledStyle.color);const composite=ink.map((c,i)=>c*.6+background[i]*.4);
    // Disabled controls are WCAG-exempt; retain readable composited text evidence.
    const readable=contrast(composite,background);expect(readable).toBeGreaterThan(2);await info.attach(`disabled-contrast-${theme}`,{body:JSON.stringify({ratio:readable,foreground:composite,background}),contentType:"application/json"});
    await secondary.focus();await secondary.press("Tab");await expect(page.locator("#primary")).toBeFocused();
    await page.locator("#result-retry").focus();await page.keyboard.press("Tab");await expect(page.locator("#after-disabled")).toBeFocused();
    await disabled.evaluate(node=>(node as HTMLButtonElement).click());expect(await page.evaluate(()=>(window as any).disabledClicks)).toBe(0);
    await disabled.evaluate(node=>(node as HTMLButtonElement).disabled=false);await disabled.focus();await disabled.hover();await expect(disabled).toBeFocused();expect(await disabled.evaluate(node=>getComputedStyle(node).outlineStyle)).not.toBe("none");
    await disabled.evaluate(node=>(node as HTMLButtonElement).disabled=true);await secondary.focus();await expect(secondary).toBeFocused();
    const dialog=page.locator("#boundary-dialog");
    for (const control of [page.locator("#retry")]) {
      await control.evaluate(node=>{const wrapper=document.createElement("span");wrapper.dataset.reference="true";wrapper.style.position="absolute";wrapper.style.visibility="hidden";const reference=document.createElement("button");reference.className="secondary";reference.textContent="Reference";wrapper.append(reference);node.parentElement!.append(wrapper);});
      const wrapper=dialog.locator('[data-reference="true"]'),reference=wrapper.locator("button"),expected=await style(reference);
      const current=await style(control);expect(current.background).toBe(expected.background);expect(current.color).toBe(expected.color);expect(current.padding).toBe(expected.padding);expect(current.radius).toBe(expected.radius);expect(current.border).toBe(expected.border);
      expect((await control.boundingBox())!.height).toBe((await reference.boundingBox())!.height);
      expect(contrast(rgb(current.color),rgb(current.background))).toBeGreaterThanOrEqual(4.5);
      await control.hover();expect((await style(control)).background).toBe(expected.background);await wrapper.evaluate(node=>node.remove());
    }
    await page.locator("#retry").focus();await page.locator("#retry").press("Tab");await page.keyboard.press("Shift+Tab");await expect(page.locator("#retry")).toBeFocused();expect(await page.locator("#retry").evaluate(node=>getComputedStyle(node).outlineStyle)).not.toBe("none");
    const focus=await page.locator("#retry").evaluate(node=>{const value=getComputedStyle(node);return {outline:value.outlineColor,background:value.backgroundColor};});expect(contrast(rgb(focus.outline),rgb(focus.background))).toBeGreaterThanOrEqual(3);
    for (const row of await dialog.locator(".dialog-actions,.validation-error,.dialog-result-actions").all()) await bounded(row,viewport);
    await dialog.screenshot({path:info.outputPath(`boundaries-${theme}.png`)});await page.screenshot({path:info.outputPath(`boundaries-${theme}-full.png`)});
  });
}
