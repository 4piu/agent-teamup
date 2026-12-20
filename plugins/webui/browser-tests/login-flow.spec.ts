import {expectComposerText} from "./composer-editor-helpers";
import {expect, test, type Page} from "./csp-test";
import {firstVisibleArticle, useDemoHistory} from "./conversation-window";
const mock = `http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}`, prefix = "/test-launch/";
const fixture = async (request: import("@playwright/test").APIRequestContext) => (await request.get(`${mock}/test/auth`)).json();
async function settleConversationAtLatest(page: Page) {
  const scroller = page.locator("#message-scroller");
  const jump = page.getByRole("button", {name: /^Jump to latest/});
  await scroller.hover();
  await expect.poll(async () => {
    await page.mouse.wheel(0, 2_000);
    const gap = await scroller.evaluate(element => {
      element.scrollTop = element.scrollHeight;
      element.dispatchEvent(new Event("scroll"));
      return element.scrollHeight - element.clientHeight - element.scrollTop;
    });
    await page.waitForTimeout(100);
    return gap <= 2 && !await jump.isVisible();
  }).toBe(true);
}
test.beforeEach(async ({request}) => {await request.post(`${mock}/test/reset`);await request.post(`${mock}/test/seed-demo`);});
test("one raw code verification precedes naming and retains the ordinary URL through reload", async ({page, request}) => {
  const state = await fixture(request);await page.goto(`${mock}${prefix}`);
  const code = page.getByRole("textbox", {name:"Enter code",exact:true});
  await expect(page.getByRole("textbox", {name:"Browser name",exact:true})).toHaveCount(0);
  await code.fill(state.code.toLowerCase());await expect(code).toHaveValue(state.code.toLowerCase());
  expect((await fixture(request)).view.clients).toHaveLength(0);
  await page.getByRole("button", {name:"Pair browser",exact:true}).click();
  const name = page.getByRole("textbox", {name:"Browser name",exact:true});await expect(name).toBeFocused();
  expect(new URL(page.url()).pathname).toBe(prefix);expect((await fixture(request)).view.clients).toHaveLength(1);
  await name.fill("My verified browser");await page.getByRole("button", {name:"Save and continue",exact:true}).click();
  await expect(page.locator(".connection")).toHaveAttribute("data-state","connected");expect(new URL(page.url()).pathname).toBe(prefix);
  const current = await fixture(request);expect(current.view.clients).toHaveLength(1);expect(current.view.clients[0].name).toBe("My verified browser");
  await page.reload();await expect(page.locator(".connection")).toHaveAttribute("data-state","connected");expect(new URL(page.url()).pathname).toBe(prefix);
});
test("malformed pasted codes retain raw input without submitting or revealing device naming", async ({page, request}) => {
  await page.goto(`${mock}${prefix}`);const input = page.getByRole("textbox", {name:"Enter code",exact:true});
  await input.fill("AB12-CD34-extra");await input.press("Enter");await expect(input).toHaveValue("AB12-CD34-extra");
  await expect(input).toHaveAttribute("aria-invalid","true");expect((await fixture(request)).view.clients).toHaveLength(0);
  await expect(page.getByRole("textbox", {name:"Browser name",exact:true})).toHaveCount(0);
});
for (const theme of ["light","dark"] as const) test(`code and verified device naming are readable in ${theme}`, async ({page,request}, info) => {
  await page.setViewportSize({width:info.project.name === "phone" ? 320 : 1280,height:700});await page.emulateMedia({colorScheme:theme});
  const state = await fixture(request);await page.goto(`${mock}${prefix}`);
  await page.getByRole("textbox", {name:"Enter code",exact:true}).focus();
  await page.getByRole("textbox", {name:"Enter code",exact:true}).fill(state.code);await page.getByRole("button", {name:"Pair browser",exact:true}).click();
  await expect(page.getByRole("textbox", {name:"Browser name",exact:true})).toBeFocused();
  await page.getByRole("button", {name:"Continue with default",exact:true}).click();await expect(page.locator(".connection")).toHaveAttribute("data-state","connected");
  expect(new URL(page.url()).pathname).toBe(prefix);
});

test("denied explicit legacy entry shows the public address throughout repair and verified naming", async ({page, request}) => {
  const state = await fixture(request);await page.goto(`${mock}${state.path}`);
  await expect(page.getByRole("textbox", {name:"Enter code",exact:true})).toBeVisible();expect(new URL(page.url()).pathname).toBe(prefix);
  await page.getByRole("textbox", {name:"Enter code",exact:true}).fill(state.code);await page.getByRole("button", {name:"Pair browser",exact:true}).click();
  await expect(page.getByRole("textbox", {name:"Browser name",exact:true})).toBeFocused();expect(new URL(page.url()).pathname).toBe(prefix);
  expect((await fixture(request)).view.clients).toHaveLength(1);
  await page.getByRole("button", {name:"Continue with default",exact:true}).click();await expect(page.locator(".connection")).toHaveAttribute("data-state","connected");
  expect(new URL(page.url()).pathname).toBe(prefix);
});
for (const failure of ["getter","setItem"] as const) test(`explicit trusted entry warns and continues in memory after storage ${failure} failure`, async ({page}, info) => {
  await page.setViewportSize({width:info.project.name === "phone" ? 320 : 1280,height:700});
  const state = await fixture(page.request);
  const paired = await page.request.post(`${mock}${prefix}pair`, {headers:{Origin:mock},data:{code:state.code,name:"Existing trusted browser"}});expect(paired.ok()).toBe(true);
  await page.addInitScript(failure => {
    if (failure === "getter") Object.defineProperty(window,"localStorage",{configurable:true,get(){throw new DOMException("blocked","SecurityError");}});
    else Storage.prototype.setItem = () => {throw new DOMException("blocked","SecurityError");};
  }, failure);
  await page.goto(`${mock}${state.path}`);await expect(page.locator(".connection")).toHaveAttribute("data-state","connected");
  expect(new URL(page.url()).pathname).toBe(prefix);await expect(page.getByRole("status").filter({hasText:"This browser can't save the address. Reloading may need pairing again."})).toBeVisible();
  const text = page.getByRole("textbox", {name:"Message",exact:true});await text.fill("Memory-only tab still works");
  for (const control of [page.locator(".composer"), page.getByRole("button", {name:"Send message",exact:true})]) {
    await expect(control).toBeVisible();const box = (await control.boundingBox())!;expect(box.y).toBeGreaterThanOrEqual(0);expect(box.y+box.height).toBeLessThanOrEqual(page.viewportSize()!.height);
  }
  await page.getByRole("button", {name:"Send message",exact:true}).click();await expectComposerText(text, "");

  expect((await fixture(page.request)).view.clients).toHaveLength(1);
  await page.reload();await expect(page.getByRole("textbox", {name:"Enter code",exact:true})).toBeVisible();expect(new URL(page.url()).pathname).toBe(prefix);
  expect((await fixture(page.request)).view.clients).toHaveLength(1);
});
const addressWarningText = "This browser can't save the address. Reloading may need pairing again.";
const draftWarningText = "This browser can't keep this draft after a reload.";

async function trustedStorageFixture(page: Page) {
  await useDemoHistory(page.request, Array.from({length: 20}, (_, index) => `msg_${String(index + 60).padStart(3, "0")}`));
  const state = await fixture(page.request);
  const paired = await page.request.post(`${mock}${prefix}pair`, {
    headers: {Origin: mock},
    data: {code: state.code, name: "Existing trusted browser"},
  });
  expect(paired.ok()).toBe(true);
  return state.path as string;
}

async function openStorageFixture(page: Page, path: string, refuseAddress: boolean) {
  await page.addInitScript(refuseLocator => {
    const setItem = Storage.prototype.setItem;
    Storage.prototype.setItem = function (key, value) {
      const draftWrite = key.startsWith("teamup.webui.v1:") && key.includes(',"draft",');
      if ((draftWrite && document.documentElement.dataset.allowDraftWrite !== "true") ||
          (refuseLocator && key.startsWith("teamup:browser-locator:"))) {
        throw new DOMException("Storage refused", "QuotaExceededError");
      }
      setItem.call(this, key, value);
    };
  }, refuseAddress);
  await page.goto(`${mock}${path}`);
  await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
  await page.evaluate(() => document.fonts.ready.then(() => undefined));
}

test("a refused draft write leaves the Send box in place", async ({page}, info) => {
  await page.setViewportSize({width: info.project.name === "phone" ? 320 : 1280, height: 700});
  const path = await trustedStorageFixture(page);

  async function measureWarnings(tab: Page, refuseAddress: boolean) {
    await tab.setViewportSize(page.viewportSize()!);
    await openStorageFixture(tab, path, refuseAddress);

    const draft = tab.getByRole("textbox", {name: "Message", exact: true});
    const send = tab.getByRole("button", {name: "Send message", exact: true});
    const addressWarning = tab.getByText(addressWarningText, {exact: true});
    const draftWarning = tab.getByText(draftWarningText, {exact: true});
    const boxes = async () => {
      const [sendBox, draftBox, composerBox] = await Promise.all([
        send.boundingBox(),
        draft.boundingBox(),
        tab.locator(".composer").boundingBox(),
      ]);
      if (!sendBox || !draftBox || !composerBox) throw new Error("Expected visible composer controls");
      return {sendBox, draftBox, composerBox};
    };

    if (refuseAddress) await expect(addressWarning).toBeVisible();
    else await expect(addressWarning).toHaveCount(0);
    await expect(draftWarning).toHaveCount(0);
    await draft.fill("Unsaved draft");
    const before = await boxes();
    await expect(draftWarning).toHaveCount(0);
    await draft.blur();
    await expect(draftWarning).toBeVisible();
    expect.soft(await boxes()).toEqual(before);

    const draftNote = (await draftWarning.boundingBox())!;
    expect.soft(draftNote.y + draftNote.height, "draft warning clears the composer").toBeLessThanOrEqual(before.composerBox.y);
    let notesTop = draftNote.y;
    if (refuseAddress) {
      const locatorNote = (await addressWarning.boundingBox())!;
      expect.soft(locatorNote.y + locatorNote.height, "address warning precedes draft warning").toBeLessThanOrEqual(draftNote.y);
      notesTop = locatorNote.y;
    }

    const scroller = tab.locator("#message-scroller");
    const newest = scroller.locator('li[data-message-id="msg_079"]');
    const jumpToLatest = tab.getByRole("button", {name: /^Jump to latest/});
    await settleConversationAtLatest(tab);
    await expect(jumpToLatest).toBeHidden();
    await expect(newest).toBeVisible();
    const newestBox = (await newest.boundingBox())!;
    expect.soft(newestBox.y + newestBox.height, "newest message clears the warnings at the latest").toBeLessThanOrEqual(notesTop);

    await scroller.hover();
    await tab.mouse.wheel(0, -300);
    await expect(jumpToLatest).toBeVisible();
    const jumpBox = (await jumpToLatest.boundingBox())!;
    expect.soft(jumpBox.y + jumpBox.height, "Jump to latest clears the warnings").toBeLessThanOrEqual(notesTop);
    return before;
  }

  const neither = await measureWarnings(page, false);
  const addressTab = await page.context().newPage();
  try {
    expect(await measureWarnings(addressTab, true)).toEqual(neither);
  } finally {
    await addressTab.close();
  }
});
async function changeDraftWarning(page: Page, show: boolean) {
  await page.evaluate(allow => { document.documentElement.dataset.allowDraftWrite = String(allow); }, !show);
  const draft = page.getByRole("textbox", {name: "Message", exact: true});
  await draft.fill(show ? "Unsaved draft" : "Saved draft");
  await draft.blur();
  const warning = page.getByText(draftWarningText, {exact: true});
  if (show) await expect(warning).toBeVisible();
  else await expect(warning).toHaveCount(0);
  // Let the overlay measurement and the conversation resize observer run.
  await page.evaluate(() => new Promise<void>(done => requestAnimationFrame(() => requestAnimationFrame(() => done()))));
}

test("storage warnings keep the conversation pinned or preserve the reading position", async ({page}, info) => {
  await page.setViewportSize({width: info.project.name === "phone" ? 320 : 1280, height: 700});
  const path = await trustedStorageFixture(page);

  for (const refuseAddress of [false, true]) {
    const tab = await page.context().newPage();
    try {
      await tab.setViewportSize(page.viewportSize()!);
      await openStorageFixture(tab, path, refuseAddress);
      const scroller = tab.locator("#message-scroller");
      const jump = tab.getByRole("button", {name: /^Jump to latest/});
      const gap = () => scroller.evaluate(el => el.scrollHeight - el.clientHeight - el.scrollTop);
      const address = tab.getByText(addressWarningText, {exact: true});
      if (refuseAddress) await expect(address).toBeVisible();
      else await expect(address).toHaveCount(0);
      await expect(tab.getByText(draftWarningText, {exact: true})).toHaveCount(0);
      await settleConversationAtLatest(tab);
      await expect(jump).toBeHidden();
      const prefix = refuseAddress ? "both warnings" : "draft warning";
      for (const show of [true, false]) {
        await changeDraftWarning(tab, show);
        const warningOverlay = tab.locator(".pane-notes");
        if (show) await expect.soft(warningOverlay, "draft warning is in the conversation overlay").toBeVisible({timeout: 1500});
        expect.soft(await gap(), `bottom gap when ${prefix} ${show ? "appear" : "clear"}`).toBeLessThanOrEqual(2);
      }

      await scroller.hover();
      await tab.mouse.wheel(0, -420);
      await expect(jump).toBeVisible();
      const anchor = await firstVisibleArticle(tab);
      for (const show of [true, false]) {
        await changeDraftWarning(tab, show);
        const after = await firstVisibleArticle(tab);
        expect.soft(after.id, `first visible row when ${prefix} ${show ? "appear" : "clear"}`).toBe(anchor.id);
        expect.soft(Math.abs(after.top - anchor.top), "first visible article stays within 4 px").toBeLessThanOrEqual(4);
      }
    } finally {
      await tab.close();
    }
  }
});

test("Tab reveals a message control above both storage warnings", async ({page}, info) => {
  await page.setViewportSize({width: info.project.name === "phone" ? 320 : 1280, height: 700});
  await openStorageFixture(page, await trustedStorageFixture(page), true);
  const address = page.getByText(addressWarningText, {exact: true});
  await expect(address).toBeVisible();
  await changeDraftWarning(page, true);
  const overlay = page.locator(".pane-notes");
  await expect(overlay).toBeVisible();

  const scroller = page.locator("#message-scroller");
  await scroller.evaluate(el => { el.scrollTop = el.scrollHeight; });
  const article = scroller.locator('li[data-message-id="msg_077"] article');
  await expect(article).toBeAttached();
  await article.evaluate(node => {
    const region = node.closest("#message-scroller")!;
    // Move the row below the visible edge, but leave it mounted in overscan.
    region.scrollTop += node.querySelector("header")!.getBoundingClientRect().top -
      region.getBoundingClientRect().bottom - 20;
    node.focus({preventScroll: true});
  });
  await expect(article).toBeFocused();
  const before = (await article.boundingBox())!;
  const viewport = (await scroller.boundingBox())!;
  expect(before.y, "the row starts below the pane before native Tab").toBeGreaterThan(viewport.y + viewport.height);
  await page.keyboard.press("Tab");
  const control = article.locator("button:focus");
  await expect(control).toHaveCount(1);
  await expect.poll(async () => {
    const [focused, warning] = await Promise.all([control.boundingBox(), overlay.boundingBox()]);
    return focused && warning ? focused.y + focused.height - warning.y : Infinity;
  }, {message: "the focused message control clears the warning overlay"}).toBeLessThanOrEqual(0);
});

test("remembered public entry retries a lost proof without offering another pair", async ({page}) => {
  const state = await fixture(page.request);await page.goto(`${mock}${prefix}`);await page.getByRole("textbox", {name:"Enter code",exact:true}).fill(state.code);await page.getByRole("button", {name:"Pair browser",exact:true}).click();await page.getByRole("button", {name:"Continue with default",exact:true}).click();await expect(page.locator(".connection")).toHaveAttribute("data-state","connected");
  let proofs=0,pairs=0;page.on("request",request=>{const path=new URL(request.url()).pathname;if(path.endsWith("/pair"))pairs++;});
  await page.route("**/browser-session",async route=>{if(++proofs===1)await route.abort("failed");else await route.continue();});
  await page.reload();await expect(page.getByRole("button",{name:"Try again",exact:true})).toBeVisible();await expect(page.getByRole("textbox",{name:"Enter code",exact:true})).toHaveCount(0);expect(new URL(page.url()).pathname).toBe(prefix);expect(proofs).toBe(1);expect(pairs).toBe(0);
  await page.getByRole("button",{name:"Try again",exact:true}).click();await expect(page.locator(".connection")).toHaveAttribute("data-state","connected");expect(proofs).toBe(2);expect(pairs).toBe(0);expect(new URL(page.url()).pathname).toBe(prefix);
});
test("a definitive retry denial leaves proof-only mode for current-code pairing", async ({page}) => {
  const state = await fixture(page.request);await page.goto(`${mock}${prefix}`);await page.getByRole("textbox", {name:"Enter code",exact:true}).fill(state.code);await page.getByRole("button", {name:"Pair browser",exact:true}).click();await page.getByRole("button", {name:"Continue with default",exact:true}).click();await expect(page.locator(".connection")).toHaveAttribute("data-state","connected");
  let proofs=0,pairs=0;page.on("request",request=>{if(new URL(request.url()).pathname.endsWith("/pair"))pairs++;});await page.route("**/browser-session",async route=>{if(++proofs===1)await route.abort("failed");else await route.fulfill({status:401,contentType:"application/json",body:JSON.stringify({error:{message:"Pair this browser again."}})});});
  await page.reload();await expect(page.getByRole("button",{name:"Try again",exact:true})).toBeVisible();await page.getByRole("button",{name:"Try again",exact:true}).click();await expect(page.getByRole("textbox",{name:"Enter code",exact:true})).toBeVisible();await expect(page.getByRole("button",{name:"Try again",exact:true})).toHaveCount(0);expect(new URL(page.url()).pathname).toBe(prefix);expect(proofs).toBe(2);expect(pairs).toBe(0);
});
test("explicit authenticated entry retries its lost proof at the public address without pairing", async ({page}) => {
  const state=await fixture(page.request);const paired=await page.request.post(`${mock}${prefix}pair`,{headers:{Origin:mock},data:{code:state.code,name:"Existing trusted browser"}});expect(paired.ok()).toBe(true);const path=(await paired.json()).authenticated_path;
  let proofs=0,pairs=0;page.on("request",request=>{if(new URL(request.url()).pathname.endsWith("/pair"))pairs++;});await page.route("**/browser-session",async route=>{if(++proofs===1)await route.abort("failed");else await route.continue();});
  await page.goto(`${mock}${path}`);await expect(page.getByRole("button",{name:"Try again",exact:true})).toBeVisible();await expect(page.getByRole("textbox",{name:"Enter code",exact:true})).toHaveCount(0);expect(new URL(page.url()).pathname).toBe(prefix);expect(proofs).toBe(1);expect(pairs).toBe(0);
  await page.getByRole("button",{name:"Try again",exact:true}).click();await expect(page.locator(".connection")).toHaveAttribute("data-state","connected");expect(proofs).toBe(2);expect(pairs).toBe(0);expect(new URL(page.url()).pathname).toBe(prefix);
  await page.reload();await expect(page.locator(".connection")).toHaveAttribute("data-state","connected");expect(proofs).toBe(3);expect(pairs).toBe(0);expect(new URL(page.url()).pathname).toBe(prefix);
});
test("post-pair proof loss retries the receipt without a second pair and reaches naming", async ({page}) => {
  const state=await fixture(page.request);let proofs=0,pairs=0;page.on("request",request=>{if(new URL(request.url()).pathname.endsWith("/pair"))pairs++;});await page.route("**/browser-session",async route=>{if(++proofs===1)await route.abort("failed");else await route.continue();});
  await page.goto(`${mock}${prefix}`);await page.getByRole("textbox",{name:"Enter code",exact:true}).fill(state.code);await page.getByRole("button",{name:"Pair browser",exact:true}).click();await expect(page.getByRole("button",{name:"Try again",exact:true})).toBeVisible();expect(proofs).toBe(1);expect(pairs).toBe(1);expect((await fixture(page.request)).view.clients).toHaveLength(1);
  await page.getByRole("button",{name:"Try again",exact:true}).click();await expect(page.getByRole("textbox",{name:"Browser name",exact:true})).toBeFocused();expect(proofs).toBe(2);expect(pairs).toBe(1);expect(new URL(page.url()).pathname).toBe(prefix);
});
