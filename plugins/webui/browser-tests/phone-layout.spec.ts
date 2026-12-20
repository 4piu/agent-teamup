import {expectComposerText} from "./composer-editor-helpers";
import {expect, test, type Page, type Locator} from "./csp-test";
import {expectPageConnected, openPaired} from "./auth-helpers";
import {clearDefaultRecipients, chooseRecipient} from "./composer-helpers";

import {seedCatalogRoom, surfaces, useMock} from "./catalog-surfaces";

const mock = `http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}`;
useMock(mock);
const button = (page: Page, name: string) => page.getByRole("button", {name, exact: true});
const field = (page: Page) => page.getByRole("combobox", {name: "Search messages", exact: true});
const menu = (page: Page) => page.getByRole("menu");
const row = (page: Page, label: string) => page.getByRole("menuitem", {name: new RegExp(`^${label}\\b`)});

async function notificationStand(page: Page) {
  await page.addInitScript(() => {
    class AllowedNotification {
      static permission = "granted";
      static async requestPermission() { return "granted"; }
      onclick: (() => void) | null = null;
      close() {}
    }
    Object.defineProperty(window, "Notification", {value: AllowedNotification, configurable: true});
    localStorage.setItem('teamup.webui.v1:["prj_browser_test","/test-launch/","notifications"]', "false");
    localStorage.setItem('teamup.webui.v1:["prj_browser_test","/test-launch/","notification-sound"]', "true");
  });
}
async function height(locator: Locator, value: number) {
  const box = await locator.boundingBox();
  expect(box).not.toBeNull();
  expect.soft(Math.abs(box!.height - value), `height must be ${value}px`).toBeLessThanOrEqual(1);
}
async function paintedHeight(locator: Locator, value:number) {
  const height=await locator.evaluate(el=>{const b=el.getBoundingClientRect(),s=getComputedStyle(el),clear=(color:string)=>color==="transparent" || /^rgba\([^)]*, 0\)$/.test(color) || /\/ 0\)$/.test(color);return b.height-(clear(s.borderTopColor)?parseFloat(s.borderTopWidth):0)-(clear(s.borderBottomColor)?parseFloat(s.borderBottomWidth):0);});
  expect.soft(Math.abs(height-value),`painted height must be ${value}px`).toBeLessThanOrEqual(1);
}
async function settleAnimations(page:Page) {
  await page.evaluate(async()=>{await Promise.all(document.getAnimations().filter(a=>a.effect?.getTiming().iterations!==Infinity).map(a=>a.finished.catch(()=>{})));});
}
async function tapAreas(page: Page, selector: string) {
  const failures:string[]=[];let count=0;
  for(const control of await page.locator(selector).all()) {
    if(!await control.isVisible())continue;
    // A long pill may intentionally put Remove offscreen. Reach each target through
    // its scrollport before measuring; never demand all scrolling children fit at once.
    await control.scrollIntoViewIfNeeded();
    const result=await control.evaluate(el=>{
      const b=el.getBoundingClientRect(),name=el.getAttribute("aria-label")??el.textContent?.trim()??el.tagName;
      const width=44,height=44,cx=b.x+b.width/2,cy=b.y+b.height/2;
      const errors:string[]=[];
      // Probe the required 44px area, including any CSS pseudo-element extension,
      // rather than equating the painted/input border box with its hit area.
      for(const [x,y] of [[cx-width/2+.5,cy],[cx+width/2-.5,cy],[cx,cy-height/2+.5],[cx,cy+height/2-.5]]) {
        const hit=document.elementFromPoint(x,y);
        const label=hit?.closest("label");
        const belongs=hit && (hit===el || el.contains(hit) || (label instanceof HTMLLabelElement && label.control===el));
        if(!belongs)errors.push(`${name}: required ${width}x${height} tap area clipped/covered at ${x},${y}; hit ${hit?.tagName} ${hit?.getAttribute("aria-label")??""}`);
      }
      // remains independent of data-scroll's bounds exemption. Compare the
      // Remove/Add targets explicitly at each scroll position as well as hit probing.
      if(el.matches(".recipient-chips button, .add-recipient")) {
        const own={left:cx-width/2,right:cx+width/2,top:cy-height/2,bottom:cy+height/2};
        for(const other of document.querySelectorAll(".recipient-chips button, .add-recipient")) {
          if(other===el)continue;
          const rect=other.getBoundingClientRect(),style=getComputedStyle(other);
          if(!rect.width || !rect.height || style.visibility==="hidden" || style.display==="none")continue;
          const x=rect.x+rect.width/2,y=rect.y+rect.height/2,w=Math.max(44,rect.width),h=Math.max(44,rect.height);
          const overlapX=Math.min(own.right,x+w/2)-Math.max(own.left,x-w/2),overlapY=Math.min(own.bottom,y+h/2)-Math.max(own.top,y-h/2);
          if(overlapX>.01 && overlapY>.01)errors.push(`${name}: recipient tap boxes overlap ${overlapX}x${overlapY} with ${other.getAttribute("aria-label")}`);
        }
      }
      return errors;
    });
    failures.push(...result);count++;
  }
  expect(count).toBeGreaterThan(0);
  expect.soft(failures,"44px tap areas, unobstructed and non-overlapping").toEqual([]);
}

test.beforeEach(async ({request}) => {
  await request.post(`${mock}/test/reset`);
  await request.post(`${mock}/test/seed-demo`);
});

test.describe("compact phone", () => {
  test.use({viewport: {width:390,height:844}, isMobile:true, hasTouch:true});
  test("search opens on demand; Back, Escape and a result close it; panes remain reachable", async ({page}, info) => {
    test.skip(info.project.name === "phone", "Own touch configuration");
    await openPaired(page); await expectPageConnected(page);
    await height(page.locator("header.topbar"),48);
    await expect(field(page)).not.toBeVisible();
    const controls = ["Channels","Search","Members","More"];
    const boxes = [];
    for (const label of controls) { await expect(button(page,label)).toBeVisible(); boxes.push((await button(page,label).boundingBox())!); }
    for (let i=1;i<boxes.length;i++) expect(boxes[i].x).toBeGreaterThanOrEqual(boxes[i-1].x+boxes[i-1].width);
    for (const name of ["Channels","Members"]) {
      await button(page,name).tap(); await expect(page.locator(name === "Channels" ? "#channel-panel" : "#roster-panel")).toHaveAttribute("data-open","true");
      await button(page,"Close side panel").dispatchEvent("click");
    }
    for (const close of ["Back","Escape"] as const) {
      await button(page,"Search").tap(); await expect(field(page)).toBeFocused();
      await height(page.locator("header.topbar"),48); await paintedHeight(field(page),36);
      await field(page).fill("Status"); await button(page,"Clear search").tap();
      await expect(field(page)).toHaveValue(""); await expect(field(page)).toBeFocused();
      if (close === "Back") await button(page,"Close search").tap(); else await field(page).press("Escape");
      await expect(field(page)).not.toBeVisible(); await expect(button(page,"Search")).toBeFocused();
    }
    await button(page,"Search").tap(); await field(page).fill("Status update 77"); await field(page).press("Enter");
    const result = page.locator(".search-result").filter({hasText:"Status update 77"}).first();
    await expect(result).toBeVisible(); await result.locator(".ui-list-primary").click();
    await expect(page.getByRole("dialog",{name:"Search messages",exact:true})).toHaveCount(0);
    await expect(field(page)).not.toBeVisible();
    await expect(page.locator('[data-message-id="msg_077"] article')).toBeFocused();
  });

  test("More toggles Notifications and Sound, closes outside and by Escape, and restores focus after Settings", async ({page}, info) => {
    test.skip(info.project.name === "phone", "Own touch configuration");
    await notificationStand(page); await openPaired(page); await expectPageConnected(page);
    await expect(button(page,"Notifications")).not.toBeVisible(); await expect(button(page,"Message sound")).not.toBeVisible();
    await button(page,"More").tap(); await expect(menu(page)).toBeVisible();
    await expect(row(page,"Notifications").locator(".ui-menu-value")).toHaveText("Off");
    await row(page,"Notifications").tap(); await expect(row(page,"Notifications").locator(".ui-menu-value")).toHaveText("On");
    await row(page,"Notifications").tap(); await expect(row(page,"Notifications").locator(".ui-menu-value")).toHaveText("Off");
    await expect(row(page,"Sound").locator(".ui-menu-value")).toHaveText("On");
    await row(page,"Sound").tap(); await expect(row(page,"Sound").locator(".ui-menu-value")).toHaveText("Off");
    await row(page,"Sound").tap(); await expect(row(page,"Sound").locator(".ui-menu-value")).toHaveText("On");
    await page.touchscreen.tap(5,400); await expect(menu(page)).not.toBeVisible();
    await button(page,"More").tap(); await expect(menu(page)).toBeVisible(); await page.keyboard.press("Escape"); await expect(menu(page)).not.toBeVisible(); await expect(button(page,"More")).toBeFocused();
    await button(page,"More").tap(); await row(page,"Settings").tap();
    await expect(page.getByRole("dialog",{name:"Settings",exact:true})).toBeVisible();
    await page.getByRole("dialog",{name:"Settings",exact:true}).getByRole("button",{name:"Close",exact:true}).click();
    await expect(page.getByRole("dialog",{name:"Settings",exact:true})).not.toBeVisible();
    await expect(button(page,"More")).toBeFocused();
  });
});

for (const width of [320,390,640]) for (const theme of ["light","dark"] as const) {
  test.describe(`geometry ${width} ${theme}`, () => {
    test.use({viewport:{width,height:844},isMobile:true,hasTouch:true});
    test("compact regions, 40px menu rows and 44px primary tap areas without horizontal page scroll", async ({page, request}, info) => {
      test.skip(info.project.name === "phone", "Own widths and themes");
      await request.post(`${mock}/test/project-config`, {data:{display_name:"A deliberately long project name that must fit one line on a phone"}});
      const snapshot=await (await request.get(`${mock}/test/snapshot`)).json();
      snapshot.channels.find((channel:{id:string})=>channel.id==="chn_global").name="a-very-long-channel-name-for-compact-phone-layout";
      snapshot.through_sequence++;await request.post(`${mock}/test/snapshot`,{data:snapshot});
      await notificationStand(page); await page.emulateMedia({colorScheme:theme}); await openPaired(page); await expectPageConnected(page);
      await height(page.locator("header.topbar"),48); await height(page.locator(".conversation-heading"),44);
      await paintedHeight(button(page,"Edit channel"),32);
      const projectStyle=await page.locator(".project-name h1").evaluate(el=>({wrap:getComputedStyle(el).whiteSpace,overflow:getComputedStyle(el).textOverflow}));
      expect.soft(projectStyle).toEqual({wrap:"nowrap",overflow:"ellipsis"});
      const title = await page.locator(".conversation-heading h2").evaluate(el => ({size:getComputedStyle(el).fontSize,weight:getComputedStyle(el).fontWeight,wrap:getComputedStyle(el).whiteSpace}));
      expect.soft(title.size).toBe("16px"); expect.soft(title.weight).toBe("600");
      await expectComposerText(page.getByRole("textbox",{name:"Message",exact:true}), "");
      const addressing = (await page.locator(".composer-meta").boundingBox())!;
      expect.soft(addressing.height).toBeGreaterThanOrEqual(31);
      for (const pill of await page.locator(".recipient-chips li").all()) {await height(pill,28);await expect(pill).toHaveCSS("font-size","13px");await paintedHeight(pill.getByRole("button"),20);}
      const priority = await page.getByRole("combobox",{name:"Priority",exact:true}).evaluate(el => {const b=el.getBoundingClientRect(),s=getComputedStyle(el);return {drawnHeight:b.height-parseFloat(s.borderTopWidth)-parseFloat(s.borderBottomWidth),font:s.fontSize};});
      expect.soft(Math.abs(priority.drawnHeight-32)).toBeLessThanOrEqual(1); expect.soft(priority.font).toBe("16px");
      const box=(await page.locator(".composer-box").boundingBox());
      expect(box,"text box region exists").not.toBeNull(); expect.soft(box!.height).toBeGreaterThanOrEqual(39);
      await page.getByRole("textbox",{name:"Message",exact:true}).fill("One line");
      await tapAreas(page,'header.topbar button, .conversation-heading button, .composer-meta button, .composer-meta select, .composer-box .attachment-picker button, .composer-box .send-button, .composer-box #composer-text');
      for(const label of ["Attach files","Send message"]) {
        const drawn=await button(page,label).evaluate(el=>{const b=el.getBoundingClientRect(),s=getComputedStyle(el);return {w:b.width-parseFloat(s.borderLeftWidth)-parseFloat(s.borderRightWidth),h:b.height-parseFloat(s.borderTopWidth)-parseFloat(s.borderBottomWidth)};});
        expect.soft(Math.abs(drawn.w-32)).toBeLessThanOrEqual(1);expect.soft(Math.abs(drawn.h-32)).toBeLessThanOrEqual(1);
      }
      await clearDefaultRecipients(page);
      for(const id of ["human_peer","mem_claude","mem_codex","mem_worker1"]) await chooseRecipient(page,id);
      await expect(page.locator(".recipient-chips button")).toHaveCount(4);
      await expect(page.locator(".add-recipient")).toHaveCount(1);
      const addBox=(await page.locator(".add-recipient").boundingBox())!,stripBox=(await page.locator(".recipient-chips").boundingBox())!;
      expect.soft(addBox.x+addBox.width,"Add recipient stays before the scrolling pills").toBeLessThanOrEqual(stripBox.x+.5);
      await expect(page.locator(".add-recipient")).toBeInViewport();
      await tapAreas(page,'.recipient-chips button, .add-recipient');
      const priorityBox=(await page.getByRole("combobox",{name:"Priority",exact:true}).boundingBox())!;
      expect.soft(priorityBox.x+priorityBox.width).toBeLessThanOrEqual(width);
      const strip=page.locator(".recipient-chips");
      const scrolls=await strip.evaluate(el=>el.scrollWidth>el.clientWidth);
      const pillRows=await strip.locator("li").evaluateAll(els=>els.map(el=>el.getBoundingClientRect().y));
      if(width<480) {
        expect.soft(scrolls).toBe(true);expect.soft(Math.max(...pillRows)-Math.min(...pillRows)).toBeLessThanOrEqual(1);
      } else {
        expect.soft(scrolls).toBe(false);expect.soft(Math.max(...pillRows)-Math.min(...pillRows)).toBeGreaterThan(1);
      }
      expect.soft(await page.evaluate(()=>document.documentElement.scrollWidth<=innerWidth)).toBe(true);
      await button(page,"More").tap(); await settleAnimations(page); const m=(await menu(page).boundingBox())!;
      expect.soft(Math.abs(m.width-260)).toBeLessThanOrEqual(1);
      const trigger=(await button(page,"More").boundingBox())!;expect.soft(Math.abs(m.x+m.width-trigger.x-trigger.width)).toBeLessThanOrEqual(1);
      const menuItems=menu(page).getByRole("menuitem");await expect(menuItems).toHaveCount(3);
      const menuRows=await menuItems.evaluateAll(items=>items.map(item=>{
        const box=item.getBoundingClientRect(),y=box.top+box.height/2,failures:string[]=[];
        for(const x of [box.left+2,box.left+box.width/2,box.right-2]) {
          const hit=document.elementFromPoint(x,y);
          if(!hit || (hit!==item && !item.contains(hit))) failures.push(`${item.textContent?.trim()}: row target blocked at ${x},${y} by ${hit?.tagName ?? "nothing"}`);
        }
        return {left:box.left,right:box.right,top:box.top,bottom:box.bottom,height:box.height,failures};
      }));
      for(const item of menuRows) {
        expect.soft(Math.abs(item.height-40),"compact menu row height is 40px").toBeLessThanOrEqual(1);
      }
      expect.soft(menuRows.flatMap(item=>item.failures),"menu items own their full row width").toEqual([]);
      for(let index=1;index<menuRows.length;index++) expect.soft(Math.abs(menuRows[index].top-menuRows[index-1].bottom),"compact menu rows are contiguous").toBeLessThanOrEqual(1);
      await page.keyboard.press("Escape");
      await button(page,"Search").tap();await settleAnimations(page);await paintedHeight(field(page),36);await height(page.locator("header.topbar"),48);
      await tapAreas(page,'.banner-search button, .banner-search input[type="search"]');
      expect.soft(await page.evaluate(()=>document.documentElement.scrollWidth<=innerWidth)).toBe(true);
    });
  });
}

async function expectPhoneHitTargetsNarrowComposer(page:Page,request:Parameters<Parameters<typeof test>[1]>[0]["request"]) {
    const snapshot=await(await request.get(`${mock}/test/snapshot`)).json();
    const template=snapshot.members.find((member:{id:string})=>member.id==="human_peer");
    for(let i=0;i<2;i++)for(const list of [snapshot.members,snapshot.live.members])list.push({...template,id:`PHONE_HIT_TARGETS_${i}`,display_name:`Extra recipient ${i+1}`});
    snapshot.through_sequence++;await request.post(`${mock}/test/snapshot`,{data:snapshot});
    await openPaired(page);await expectPageConnected(page);await clearDefaultRecipients(page);
    for(const id of ["human_peer","mem_claude","mem_codex","mem_worker1","PHONE_HIT_TARGETS_0","PHONE_HIT_TARGETS_1"])await chooseRecipient(page,id);
    const add=page.locator(".add-recipient"),strip=page.locator(".recipient-chips"),priority=page.getByRole("combobox",{name:"Priority",exact:true});
    await expect(strip.locator("li")).toHaveCount(6);await expect(add).toBeInViewport();await expect(priority).toBeInViewport();
    expect((await page.locator(".composer").boundingBox())!.width).toBeLessThan(480);
    await expect(priority).toHaveAccessibleName("Priority");await expect(priority.locator("..")).toHaveCSS("font-size","0px");
    const [addBox,stripBox,priorityBox]=await Promise.all([add.boundingBox(),strip.boundingBox(),priority.boundingBox()]);
    expect(addBox!.x+addBox!.width).toBeLessThanOrEqual(stripBox!.x+.5);expect(stripBox!.x+stripBox!.width).toBeLessThanOrEqual(priorityBox!.x+.5);
    await expect(strip).toHaveAttribute("data-more-after","");
    const mask=await strip.evaluate(el=>getComputedStyle(el).maskImage);expect(mask).toContain("linear-gradient");expect(mask).toContain("24px");
    expect(await strip.evaluate(el=>el.scrollWidth)).toBeGreaterThan(await strip.evaluate(el=>el.clientWidth));
    await priority.focus();await expect(priority).toBeFocused();expect(await page.evaluate(()=>document.documentElement.scrollWidth<=innerWidth)).toBe(true);
}

test.describe("narrow-composer recipient scroll cue", () => {
  test("390 phone: six pills keep Add recipient visible, show the far-edge fade and leave Priority reachable",async({page,request},info)=>{
    test.skip(info.project.name!=="phone","Own phone project");await page.setViewportSize({width:390,height:844});await expectPhoneHitTargetsNarrowComposer(page,request);
  });
  test("900 desktop: a narrow middle-column composer uses the same one-line strip",async({page,request},info)=>{
    test.skip(info.project.name==="phone","Own desktop project");await page.setViewportSize({width:900,height:844});await expectPhoneHitTargetsNarrowComposer(page,request);
  });
  test("1440 desktop: a wide composer keeps the wrapping recipient layout",async({page,request},info)=>{
    test.skip(info.project.name==="phone","Own desktop project");await page.setViewportSize({width:1440,height:900});
    const snapshot=await(await request.get(`${mock}/test/snapshot`)).json(),template=snapshot.members.find((member:{id:string})=>member.id==="human_peer");
    for(let i=0;i<2;i++)for(const list of [snapshot.members,snapshot.live.members])list.push({...template,id:`PHONE_HIT_TARGETS_wide_${i}`,display_name:`Extra wide recipient ${i+1}`});
    snapshot.through_sequence++;await request.post(`${mock}/test/snapshot`,{data:snapshot});await openPaired(page);await expectPageConnected(page);await clearDefaultRecipients(page);
    for(const id of ["human_peer","mem_claude","mem_codex","mem_worker1","PHONE_HIT_TARGETS_wide_0","PHONE_HIT_TARGETS_wide_1"])await chooseRecipient(page,id);
    const strip=page.locator(".recipient-chips"),add=page.locator(".add-recipient"),to=page.locator(".to-label"),rows=await strip.locator("li").evaluateAll(els=>els.map(el=>el.getBoundingClientRect().y));
    expect((await page.locator(".composer").boundingBox())!.width).toBeGreaterThanOrEqual(480);expect(Math.max(...rows)-Math.min(...rows)).toBeGreaterThan(1);
    const [toBox,addBox,stripBox]=await Promise.all([to.boundingBox(),add.boundingBox(),strip.boundingBox()]);expect(toBox!.x+toBox!.width).toBeLessThanOrEqual(addBox!.x+.5);expect(addBox!.x+addBox!.width).toBeLessThanOrEqual(stripBox!.x+.5);
    expect(await page.locator(".recipients-field > .to-label, .recipients-field > .add-recipient, .recipients-field > .recipient-chips").evaluateAll(els=>els.map(el=>el.classList.contains("to-label")?"To":el.classList.contains("add-recipient")?"Add":"Pills"))).toEqual(["To","Add","Pills"]);
    await expect(page.getByRole("combobox",{name:"Priority",exact:true}).locator("..")).not.toHaveCSS("font-size","0px");
  });
});


test.describe("breakpoint", () => {
  test.use({viewport:{width:641,height:844},isMobile:false,hasTouch:false});
  test("641/640 boundary switches compact controls and restores desktop layout", async ({page}, info) => {
    test.skip(info.project.name === "phone", "Own boundary widths");
    await openPaired(page); await expectPageConnected(page);
    for (const width of [641,640,641]) {
      await page.setViewportSize({width,height:844});
      if (width === 640) {
        await expect(button(page,"More")).toBeVisible();
        await expect(button(page,"Search")).toBeVisible();
        await expect(field(page)).not.toBeVisible();
        await expect(button(page,"Settings")).not.toBeVisible();
        await expect(button(page,"Notifications")).not.toBeVisible();
        await expect(button(page,"Message sound")).not.toBeVisible();
        await expect(button(page,"Members")).toBeVisible();
        await expect(page.locator(".send-keyhint")).not.toBeVisible();
        await height(page.locator("header.topbar"),48);
        await expect(page.locator(".composer-box")).toHaveCSS("display","grid");
      } else {
        await expect(button(page,"More")).not.toBeVisible();
        await expect(field(page)).toBeVisible();
        await expect(button(page,"Settings")).toBeVisible();
        await expect(button(page,"Notifications")).toBeVisible();
        await expect(button(page,"Message sound")).toBeVisible();
        await expect(page.locator(".composer-box")).toHaveCSS("display","contents");
      }
    }
  });
});

// the bounds walk checks painted overflow; these independently check the
// compact banner geometry and its invisible 44px control extensions.
for (const width of [320,390,640]) for (const theme of ["light","dark"] as const) {
  test.describe(`banners ${width} ${theme}`,()=>{
    test.use({viewport:{width,height:844},isMobile:true,hasTouch:true});
    test("For you, Mentions and Questions keep compact banners and reachable tap targets",async({page,request},info)=>{
      test.skip(info.project.name!=="desktop","explicit phone geometry runs once");
      await seedCatalogRoom(page,request);await page.emulateMedia({colorScheme:theme});
      await openPaired(page);await expectPageConnected(page);
      for(const id of ["room-for-you","room-mentions","room-questions"]) {
        await surfaces.find(s=>s.id===id)!.open(page);await settleAnimations(page);
        await height(page.locator(".conversation-heading"),44);
        const controls=page.locator(".conversation-heading-controls button");
        if(id!=="room-mentions") {
          expect(await controls.count()).toBeGreaterThan(0);
          if(id==="room-for-you")await height(button(page,"Mark all as read"),32);
          else {
            const group=page.locator(".conversation-heading-controls .segmented");
            await height(group,32);
            const halves=await group.locator("button").evaluateAll(els=>els.map(el=>{const b=el.getBoundingClientRect();return {left:b.left,right:b.right};}));
            expect(halves).toHaveLength(2);
            // Alice ruling: notes 344c5d7, no overlap and divider gap at most 1px.
            expect.soft(halves[1].left-halves[0].right,"switch halves do not overlap").toBeGreaterThanOrEqual(0);
            expect.soft(halves[1].left-halves[0].right,"switch divider gap is at most 1px").toBeLessThanOrEqual(1);
          }
          const banner=(await page.locator(".conversation-heading").boundingBox())!;
          for(const control of await controls.all()) {
            const b=(await control.boundingBox())!;
            expect.soft(Math.abs(b.y+b.height/2-22-banner.y),"44px tap extension stays inside its banner").toBeLessThanOrEqual(1);
          }
          await tapAreas(page,'.conversation-heading-controls button');
        }
        expect.soft(await page.evaluate(()=>document.documentElement.scrollWidth<=innerWidth)).toBe(true);
      }
    });
  });
}
