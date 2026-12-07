import {expect, test, type Locator, type Page} from "./csp-test";
import AxeBuilder from "./axe";
import {AGENT, PolishRoom, sendWithFiles} from "./pagepolish-fixture";
import {openSettings} from "./phone-controls";
import {openChannelDetails} from "./message-actions";
import {newestAttachments} from "./attachment-sort";
import {boundsFindings} from "./bounds";
import {attachmentRowAction} from "./attachment-row-actions";

// Real room, real upload/file/list routes and committed shipping assets.
// Each worker owns its room; every case gets a fresh browser storage context.
let room: PolishRoom;
const formats = [
  {ext:"png", mime:"image/png", kind:"image"},
  {ext:"text", mime:"text/plain", kind:"text"},
  {ext:"log", mime:"application/octet-stream", kind:"text"},
  {ext:"txt", mime:"application/octet-stream", kind:"text"},
  {ext:"pdf", mime:"application/pdf", kind:"inert"},
  {ext:"zip", mime:"application/zip", kind:"inert"},
  {ext:"mp3", mime:"audio/mpeg", kind:"inert"},
  {ext:"mp4", mime:"video/mp4", kind:"inert"}
] as const;
const file = (i:number) => {
  const format = formats[(i-1)%formats.length];
  const name = `attachment-inventory-${String(i).padStart(3,"0")}.${format.ext}`;
  const buffer = Buffer.alloc(400+i, "x");
  const content = format.kind === "image"
    ? Buffer.from("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+jRZkAAAAASUVORK5CYII=", "base64")
    : Buffer.from(`ATTACHMENT_INVENTORY_INLINE_${i}\n`);
  content.copy(buffer);
  return {name, mimeType:format.mime, buffer};
};

test.beforeAll(async ({browser}) => {
  test.setTimeout(240_000);
  room=new PolishRoom(); await room.start(); await room.agent(AGENT);
  const context=await browser.newContext({viewport:{width:1440,height:900}});
  try {
    const page=await context.newPage(); await room.pair(page);
    for(let start=1;start<=130;start+=10)
      await sendWithFiles(page,AGENT,`attachment-inventory seed ${start}`,Array.from({length:10},(_,k)=>file(start+k)));
  } finally {await context.close();}
});
test.afterAll(async()=>{if(room)await room.stop();});
test.describe.configure({timeout:120_000});

async function listFor(page:Page, scope:"Room"|"Channel"="Room") {
  if(scope==="Room") {
    await openSettings(page);
    const dialog=page.getByRole("dialog",{name:"Settings",exact:true});
    await dialog.getByRole("tab",{name:"Attachments",exact:true}).click();
    return dialog.getByRole("region",{name:"Room attachments",exact:true});
  }
  if(page.viewportSize()!.width<=640 && !await page.locator(".channels").isVisible())
    await page.getByRole("button",{name:"Channels",exact:true}).click();
  await openChannelDetails(page,page.locator(".channels li[data-order-id]").filter({hasText:"# global"}),"# global");
  return page.getByRole("dialog",{name:"# global",exact:true}).getByRole("region",{name:"Channel attachments",exact:true});
}
const rows=(list:Locator)=>list.locator(".attachment-item");
const ids=(list:Locator)=>rows(list).evaluateAll(nodes=>nodes.map(n=>n.getAttribute("data-attachment-id")));
async function range(list:Locator,text:string) {
  await expect(list.locator(".attachment-range")).toHaveText(text);
  if(list.page().viewportSize()!.width<=640)await expect(list.locator(".attachment-range")).toBeHidden();
  else await expect(list.locator(".attachment-range")).toBeVisible();
}

for(const input of ["pointer","Enter"] as const) {
  test(`${input}: inline rows activate; PDF archive audio video stay inert; Download is explicit`,async({page})=>{
    await room.pair(page);const list=await listFor(page);
    const popups:Page[]=[];const downloads:string[]=[];
    page.on("popup",popup=>popups.push(popup));page.on("download",d=>downloads.push(d.suggestedFilename()));
    for(let i=1;i<=formats.length;i++) {
      const data=file(i),format=formats[i-1];
      await list.getByRole("searchbox",{name:"Search files",exact:true}).fill(data.name);
      await expect(rows(list)).toHaveCount(1);
      const row=rows(list).first(),primary=row.locator(".ui-list-primary");
      // A debounced search may keep one old row while the query changes.
      await expect(primary).toHaveAccessibleName(data.name);
      const activate=async()=>{if(input==="pointer")await primary.click();else await primary.press("Enter");};
      const before=downloads.length;
      if(format.kind==="image") {
        await activate();const viewer=page.getByRole("dialog",{name:data.name,exact:true});
        await expect(viewer).toBeVisible();await expect(viewer.locator("img")).toBeVisible();
        await page.keyboard.press("Escape");await expect(viewer).toHaveCount(0);
      } else if(format.kind==="text") {
        const opened=page.waitForEvent("popup");await activate();const popup=await opened;
        try {await expect(popup.locator("body")).toContainText(`ATTACHMENT_INVENTORY_INLINE_${i}`);expect(popup.url()).toContain("/attachments/");}
        finally {await popup.close();}
      } else {
        await expect(primary.locator("a,button")).toHaveCount(0);
        expect(await primary.evaluate(el=>({tag:el.tagName,tab:(el as HTMLElement).tabIndex,role:el.getAttribute("role"),cursor:getComputedStyle(el).cursor})))
          .toMatchObject({tag:"SPAN",tab:-1,role:null});
        expect(await primary.evaluate(el=>getComputedStyle(el).cursor)).not.toBe("pointer");
        const count=popups.length,url=page.url();
        await primary.click();
        // An inert title has no keyboard stop. Enter after clicking it must also do nothing.
        await page.keyboard.press("Enter");
        await page.waitForTimeout(300);
        expect(popups.length).toBe(count);expect(page.url()).toBe(url);
        await expect(page.locator(".image-viewer")).toHaveCount(0);
      }
      expect(downloads.length,"row activation must never download").toBe(before);
      const download=page.waitForEvent("download");
      await (await attachmentRowAction(row,data.name,"Download")).click();
      expect((await download).suggestedFilename()).toBe(data.name);
      expect(downloads.length).toBe(before+1);
    }
  });
}

for(const scope of ["Room","Channel"] as const) {
  test(`${scope}: size, offset jump, cursor continuation, clamp, invalid entry and persistence`,async({page},info)=>{
    await room.pair(page);let list=await listFor(page,scope);
    const reads:string[]=[];page.on("request",r=>{if(new URL(r.url()).pathname.endsWith("/attachments"))reads.push(r.url());});
    const expected=await room.operator(async handle=>{
      const first=await room.coreCall<any>("GET","/v1/attachments?order=size&limit=100",undefined,handle);
      expect(first.status).toBe(200);
      const second=await room.coreCall<any>("GET",`/v1/attachments?order=size&limit=100&cursor=${encodeURIComponent(first.body.next_cursor)}`,undefined,handle);
      expect(second.status).toBe(200);
      return [...first.body.attachments,...second.body.attachments].map((r:any)=>r.id);
    });
    expect(expected).toHaveLength(130);
    const size=list.getByRole("combobox",{name:"Files per page",exact:true});
    await expect(size).toHaveValue("50");await range(list,"1–50 of 130");
    await expect(size.locator("option")).toHaveText(["25 per page","50 per page","100 per page"]);
    await size.selectOption("25");await range(list,"1–25 of 130");await expect(rows(list)).toHaveCount(25);
    const number=list.getByRole("spinbutton",{name:"Page number",exact:true});
    await number.fill("4");await number.press("Enter");await range(list,"76–100 of 130");
    expect(await ids(list)).toEqual(expected.slice(75,100));
    expect(reads.some(url=>{const q=new URL(url).searchParams;return q.get("offset")==="75"&&q.get("limit")==="25"&&!q.has("cursor");})).toBe(true);
    await list.getByRole("button",{name:"Next page",exact:true}).click();await range(list,"101–125 of 130");expect(await ids(list)).toEqual(expected.slice(100,125));
    expect(reads.some(url=>new URL(url).searchParams.has("cursor"))).toBe(true);
    await list.getByRole("button",{name:"Previous page",exact:true}).click();await range(list,"76–100 of 130");expect(await ids(list)).toEqual(expected.slice(75,100));
    await number.fill("99");await number.press("Enter");await range(list,"126–130 of 130");await expect(number).toHaveValue("6");expect(await ids(list)).toEqual(expected.slice(125));
    await number.focus();await number.press("ControlOrMeta+A");await number.pressSequentially("x");await number.press("Tab");await expect(number).toHaveValue("6");await range(list,"126–130 of 130");
    await number.fill("2");await number.press("Tab");await range(list,"26–50 of 130");expect(await ids(list)).toEqual(expected.slice(25,50));
    await page.reload();await expect(page.locator(".connection")).toHaveAttribute("data-state","connected");list=await listFor(page,scope);
    await expect(list.getByRole("combobox",{name:"Files per page",exact:true})).toHaveValue("25");await range(list,"1–25 of 130");
    await newestAttachments(list);const search=list.getByRole("searchbox",{name:"Search files",exact:true});await search.fill("attachment-inventory-1");
    await range(list,"1–25 of 31");await list.getByRole("combobox",{name:"Files per page",exact:true}).selectOption("100");
    await range(list,"1–31 of 31");await expect(search).toHaveValue("attachment-inventory-1");await expect(list.getByRole("button",{name:"Sort: Newest first",exact:true})).toBeVisible();
    await info.attach("attachment-reads.json",{body:JSON.stringify(reads,null,2),contentType:"application/json"});
  });
}

for(const scope of ["Room","Channel"] as const) for(const theme of ["light","dark"] as const) {
  test(`${scope} ${theme}: pager bounds and accessibility`,async({page},info)=>{
    await page.setViewportSize({width:info.project.name === "phone" ? 390 : 1440,height:900});
    await room.pair(page);await page.evaluate(v=>{document.documentElement.dataset.theme=v;},theme);
    const list=await listFor(page,scope);await expect(rows(list)).toHaveCount(50);
    await expect(list.getByRole("combobox",{name:"Files per page",exact:true})).toBeVisible();
    await expect(list.getByRole("spinbutton",{name:"Page number",exact:true})).toBeVisible();
    await range(list,"1–50 of 130");
    const nav=list.getByRole("navigation",{name:"Attachment pages",exact:true});await nav.scrollIntoViewIfNeeded();
    if(page.viewportSize()!.width<=640) {
      const select=await list.getByRole("combobox",{name:"Files per page",exact:true}).boundingBox();const box=await nav.boundingBox();
      expect(select!.x-box!.x).toBeLessThanOrEqual(1);
    }
    expect(await boundsFindings(page,`attachment-inventory ${scope} ${theme}`)).toEqual([]);
    expect((await new AxeBuilder({page}).include('[role="dialog"]').analyze()).violations).toEqual([]);
    await info.attach(`pager-${theme}.png`,{body:await nav.screenshot(),contentType:"image/png"});
  });
}

test("empty states: no files and no-match search hide the whole pager",async({page,browser})=>{
  await room.pair(page);const populated=await listFor(page);
  await populated.getByRole("searchbox",{name:"Search files",exact:true}).fill("attachment-inventory-no-matching-file");
  await expect(populated.getByText('No files match "attachment-inventory-no-matching-file".',{exact:true})).toBeVisible();
  await expect(rows(populated)).toHaveCount(0);
  await expect(populated.getByRole("navigation",{name:"Attachment pages",exact:true})).toHaveCount(0);
  const empty=new PolishRoom();await empty.start();
  const context=await browser.newContext({viewport:page.viewportSize()!});
  try {
    const other=await context.newPage();await empty.pair(other);const list=await listFor(other);
    await expect(list.getByText("No attachments.",{exact:true})).toBeVisible();
    await expect(rows(list)).toHaveCount(0);
    await expect(list.getByRole("navigation",{name:"Attachment pages",exact:true})).toHaveCount(0);
  } finally {await context.close();await empty.stop();}
});

// Declared last because this case deliberately removes its own room's last page.
test("changes underneath: a jumped page refreshes and a removed last page steps back",async({page,browser})=>{
  await room.pair(page);const list=await listFor(page);
  await list.getByRole("combobox",{name:"Files per page",exact:true}).selectOption("25");
  const number=list.getByRole("spinbutton",{name:"Page number",exact:true});
  await number.fill("6");await number.press("Enter");await range(list,"126–130 of 130");
  const second=await browser.newContext({viewport:{width:1440,height:900}});
  try {
    const sender=await second.newPage();await room.pair(sender);
    await sendWithFiles(sender,AGENT,"attachment-inventory late file",[{name:"attachment-inventory-late.txt",mimeType:"text/plain",buffer:Buffer.alloc(1000,"L")}]);
    await range(list,"126–131 of 131");await expect(rows(list)).toHaveCount(6);await expect(number).toHaveValue("6");
    // The new large file belongs at the beginning, so the jumped page must
    // re-read its offset and pull in the preceding row rather than append it.
    await expect(list.getByText("attachment-inventory-late.txt",{exact:true})).toHaveCount(0);
    const removing=await rows(list).locator(".ui-list-primary").evaluateAll(nodes=>nodes.map(node=>node.getAttribute("aria-label")!));expect(removing).toHaveLength(6);
    for(const name of removing) {
      const row=rows(list).filter({hasText:name.trim()});
      const remove=await attachmentRowAction(row,name.trim(),"Delete");
      await remove.evaluate(el=>el.scrollIntoView({block:"center"}));await remove.click();
      await page.getByRole("dialog",{name:`Remove ${name.trim()}?`,exact:true}).getByRole("button",{name:"Remove permanently",exact:true}).click();
      await expect(row).toHaveCount(0);
    }
    await range(list,"101–125 of 125");await expect(number).toHaveValue("5");await expect(rows(list)).toHaveCount(25);
    await expect(list.getByRole("button",{name:"Next page",exact:true})).toBeDisabled();
    expect(new Set(await ids(list)).size).toBe(25);
  } finally {await second.close();}
});
