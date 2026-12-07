import AxeBuilder from "./axe";
import {expect, test, type Page, type Locator, type APIRequestContext} from "./csp-test";
import {openPaired, expectPageConnected} from "./auth-helpers";
import {boundsFindings} from "./bounds";
import {reachMessage, useDemoHistory} from "./conversation-window";

const mock = `http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}`;
const long = "quarterly-financial-review-with-the-complete-unabridged-attachment-name.pdf";
const sets = {short: ["a.txt"], long: [long], mixed: ["a.txt", long, "preview.png"], eight: ["a.txt", long, "preview.png", "notes.md", "build.log", "report.csv", "diagram.svg", "archive.zip"]};
const png = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+j4R8AAAAASUVORK5CYII=";
const message = '[data-message-id="msg_attachment-chips"] .message-attachments';
async function seed(request: APIRequestContext, names: string[]) {
  for (const path of ["reset", "seed-demo"]) expect((await request.post(`${mock}/test/${path}`)).ok()).toBe(true);
  await useDemoHistory(request);
  expect((await request.post(`${mock}/test/qa-seed`, {data: [{id: "msg_attachment-chips", sender_member_id: "human_peer", channel_id: "chn_global", recipient_member_ids: ["human_self"], content: {format: "text/plain", text: "attachment-chips attachment geometry"}, created_at: new Date().toISOString(), attachments: names.map((file_name, i) => ({id: `att_ATTACHMENT_CHIPS_${i}`, file_name, media_type: file_name.endsWith("png") ? "image/png" : "application/octet-stream", size_bytes: 2048, sha256: "0".repeat(64), removed: false}))}]})).ok()).toBe(true);
}
async function load(page: Page, names: string[]) {
  await openPaired(page); await expectPageConnected(page); await page.evaluate(() => document.fonts.ready);
  await reachMessage(page, "msg_attachment-chips");
  await expect(page.locator(message).locator(":scope > li")).toHaveCount(names.length);
  await page.getByLabel("Choose attachments", {exact: true}).setInputFiles(names.map(name => ({name, mimeType: name.endsWith("png") ? "image/png" : "application/octet-stream", buffer: name.endsWith("png") ? Buffer.from(png, "base64") : Buffer.from("attachment")})));
  await expect(page.locator(".attachment-chips > li")).toHaveCount(names.length);
}
async function geometry(set: Locator) {
  return set.evaluate(el => {
    const container = el as HTMLElement, style = getComputedStyle(el), r = el.getBoundingClientRect();
    const gap = parseFloat(style.columnGap), minimum = 12 * parseFloat(getComputedStyle(document.documentElement).fontSize);
    const chips = [...el.children].map(node => {
      const chip = node as HTMLElement, b = chip.getBoundingClientRect();
      const content = chip.querySelector<HTMLElement>(".attachment-item") ?? chip;
      const name = content.querySelector<HTMLElement>(".ui-truncated")!;
      const full = name.querySelector(".ui-truncated-text")!.getAttribute("title")!;
      // Measure the actual full name in its rendered font without relying on a product sizing variable.
      const probe = document.createElement("span"); probe.textContent = full;
      const ns = getComputedStyle(name); probe.style.cssText = `position:fixed;visibility:hidden;white-space:pre;width:max-content;font:${ns.font};letter-spacing:${ns.letterSpacing}`;
      document.body.append(probe); const nameWidth = probe.getBoundingClientRect().width; probe.remove();
      const nameBox = name.getBoundingClientRect();
      return {x:b.x, y:b.y, width:b.width, height:b.height, natural: b.width - nameBox.width + nameWidth, full, fitted: content.querySelector(".ui-truncated-fitted")?.textContent, title: content.querySelector("[title]")?.getAttribute("title") ?? name.getAttribute("title")};
    });
    // constrains the composer scrollport, whether it is the grid or an outer wrapper.
    let scrollport: HTMLElement | null = container;
    while (scrollport && !(getComputedStyle(scrollport).overflowY === "auto" && Number.isFinite(parseFloat(getComputedStyle(scrollport).maxHeight)))) scrollport = scrollport.parentElement;
    return {x:r.x, width:container.clientWidth, gap, minimum, chips, scrollWidth:container.scrollWidth, clientWidth:container.clientWidth, height:r.height, maxHeight:scrollport ? parseFloat(getComputedStyle(scrollport).maxHeight) : null, scrollportHeight:scrollport?.getBoundingClientRect().height ?? null};
  });
}
function check(g: Awaited<ReturnType<typeof geometry>>, names: string[], label: string) {
  const same = expect.soft;
  const widths = g.chips.map(c => c.width), heights = g.chips.map(c => c.height);
  same(Math.max(...widths)-Math.min(...widths), `${label} equal widths`).toBeLessThanOrEqual(.5);
  same(Math.max(...heights)-Math.min(...heights), `${label} equal heights`).toBeLessThanOrEqual(.5);
  const columns = Math.max(1, Math.min(names.length, Math.floor((g.width+g.gap+.01)/(g.minimum+g.gap))));
  const available = (g.width-(columns-1)*g.gap)/columns;
  const natural = Math.max(...g.chips.map(c => c.natural));
  for (const c of g.chips)
    same(Math.abs(c.width-Math.min(Math.max(g.minimum,natural),available)), `${label} W from N/R/n/g`).toBeLessThanOrEqual(2);
  for (const [i,c] of g.chips.entries()) {
    same(c.full, `${label} full-name tooltip`).toBe(names[i]);
    if (c.fitted?.includes("…")) same(c.fitted.endsWith(names[i].slice(names[i].lastIndexOf("."))), `${label} extension kept`).toBe(true);
    same(c.width, `${label} minimum`).toBeGreaterThanOrEqual(Math.min(g.minimum,g.width)-.5);
    same(c.x+c.width, `${label} right bound`).toBeLessThanOrEqual(g.x+g.width+.5);
    if (i % columns === 0) same(Math.abs(c.x-g.x), `${label} rows left aligned`).toBeLessThanOrEqual(.5);
    if (i > 0 && i < columns) same(Math.abs(c.y-g.chips[0].y), `${label} one row while minimum fits`).toBeLessThanOrEqual(.5);
  }
  same(g.scrollWidth, `${label} horizontal overflow`).toBeLessThanOrEqual(g.clientWidth+1);
  if (names.length === 1 && names[0] === "a.txt") same(g.chips[0].fitted, `${label} short name intact`).toBe("a.txt");
}
for (const width of [1440,900,390]) for (const theme of ["light","dark"] as const) for (const [kind,names] of Object.entries(sets)) {
  test(`${kind} ${width} ${theme}`, async ({page,request}, info) => {
    test.skip(info.project.name === "phone", "Own complete width/theme matrix");
    await page.setViewportSize({width,height:900}); await page.emulateMedia({colorScheme:theme}); await seed(request,names); await load(page,names);
    for (const selector of [".attachment-chips",message]) {
      const g = await geometry(page.locator(selector)); await info.attach(selector.startsWith(".attachment-chips") ? "composer-geometry" : "message-geometry", {body:JSON.stringify(g),contentType:"application/json"}); check(g,names,selector);
      if (selector === ".attachment-chips") {expect.soft(g.maxHeight,"composer uses the 10rem scroll cap").toBe(g.minimum * 5 / 6); expect.soft(g.scrollportHeight!,"composer scrollport stays within 10rem").toBeLessThanOrEqual(g.minimum * 5 / 6 + .5);}
    }
  });
}
for (const theme of ["light","dark"] as const) test(`resize every frame ${theme}`, async ({page,request}, info) => {
  test.skip(info.project.name === "phone", "Desktop panel gesture");
  await page.setViewportSize({width:1440,height:900}); await page.emulateMedia({colorScheme:theme}); await seed(request,sets.mixed); await load(page,sets.mixed);
  const before = await geometry(page.locator(message));
  await page.evaluate(selector => {
    const w = window as unknown as {attachmentChipsFrames: Array<{width:number; widths:number[]; heights:number[]}>; attachmentChipsObserver:ResizeObserver}; w.attachmentChipsFrames=[];
    const set=document.querySelector(selector)!;
    // Alice's painted-frame ruling: create this observer after the mounted page's
    // sizing observer. Sample after that observer has updated W, before paint.
    // rAF runs earlier and would pair the new R with the previous W.
    w.attachmentChipsObserver = new ResizeObserver(() => {const boxes=[...set.children].map(c=>c.getBoundingClientRect());w.attachmentChipsFrames.push({width:set.getBoundingClientRect().width,widths:boxes.map(b=>b.width),heights:boxes.map(b=>b.height)});});
    w.attachmentChipsObserver.observe(set);
  },message);
  const handle=page.getByRole("separator",{name:"Resize members",exact:true}), b=(await handle.boundingBox())!;
  await page.mouse.move(b.x+b.width/2,b.y+150); await page.mouse.down(); await page.mouse.move(b.x-220,b.y+150,{steps:24}); await page.mouse.up();
  await page.evaluate(()=>new Promise<void>(resolve=>requestAnimationFrame(()=>requestAnimationFrame(()=>resolve()))));
  const frames=await page.evaluate(()=>{const w=window as unknown as {attachmentChipsFrames:Array<{width:number;widths:number[];heights:number[]}>;attachmentChipsObserver:ResizeObserver};w.attachmentChipsObserver.disconnect();return w.attachmentChipsFrames;});
  await info.attach("resize-frames",{body:JSON.stringify(frames),contentType:"application/json"});
  expect(new Set(frames.map(f=>Math.round(f.width))).size,"real intermediate conversation widths").toBeGreaterThan(3);
  for(const f of frames){expect.soft(Math.max(...f.widths)-Math.min(...f.widths),"frame equal widths").toBeLessThanOrEqual(.5);expect.soft(Math.max(...f.heights)-Math.min(...f.heights),"frame equal heights").toBeLessThanOrEqual(.5);}
  const natural=Math.max(before.minimum,...before.chips.map(c=>c.natural));
  for(const f of frames){const cols=Math.max(1,Math.min(3,Math.floor((f.width+before.gap+.01)/(before.minimum+before.gap))));const expected=Math.min(natural,(f.width-(cols-1)*before.gap)/cols);for(const w of f.widths)expect.soft(Math.abs(w-expected),"painted-phase width follows current row without old-size flash").toBeLessThanOrEqual(.5);}
  const after=await geometry(page.locator(message)); expect(Math.abs(after.width-before.width)).toBeGreaterThan(100); expect(Math.abs(after.chips[0].width-before.chips[0].width),"W follows available row").toBeGreaterThan(5); check(after,sets.mixed,"after panel resize");
});
for(const width of [1440,900,390]) for(const theme of ["light","dark"] as const) test(`composer/conversation guards ${width} ${theme}`,async({page,request},info)=>{
  test.skip(info.project.name === "phone","Own complete width/theme matrix");await page.setViewportSize({width,height:900});await page.emulateMedia({colorScheme:theme});await seed(request,sets.mixed);await load(page,sets.mixed);
  const findings=await boundsFindings(page,info.title,".composer, [data-message-id=msg_attachment-chips]");await info.attach("layout-bounds",{body:JSON.stringify(findings),contentType:"application/json"});expect.soft(findings).toEqual([]);
  const axe=await new AxeBuilder({page}).include(".composer").include('[data-message-id="msg_attachment-chips"]').withTags(["wcag2a","wcag2aa","wcag21a","wcag21aa","wcag22aa"]).analyze();expect.soft(axe.violations).toEqual([]);
});
