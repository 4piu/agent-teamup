import AxeBuilder from "./axe";
import {boundsFindings} from "./bounds";
import {expect, test, type Locator, type Page, type TestInfo} from "./csp-test";
import {openPaired} from "./auth-helpers";
import {openSettings} from "./phone-controls";
import {prepareWorkerCard, seedCatalogRoom, settleOpening, settleScroll, surfaces, useMock} from "./catalog-surfaces";
import {settleSeen, watchSeen} from "./seen-helpers";
import {languageStorageKey} from "./language-fixtures";
import {arabicPage} from "./arabic-localize";

const mock = `http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}`;
const tags = ["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa"];
useMock(mock);

async function storedLanguage(page: Page, language: "en" | "ar") {
  await page.addInitScript(([key, value]) => localStorage.setItem(key, JSON.stringify(value)), [languageStorageKey, language] as const);
}

async function openArabic(page: Page) {
  await storedLanguage(page, "ar");
  await openPaired(page);
  await expect(page.locator("html")).toHaveAttribute("lang", "ar");
  await expect(page.locator("html")).toHaveAttribute("dir", "rtl");
  await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
  return arabicPage(page);
}

async function assertBoundsAndAxe(page: Page, info: TestInfo, name: string, scope = "body") {
  const findings = await boundsFindings(page, name, scope);
  if (findings.length) await info.attach("layout-bounds.json", {body: JSON.stringify(findings, null, 2), contentType: "application/json"});
  expect(findings.map(item => `${item.kind}: ${item.elements.join(" | ")} (${item.note})`), "layout bounds").toEqual([]);
  const axe = await new AxeBuilder({page}).options({resultTypes: ["violations"]}).withTags(tags).analyze();
  if (axe.violations.length) await info.attach("axe.json", {body: JSON.stringify(axe.violations, null, 2), contentType: "application/json"});
  expect(axe.violations, "accessibility scan").toEqual([]);
}

async function missingArabicGlyphs(page: Page) {
  return page.evaluate(() => {
    const text = Array.from(document.querySelectorAll("body *"))
      .filter(element => {
        const style = getComputedStyle(element);
        const box = element.getBoundingClientRect();
        return style.visibility !== "hidden" && style.display !== "none" && box.width > 0 && box.height > 0;
      })
      .map(element => element.childNodes.length === 1 && element.firstChild?.nodeType === Node.TEXT_NODE ? element.textContent ?? "" : "")
      .join("");
    const characters = [...new Set(Array.from(text).filter(character => /\p{Script=Arabic}/u.test(character)))];
    const canvas = document.createElement("canvas");
    canvas.width = 64; canvas.height = 64;
    const context = canvas.getContext("2d", {willReadFrequently: true})!;
    const pixels = (value: string) => {
      context.clearRect(0, 0, 64, 64);
      context.font = '32px "Noto Sans Arabic"';
      context.fillStyle = "#000";
      context.fillText(value, 4, 42);
      return Array.from(context.getImageData(0, 0, 64, 64).data);
    };
    const missing = pixels("\u{10ffff}");
    return {count: characters.length, missing: characters.filter(character => {
      if (!document.fonts.check('32px "Noto Sans Arabic"', character)) return true;
      const rendered = pixels(character);
      return rendered.every((value, index) => value === missing[index]);
    })};
  });
}

const sceneMessages: Record<string, string> = {
  "room-long-message": "msg_real_long",
  "room-image-attachment": "msg_real_image",
  "room-urgent-and-low": "msg_real_urgent",
  "room-receipts-popover": "msg_real_eight",
  "room-message-actions": "msg_real_urgent",
  "emoji-picker": "msg_real_urgent",
  "room-eight-recipients": "msg_real_eight",
  "dialog-image-viewer": "msg_real_image",
};

async function materializeSceneMessage(page: Page, id: string) {
  const row = page.locator(`[data-message-id="${id}"]`);
  const scroller = page.locator("#message-scroller");
  for (let step = 0; step <= 12; step++) {
    await scroller.evaluate((element, ratio) => {
      element.scrollTop = Math.round((element.scrollHeight - element.clientHeight) * ratio);
      element.dispatchEvent(new Event("scroll"));
    }, 1 - step / 12);
    await page.evaluate(() => new Promise<void>(done => requestAnimationFrame(() => requestAnimationFrame(() => done()))));
    await page.waitForTimeout(100);
    if (await row.count()) {
      await row.evaluate(element => element.scrollIntoView({block: "nearest"}));
      await page.evaluate(() => new Promise<void>(done => requestAnimationFrame(() => requestAnimationFrame(() => done()))));
      if (await row.isVisible()) return;
    }
  }
  const state = await scroller.evaluate(element => ({
    top: element.scrollTop,
    height: element.clientHeight,
    scrollHeight: element.scrollHeight,
    rows: Array.from(element.querySelectorAll<HTMLElement>("[data-message-id]"), row => row.dataset.messageId),
  }));
  throw new Error(`arabic-rtl scene message ${id} was not materialized: ${JSON.stringify(state)}`);
}

test("language choice exposes Arabic and applies lang and dir together", async ({page}, info) => {
  test.skip(info.project.name !== "desktop", "one persisted-language route is sufficient");
  await openPaired(page);
  await openSettings(page);
  const panel = page.getByRole("dialog", {name: "Settings", exact: true});
  await panel.getByRole("tab", {name: "General", exact: true}).click();
  const language = panel.locator("#settings-language");
  await expect(language.locator('option[value="ar"]')).toHaveText("العربية");
  await language.selectOption("ar");
  await expect(page.locator("html")).toHaveAttribute("lang", "ar");
  await expect(page.locator("html")).toHaveAttribute("dir", "rtl");
  await page.reload();
  await expect(page.locator("html")).toHaveAttribute("lang", "ar");
  await expect(page.locator("html")).toHaveAttribute("dir", "rtl");
});

for (const width of [1440, 900, 390]) test.describe(`Arabic catalog at ${width}`, () => {
  const phone = width === 390;
  test.use({viewport: {width, height: phone ? 844 : 900}, isMobile: phone, hasTouch: phone});
  for (const theme of ["light", "dark"] as const) for (const surface of surfaces) {
    test(`${theme} ${surface.id}`, async ({page, request}, info) => {
      test.skip(info.project.name !== (phone ? "phone" : "desktop"), "the case fixes its own desktop or phone viewport");
      test.setTimeout(90_000);
      watchSeen(page);
      await seedCatalogRoom(page, request);
      if (surface.id === "member-card-worker") await prepareWorkerCard(page);
      const view = await openArabic(page);
      // Catalog scene helpers receive the localized Page proxy so their
      // locators use Arabic. Register that exact object as well: some helpers
      // settle Seen internally before this test reaches its own settle call.
      watchSeen(view as Page);
      await page.evaluate(value => { document.documentElement.dataset.theme = value; }, theme);
      await settleOpening(page);
      if (["room-receipts-popover", "room-message-actions", "emoji-picker", "dialog-image-viewer"].includes(surface.id)) {
        await page.locator("#message-scroller").dispatchEvent(phone ? "touchmove" : "wheel");
      }
      const sceneMessage = sceneMessages[surface.id];
      if (sceneMessage) await materializeSceneMessage(page, sceneMessage);
      await surface.open(view as Page);
      await settleOpening(page, true);
      await settleSeen(page);
      await settleScroll(page);
      await assertBoundsAndAxe(page, info, `ar-${width}-${theme}-${surface.id}`, surface.scope ?? "body");
      const glyphs = await missingArabicGlyphs(page);
      expect(glyphs.count, "scene contains Arabic catalog text").toBeGreaterThan(0);
      expect(glyphs.missing, "every visible Arabic code point has a rendered glyph").toEqual([]);
    });
  }
});

type Rect = {x: number; y: number; width: number; height: number};
const rect = async (locator: Locator): Promise<Rect> => (await locator.boundingBox())!;
const settledRenderedRect = (locator: Locator): Promise<Rect> => locator.evaluate(async element => {
  const read = (): Rect => {
    const {x, y, width, height} = element.getBoundingClientRect();
    return {x, y, width, height};
  };
  const frame = () => new Promise<void>(resolve => requestAnimationFrame(() => resolve()));
  let previous = read();
  let stableFrames = 0;
  for (let count = 0; count < 300; count++) {
    await frame();
    const current = read();
    const delta = Math.max(
      Math.abs(current.x - previous.x),
      Math.abs(current.y - previous.y),
      Math.abs(current.width - previous.width),
      Math.abs(current.height - previous.height),
    );
    stableFrames = delta <= 0.01 ? stableFrames + 1 : 0;
    if (stableFrames >= 8) return current;
    previous = current;
  }
  throw new Error(`rendered geometry did not settle across frames: ${JSON.stringify(previous)}`);
});
const mirrored = (english: Rect, arabic: Rect, viewport: number, label: string) => {
  expect(Math.abs(arabic.x - (viewport - english.x - english.width)), label).toBeLessThanOrEqual(2);
};
const mirroredStart = (english: Rect, arabic: Rect, viewport: number, label: string) => {
  expect(Math.abs(arabic.x + arabic.width - (viewport - english.x)), label).toBeLessThanOrEqual(2);
};

async function roomBoxes(page: Page, language: "en" | "ar") {
  await storedLanguage(page, language);
  await openPaired(page);
  await expect(page.locator("html")).toHaveAttribute("dir", language === "ar" ? "rtl" : "ltr");
  return {
    channels: await rect(page.locator("#channel-panel")),
    main: await rect(page.locator("main")),
    members: await rect(page.locator("#roster-panel")),
  };
}

test.describe("mirrored frame", () => {
  test.use({viewport: {width: 1440, height: 900}});
  test("room, Settings, member card and popover mirror at 1440", async ({page, request}, info) => {
    test.skip(info.project.name !== "desktop", "desktop geometry");
    await seedCatalogRoom(page, request);
    const english = await roomBoxes(page, "en");
    await page.close();
    const arPage = await page.context().newPage();
    await seedCatalogRoom(arPage, request);
    const arabic = await roomBoxes(arPage, "ar");
    mirrored(english.channels, arabic.channels, 1440, "channel panel");
    mirrored(english.main, arabic.main, 1440, "conversation");
    mirrored(english.members, arabic.members, 1440, "members panel");
    await arPage.close();

    const measure = async (language: "en" | "ar", surfaceID: string) => {
      const fresh = await page.context().newPage();
      await seedCatalogRoom(fresh, request);
      if (surfaceID === "member-card-worker") await prepareWorkerCard(fresh);
      await storedLanguage(fresh, language);
      await openPaired(fresh);
      const view = language === "ar" ? arabicPage(fresh) : fresh;
      const surface = surfaces.find(item => item.id === surfaceID)!;
      await surface.open(view as Page);
      const box = await rect(fresh.locator(surface.scope ?? "body").filter({visible: true}).first());
      await fresh.close();
      return box;
    };
    for (const surface of ["settings-general", "member-card-worker", "usage-popover"]) {
      const english = await measure("en", surface);
      const arabic = await measure("ar", surface);
      if (surface === "usage-popover") mirrored(english, arabic, 1440, `${surface} anchored edge`);
      else mirroredStart(english, arabic, 1440, `${surface} anchored edge`);
    }
  });
});

test.describe("phone drawer", () => {
  test.use({viewport: {width: 390, height: 844}, isMobile: true, hasTouch: true});
  test("channel drawer mirrors at 390", async ({page, request}, info) => {
    test.skip(info.project.name !== "phone", "phone drawer geometry");
    const measure = async (language: "en" | "ar") => {
      await seedCatalogRoom(page, request);
      await storedLanguage(page, language);
      await openPaired(page);
      const view = language === "ar" ? arabicPage(page) : page;
      await view.getByRole("button", {name: "Channels", exact: true}).click();
      const drawer = page.locator("#channel-panel");
      await expect(drawer).toBeVisible();
      const box = await settledRenderedRect(drawer);
      await page.close();
      return box;
    };
    const english = await measure("en");
    const fresh = await page.context().newPage();
    page = fresh;
    const arabic = await measure("ar");
    await info.attach("phone-drawer-geometry.json", {
      body: JSON.stringify({viewport: 390, english, arabic}, null, 2),
      contentType: "application/json",
    });
    mirrored(english, arabic, 390, "phone channel drawer");
  });
});

test.describe("RTL controls", () => {
  test.use({viewport: {width: 1440, height: 900}});
  test("resizers and Settings tabs follow the reading side", async ({page, request}, info) => {
    test.skip(info.project.name !== "desktop", "desktop resizers");
    await seedCatalogRoom(page, request);
    const view = await openArabic(page);
    const separators = page.locator(".panel-resizer");
    await expect(separators).toHaveCount(2);
    for (const [index, panel, toward, away, rightDelta] of [[0, "#channel-panel", -40, 40, -1], [1, "#roster-panel", 40, -40, 1]] as const) {
      const handle = separators.nth(index);
      const panelWidth = async () => (await rect(page.locator(panel))).width;
      const before = await panelWidth();
      await handle.focus();
      await page.keyboard.press("ArrowRight");
      expect(Math.sign((await panelWidth()) - before), `${panel} ArrowRight`).toBe(rightDelta);
      await page.keyboard.press("ArrowLeft");
      expect(Math.abs((await panelWidth()) - before), `${panel} ArrowLeft restores`).toBeLessThan(2);
      const box = await rect(handle);
      await page.mouse.move(box.x + box.width / 2, box.y + 120);
      await page.mouse.down(); await page.mouse.move(box.x + box.width / 2 + toward, box.y + 120, {steps: 4}); await page.mouse.up();
      expect(await panelWidth(), `${panel} drag toward centre widens`).toBeGreaterThan(before + 20);
      const moved = await rect(handle);
      await page.mouse.move(moved.x + moved.width / 2, moved.y + 120);
      await page.mouse.down(); await page.mouse.move(moved.x + moved.width / 2 + away, moved.y + 120, {steps: 4}); await page.mouse.up();
    }
    await surfaces.find(item => item.id === "settings-general")!.open(view as Page);
    const tabs = page.getByRole("dialog").last().getByRole("tab");
    await tabs.first().focus();
    await page.keyboard.press("ArrowRight");
    await expect(tabs.last()).toBeFocused();
    await page.keyboard.press("ArrowLeft");
    await expect(tabs.first()).toBeFocused();
  });
});

test.describe("RTL behavior", () => {
  test.use({viewport: {width: 1440, height: 900}});
  test.beforeEach(async ({request}) => { await request.post(`${mock}/test/reset`); await request.post(`${mock}/test/seed-demo`); });

  test("scroll anchor, Jump to latest and vertical-only scrolling survive RTL", async ({page, request}, info) => {
    test.skip(info.project.name !== "desktop", "one real-browser scroll route");
    const view = await openArabic(page);
    const scroller = page.locator("#message-scroller");
    await scroller.evaluate(element => { element.scrollTop = element.scrollHeight / 3; });
    await scroller.dispatchEvent("scroll");
    const anchor = page.locator("#message-scroller li[data-message-id]").filter({visible: true}).first();
    const id = await anchor.getAttribute("data-message-id");
    const before = await rect(anchor);
    await request.post(`${mock}/test/append-message`, {data: {id: "msg_ARABIC_RTL_arrival", accepted_sequence: 81, sender_member_id: "mem_codex", channel_id: "chn_global", recipient_member_ids: ["human_self"], content: {format: "text/markdown", text: "وصول جديد"}, priority: "normal", reply_to_message_id: null, created_at: "2026-12-03T01:00:00Z", read_state: []}});
    const jump = view.getByRole("button", {name: /^Jump to latest/});
    await expect(jump).toBeVisible();
    const kept = page.locator(`#message-scroller li[data-message-id="${id}"]`);
    expect(Math.abs((await rect(kept)).y - before.y), "history anchor").toBeLessThan(2);
    await jump.click();
    await expect(page.getByText("وصول جديد", {exact: true})).toBeInViewport();
    expect(await scroller.evaluate(element => ({left: element.scrollLeft, width: element.scrollWidth - element.clientWidth}))).toEqual({left: 0, width: 0});
    const current = (await page.locator("#messages-heading").textContent())!.trim();
    const order = (await page.locator(".channel-row .channel-button").allTextContents()).map(name => name.trim());
    const unread = (await page.locator(".channel-row:has(.channel-unread-action) .channel-button").allTextContents()).map(name => name.trim());
    const after = order.slice(order.indexOf(current) + 1).find(name => unread.includes(name));
    const expected = after ?? order.find(name => unread.includes(name));
    expect(expected, "fixture offers a next unread channel").toBeTruthy();
    await scroller.focus();
    await page.keyboard.press("N");
    await expect(page.locator("#messages-heading")).toHaveText(expected!);
  });

  test("message paragraphs, code and composer keep their own direction", async ({page}, info) => {
    test.skip(info.project.name !== "desktop", "content direction is viewport independent");
    await openArabic(page);
    // Rows leave and re-enter the virtual window, and a node outside it has no layout box and an empty computed
    // direction. So wait for a seeded English message (msg_NNN) to be attached and laid out (readiness is the only
    // thing retried), then read that same node's dir and computed direction in one synchronous step. The probes
    // live in their own attached container, not inside a message paragraph.
    const handle = await page.waitForFunction(() => {
      const laidOut = [...document.querySelectorAll<HTMLElement>('li[data-message-id^="msg_"] .message-content p')]
        .filter(item => item.isConnected && item.getClientRects().length && /^msg_\d{3}$/.test(item.closest("li")?.getAttribute("data-message-id") ?? ""));
      const message = laidOut.at(-1);
      if (!message) return null;
      const probes = document.createElement("div");
      document.body.append(probes);
      const arabic = document.createElement("p"); arabic.dir = "auto"; arabic.textContent = "مرحبا English";
      const english = document.createElement("p"); english.dir = "auto"; english.textContent = "English مرحبا";
      const code = document.createElement("code"); code.dir = "ltr"; code.textContent = "teamup status";
      probes.append(arabic, english, code);
      const found = {id: message.closest("li")!.getAttribute("data-message-id"), text: message.textContent, dir: message.getAttribute("dir"), message: getComputedStyle(message).direction,
        mixed: [getComputedStyle(arabic).direction, getComputedStyle(english).direction, getComputedStyle(code).direction]};
      probes.remove();
      return found;
    });
    const read = await handle.jsonValue();
    expect(read.text, `seeded English message ${read.id}`).toMatch(/^[\x20-\x7e]+$/);
    expect(read.dir).toBe("auto");
    expect(read.message, "English message in Arabic page").toBe("ltr");
    expect(read.mixed).toEqual(["rtl", "ltr", "ltr"]);
    const composer = page.locator("#composer-text");
    await composer.fill("مرحبا English");
    expect(await composer.evaluate(element => getComputedStyle(element).direction)).toBe("rtl");
    await composer.fill("English مرحبا");
    expect(await composer.evaluate(element => getComputedStyle(element).direction)).toBe("ltr");
  });

  test("English to Arabic to English to Arabic closes popovers and keeps scroll", async ({page}, info) => {
    test.skip(info.project.name !== "desktop", "one live direction-switch route");
    await openPaired(page);
    const scroller = page.locator("#message-scroller");
    await scroller.evaluate(element => { element.scrollTop = element.scrollHeight / 3; });
    await scroller.dispatchEvent("scroll");
    const before = await scroller.evaluate(element => element.scrollTop);
    await surfaces.find(item => item.id === "usage-popover")!.open(page);
    await expect(page.locator(".ui-popover:visible")).toBeVisible();
    const switchTo = async (language: "en" | "ar") => {
      const control = await page.context().newPage();
      await openPaired(control);
      await control.locator(".topbar-settings").click();
      await control.locator("#settings-language").selectOption(language);
      await control.close();
      await expect(page.locator("html")).toHaveAttribute("lang", language);
      await expect(page.locator("html")).toHaveAttribute("dir", language === "ar" ? "rtl" : "ltr");
      expect(Math.abs(await scroller.evaluate(element => element.scrollTop) - before), `scroll after ${language}`).toBeLessThanOrEqual(2);
    };
    await switchTo("ar");
    await expect(page.locator(".ui-popover:visible")).toHaveCount(0);
    await switchTo("en");
    await switchTo("ar");
  });
});
