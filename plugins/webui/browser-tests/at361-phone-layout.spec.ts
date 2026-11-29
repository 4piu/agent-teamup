import {expect, test, type Page, type Locator} from "./csp-test";
import {expectPageConnected, openPaired} from "./auth-helpers";
import {clearDefaultRecipients, chooseRecipient} from "./composer-helpers";

const mock = `http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}`;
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
async function tapAreas(page: Page, selector: string) {
  const findings = await page.locator(selector).evaluateAll(elements => {
    const controls = elements.filter(el => el.getClientRects().length && getComputedStyle(el).visibility !== "hidden");
    const failures: string[] = [];
    const rects = controls.map(el => el.getBoundingClientRect());
    const name = (el: Element) => el.getAttribute("aria-label") ?? el.textContent?.trim() ?? el.tagName;
    controls.forEach((el, index) => {
      const b = rects[index];
      if (b.width < 43.5 || b.height < 43.5) failures.push(`${name(el)} tap box ${b.width} x ${b.height}`);
      // Painted controls may be smaller; test the actual clickable border box, including its invisible extension.
      for (const [x, y] of [[b.left + .5,b.top + b.height/2],[b.right - .5,b.top+b.height/2],[b.left+b.width/2,b.top+.5],[b.left+b.width/2,b.bottom-.5]]) {
        const hit = document.elementFromPoint(x,y);
        if (!hit || !(el === hit || el.contains(hit))) failures.push(`${name(el)} tap edge is clipped or covered at ${x},${y}`);
      }
      for (let other = 0; other < index; other++) {
        const a = rects[other];
        const overlapW = Math.min(a.right,b.right)-Math.max(a.left,b.left);
        const overlapH = Math.min(a.bottom,b.bottom)-Math.max(a.top,b.top);
        if (overlapW > .5 && overlapH > .5) failures.push(`${name(el)} overlaps ${name(controls[other])}: ${overlapW} x ${overlapH}`);
      }
    });
    return {count: controls.length, failures};
  });
  expect(findings.count).toBeGreaterThan(0);
  expect.soft(findings.failures, "44px tap areas, unobstructed and non-overlapping").toEqual([]);
}

test.beforeEach(async ({request}) => {
  await request.post(`${mock}/test/reset`);
  await request.post(`${mock}/test/seed-demo`);
});

test.describe("AT-361 compact phone", () => {
  test.use({viewport: {width:390,height:844}, isMobile:true, hasTouch:true});
  test("B-1 search opens on demand; Back, Escape and a result close it; panes remain reachable", async ({page}, info) => {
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
      await height(page.locator("header.topbar"),48); await height(field(page),36);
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

  test("B-2 More toggles Notifications and Sound, closes outside and by Escape, and restores focus after Settings", async ({page}, info) => {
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
    await button(page,"More").tap(); await page.keyboard.press("Escape"); await expect(menu(page)).not.toBeVisible(); await expect(button(page,"More")).toBeFocused();
    await button(page,"More").tap(); await row(page,"Settings").tap();
    await expect(page.getByRole("dialog",{name:"Settings",exact:true})).toBeVisible();
    await page.getByRole("dialog",{name:"Settings",exact:true}).getByRole("button",{name:"Close",exact:true}).click();
    await expect(page.getByRole("dialog",{name:"Settings",exact:true})).not.toBeVisible();
    await expect(button(page,"More")).toBeFocused();
  });
});

for (const width of [320,390,640]) for (const theme of ["light","dark"] as const) {
  test.describe(`AT-361 geometry ${width} ${theme}`, () => {
    test.use({viewport:{width,height:844},isMobile:true,hasTouch:true});
    test("B-3 compact regions and 44px tap areas without horizontal page scroll", async ({page, request}, info) => {
      test.skip(info.project.name === "phone", "Own widths and themes");
      await request.post(`${mock}/test/project-config`, {data:{display_name:"A deliberately long project name that must fit one line on a phone"}});
      const snapshot=await (await request.get(`${mock}/test/snapshot`)).json();
      snapshot.channels.find((channel:{id:string})=>channel.id==="chn_global").name="a-very-long-channel-name-for-compact-phone-layout";
      snapshot.through_sequence++;await request.post(`${mock}/test/snapshot`,{data:snapshot});
      await notificationStand(page); await page.emulateMedia({colorScheme:theme}); await openPaired(page); await expectPageConnected(page);
      await height(page.locator("header.topbar"),48); await height(page.locator(".conversation-heading"),40);
      const projectStyle=await page.locator(".project-name h1").evaluate(el=>({wrap:getComputedStyle(el).whiteSpace,overflow:getComputedStyle(el).textOverflow}));
      expect.soft(projectStyle).toEqual({wrap:"nowrap",overflow:"ellipsis"});
      const title = await page.locator(".conversation-heading h2").evaluate(el => ({size:getComputedStyle(el).fontSize,weight:getComputedStyle(el).fontWeight,wrap:getComputedStyle(el).whiteSpace}));
      expect.soft(title.size).toBe("16px"); expect.soft(title.weight).toBe("600");
      await expect(page.getByRole("textbox",{name:"Message",exact:true})).toHaveValue("");
      const addressing = (await page.locator(".composer-meta").boundingBox())!;
      expect.soft(addressing.height).toBeGreaterThanOrEqual(31);
      for (const pill of await page.locator(".recipient-chips li").all()) await height(pill,28);
      const priority = await page.getByRole("combobox",{name:"Priority",exact:true}).evaluate(el => {const b=el.getBoundingClientRect(),s=getComputedStyle(el);return {drawnHeight:b.height-parseFloat(s.borderTopWidth)-parseFloat(s.borderBottomWidth),font:s.fontSize};});
      expect.soft(Math.abs(priority.drawnHeight-32)).toBeLessThanOrEqual(1); expect.soft(priority.font).toBe("13px");
      const box=(await page.locator(".composer-box").boundingBox());
      expect(box,"text box region exists").not.toBeNull(); expect.soft(box!.height).toBeGreaterThanOrEqual(39);
      await page.getByRole("textbox",{name:"Message",exact:true}).fill("One line");
      await tapAreas(page,'header.topbar button, .conversation-heading button, .composer-meta button, .composer-meta select, .composer-box .attachment-picker button, .composer-box .send-button');
      for(const label of ["Attach files","Send message"]) {
        const drawn=await button(page,label).evaluate(el=>{const b=el.getBoundingClientRect(),s=getComputedStyle(el);return {w:b.width-parseFloat(s.borderLeftWidth)-parseFloat(s.borderRightWidth),h:b.height-parseFloat(s.borderTopWidth)-parseFloat(s.borderBottomWidth)};});
        expect.soft(Math.abs(drawn.w-32)).toBeLessThanOrEqual(1);expect.soft(Math.abs(drawn.h-32)).toBeLessThanOrEqual(1);
      }
      await clearDefaultRecipients(page);
      for(const id of ["human_peer","mem_claude","mem_codex","mem_worker1","mem_worker2"]) await chooseRecipient(page,id);
      const priorityBox=(await page.getByRole("combobox",{name:"Priority",exact:true}).boundingBox())!;
      expect.soft(priorityBox.x+priorityBox.width).toBeLessThanOrEqual(width);
      const strip=page.locator(".recipient-chips");
      expect.soft(await strip.evaluate(el=>el.scrollWidth>el.clientWidth)).toBe(true);
      const pillRows=await strip.locator("li").evaluateAll(els=>els.map(el=>el.getBoundingClientRect().y));
      expect.soft(Math.max(...pillRows)-Math.min(...pillRows)).toBeLessThanOrEqual(1);
      expect.soft(await page.evaluate(()=>document.documentElement.scrollWidth<=innerWidth)).toBe(true);
      await button(page,"More").tap(); const m=(await menu(page).boundingBox())!;
      expect.soft(Math.abs(m.width-260)).toBeLessThanOrEqual(1);
      const trigger=(await button(page,"More").boundingBox())!;expect.soft(Math.abs(m.x+m.width-trigger.x-trigger.width)).toBeLessThanOrEqual(1);
      for(const item of await menu(page).getByRole("menuitem").all()) await height(item,44);
      await tapAreas(page,'[role="menu"] [role="menuitem"]');await page.keyboard.press("Escape");
      await button(page,"Search").tap();await height(field(page),36);await height(page.locator("header.topbar"),48);
      await tapAreas(page,'.banner-search button, .banner-search input[type="search"]');
      expect.soft(await page.evaluate(()=>document.documentElement.scrollWidth<=innerWidth)).toBe(true);
    });
  });
}


test.describe("AT-361 breakpoint", () => {
  test.use({viewport:{width:641,height:844},isMobile:false,hasTouch:false});
  test("B-3 641/640 boundary switches compact controls and restores desktop layout", async ({page}, info) => {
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
