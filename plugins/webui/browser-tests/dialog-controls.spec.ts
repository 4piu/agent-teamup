// Alice 3fffafb, R-46 (msg_20mgwacebxjmbq12th04r6mktc): Name/Description alert rows
// stay mounted when empty. Error oracles target nonempty alerts and retain strict uniqueness.
import {expect, test, type Locator} from "./csp-test";
import {openPaired} from "./auth-helpers";
const mock = `http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}`;
// Computed colours may come back as rgb(), oklab() or oklch(): they are read as the sRGB the screen shows, and a translucent
// background is composited over the backgrounds behind it, so contrast is judged on what is painted.
function paint(node: Element) {
  const canvas = document.createElement("canvas"); canvas.width = canvas.height = 1;
  const context = canvas.getContext("2d", {willReadFrequently: true})!;
  const read = (css: string) => { context.clearRect(0, 0, 1, 1); context.fillStyle = "#000"; context.fillStyle = css; context.fillRect(0, 0, 1, 1); return Array.from(context.getImageData(0, 0, 1, 1).data).slice(0, 3); };
  const chain: Element[] = []; for (let element: Element | null = node; element; element = element.parentElement) chain.unshift(element);
  context.clearRect(0, 0, 1, 1); context.fillStyle = "#fff"; context.fillRect(0, 0, 1, 1);
  for (const element of chain) { const background = getComputedStyle(element).backgroundColor; context.fillStyle = background; context.fillRect(0, 0, 1, 1); }
  const value = getComputedStyle(node);
  const background = Array.from(context.getImageData(0, 0, 1, 1).data).slice(0, 3); // read before read() reuses the canvas
  return {color: read(value.color), background, outline: read(value.outlineColor), border: value.borderColor, borderWidth: value.borderWidth, radius: value.borderRadius, padding: value.padding, font: value.font, opacity: value.opacity};
}
const style = async (element: Locator) => { const value = await element.evaluate(paint); return {...value, color: value.color, background: value.background.join(",")}; };
const rgb = (value: number[] | string) => typeof value === "string" ? value.split(",").map(Number) : value;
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
    await cancel.evaluate(async node => {await Promise.all(node.getAnimations().map(animation => animation.finished));});
    const current=await style(cancel);
    expect(contrast(rgb(current.color),rgb(current.background))).toBeGreaterThanOrEqual(4.5);
    expect(parseFloat(current.borderWidth)).toBeGreaterThan(0);
    const cancelBox=(await cancel.boundingBox())!;
    expect(cancelBox.width).toBeGreaterThanOrEqual(24);
    expect(cancelBox.height).toBeGreaterThanOrEqual(24);
    // Tailwind applies hover styles only where the device can hover (hover: hover); the phone project is touch.
    if (info.project.name !== "phone") {
      await cancel.hover();
      await expect.poll(async()=>(await style(cancel)).background).not.toBe(current.background);
      // Read the settled hover colour, not an intermediate CSS-transition oklab value.
      await cancel.evaluate(async node => {await Promise.all(node.getAnimations().map(animation => animation.finished));});
      const hovered=await style(cancel);
      expect(contrast(rgb(hovered.color),rgb(hovered.background))).toBeGreaterThanOrEqual(4.5);
      await page.mouse.move(0,0);
      await expect.poll(async()=>(await style(cancel)).background).toBe(current.background);
    }
    await cancel.focus();await cancel.press("Tab");await page.keyboard.press("Shift+Tab");await expect(cancel).toBeFocused();expect(await cancel.evaluate(node=>getComputedStyle(node).outlineStyle)).not.toBe("none");
    const focus=await style(cancel);expect(contrast(rgb(focus.outline),rgb(focus.background))).toBeGreaterThanOrEqual(3);
    await bounded(dialog.locator(".dialog-actions"),viewport);await bounded(dialog.getByRole("alert").filter({hasText:/\S/}),viewport);
    await dialog.screenshot({path:info.outputPath(`actual-dialog-${theme}.png`)});await page.screenshot({path:info.outputPath(`actual-dialog-${theme}-full.png`)});
    await cancel.click();await expect(dialog).toHaveCount(0);
  });

}
