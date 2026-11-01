import {settleSeen} from "./seen-helpers";
import {openPaired} from "./auth-helpers";
import {expect, test, type Page} from "@playwright/test";

const input = (page: Page) => page.getByRole("textbox", {name: "Message", exact: true});
const scroller = (page: Page) => page.locator("#message-scroller");
const height = (page: Page) => input(page).evaluate(element => element.getBoundingClientRect().height);
const atBottom = (page: Page) => scroller(page).evaluate(element => element.scrollHeight - element.scrollTop - element.clientHeight <= 48);
const paint = (page: Page) => page.evaluate(() => new Promise<void>(done => requestAnimationFrame(() => requestAnimationFrame(() => done()))));

test.beforeEach(async ({page, request}, testInfo) => {
  const isolateConversationResize = testInfo.title.includes("composer growth");
  await page.addInitScript((suppressConversationRepair) => {
    // Model the affected engine ordering inside the textarea height write:
    // layout moves the scroller before a later ResizeObserver repair. The
    // production bridge must restore the reader synchronously, so this stays
    // deterministic without a timer or a production-only test hook.
    if (suppressConversationRepair) {
      let owner: object | null = HTMLElement.prototype;
      while (owner && !Object.getOwnPropertyDescriptor(owner, "scrollHeight")) owner = Object.getPrototypeOf(owner);
      const nativeScrollHeight = Object.getOwnPropertyDescriptor(owner!, "scrollHeight")!;
      Object.defineProperty(HTMLElement.prototype, "scrollHeight", {
        configurable: true,
        enumerable: nativeScrollHeight.enumerable,
        get(this: HTMLElement) {
          const value = nativeScrollHeight.get!.call(this) as number;
          const messages = document.querySelector<HTMLElement>("#message-scroller");
          if (this.id === "composer-text" && this.style.height === "auto" && (this as HTMLTextAreaElement).value.includes("Growing draft line") && messages) {
            const bottom = messages.scrollHeight - messages.scrollTop - messages.clientHeight <= 48;
            messages.scrollTop = bottom ? 0 : messages.scrollTop + 71;
          }
          return value;
        }
      });
    }
    const events: unknown[] = [];
    (window as unknown as {sizingEvents: unknown[]}).sizingEvents = events;
    const record = (event: string) => {
      const element = document.querySelector<HTMLTextAreaElement>("#composer-text");
      if (!element) return;
      const box = element.getBoundingClientRect();
      events.push({event, at: performance.now(), viewport: [innerWidth, innerHeight],
        width: box.width, height: box.height, inlineHeight: element.style.height,
        scrollHeight: element.scrollHeight, clientHeight: element.clientHeight, length: element.value.length});
    };
    document.addEventListener("input", () => record("input"), true);
    document.addEventListener("pointerdown", () => record("pointerdown"), true);
    document.addEventListener("pointerup", () => record("pointerup"), true);
    window.addEventListener("resize", () => record("viewport"));
    const native = window.ResizeObserver;
    window.ResizeObserver = class extends native {
      private readonly observed: Set<Element>;
      constructor(callback: ResizeObserverCallback) {
        const observed = new Set<Element>();
        super((entries, observer) => {
          record("observer-before");
          const scroller = document.querySelector("#message-scroller");
          const conversationRepair = suppressConversationRepair && scroller && observed.has(scroller) && observed.size > 1;
          if (!conversationRepair) callback(entries, observer);
          record(conversationRepair ? "observer-suppressed" : "observer-after");
        });
        this.observed = observed;
      }
      override observe(target: Element, options?: ResizeObserverOptions) { this.observed.add(target); super.observe(target, options); }
      override unobserve(target: Element) { this.observed.delete(target); super.unobserve(target); }
      override disconnect() { this.observed.clear(); super.disconnect(); }
    };
  }, isolateConversationResize);
  await request.post(`http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}/test/reset`);
  await request.post(`http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}/test/seed-demo`);
  // 6924946: initial Seen and its message/inbox rereads must settle before scrolling.
  const pending = new Set<import("@playwright/test").Request>();
  let seenStarted = 0, seenFinished = 0, inboxAfterMessagesFinished = 0;
  const expectedMessageIDs = new Set<string>();
  const finishedMessageIDs = new Set<string>();
  const messageReads = new Map<import("@playwright/test").Request, string>();
  const inboxAfterMessages = new Set<import("@playwright/test").Request>();
  const messagesFinished = () => expectedMessageIDs.size > 0 && [...expectedMessageIDs].every(id => finishedMessageIDs.has(id));
  page.on("request", request => {
    const path = new URL(request.url()).pathname;
    if (path.endsWith("/inbox:seen")) {
      pending.add(request); seenStarted++; inboxAfterMessagesFinished = 0;
      for (const id of request.postDataJSON().ids as string[]) { expectedMessageIDs.add(id); finishedMessageIDs.delete(id); }
    } else if (request.method() === "GET" && /\/api\/v1\/messages\/[^/]+$/.test(path)) {
      pending.add(request);
      const id = decodeURIComponent(path.slice(path.lastIndexOf("/") + 1));
      if (expectedMessageIDs.has(id)) messageReads.set(request, id);
    } else if (request.method() === "GET" && /\/api\/v1\/members\/[^/]+\/inbox$/.test(path)) {
      pending.add(request);
      // The direct inbox read after Seen cannot stand in for the delayed message reads.
      if (seenFinished === seenStarted && messagesFinished()) inboxAfterMessages.add(request);
    }
  });
  page.on("requestfinished", request => {
    if (pending.delete(request) && new URL(request.url()).pathname.endsWith("/inbox:seen")) seenFinished++;
    const id = messageReads.get(request);
    if (id !== undefined) { finishedMessageIDs.add(id); messageReads.delete(request); }
    if (inboxAfterMessages.delete(request)) inboxAfterMessagesFinished++;
  });
  page.on("requestfailed", request => { pending.delete(request); messageReads.delete(request); inboxAfterMessages.delete(request); });
  await openPaired(page);
  await expect(input(page)).toBeVisible();
  await settleSeen(page);
  await expect.poll(async () => {
    await paint(page);
    return seenFinished > 0 && seenFinished === seenStarted && messagesFinished() && inboxAfterMessagesFinished > 0 && pending.size === 0;
  }, {message: "setup: every Seen message reread and the following inbox read finished"}).toBe(true);
});

test.afterEach(async ({page}, testInfo) => {
  await testInfo.attach("sizing-events", {body: JSON.stringify(await page.evaluate(() =>
    (window as unknown as {sizingEvents: unknown[]}).sizingEvents), null, 2), contentType: "application/json"});
  await page.screenshot({path: testInfo.outputPath("final-state.png"), animations: "disabled"});
});

test("viewport cap changes do not disable automatic sizing", async ({page}) => {
  const viewport = page.viewportSize()!;
  await input(page).fill(Array(80).fill("A draft line").join("\n"));
  await expect.poll(() => height(page)).toBeGreaterThan(viewport.height * .35);
  await page.setViewportSize({...viewport, height: 600});
  await paint(page);
  await page.setViewportSize(viewport);
  await paint(page);
  await input(page).fill("short draft");
  await expect.poll(() => height(page)).toBeLessThan(100);
});

test("width reflow resizes a draft without another keystroke", async ({page}) => {
  await page.setViewportSize({width: 1280, height: 900});
  await input(page).fill("A wrapping draft with enough words to occupy several lines when the conversation becomes narrower. ".repeat(3));
  await paint(page);
  const wide = await height(page);
  await page.setViewportSize({width: 390, height: 900});
  await expect.poll(() => height(page)).toBeGreaterThan(wide + 40);
  await page.setViewportSize({width: 1280, height: 900});
  await expect.poll(() => height(page)).toBeLessThanOrEqual(wide + 2);
});

test("composer growth keeps the latest message in view", async ({page}) => {
  await expect.poll(() => atBottom(page)).toBe(true);
  const latest = page.locator("#message-scroller li[data-message-id]").last();
  await input(page).fill(Array(12).fill("Growing draft line").join("\n"));
  await expect.poll(() => height(page)).toBeGreaterThan(180);
  await expect.poll(() => atBottom(page)).toBe(true);
  await expect(latest).toBeInViewport();
});

test("composer growth does not move a scrolled-up reader", async ({page}) => {
  const anchor = page.locator("#message-scroller li[data-message-id]").nth(20);
  await anchor.evaluate(element => element.scrollIntoView({block: "start"}));
  await scroller(page).dispatchEvent("scroll");
  const before = (await anchor.boundingBox())!.y - (await scroller(page).boundingBox())!.y;
  expect(await atBottom(page)).toBe(false);
  await input(page).fill(Array(12).fill("Growing draft line").join("\n"));
  await expect.poll(() => height(page)).toBeGreaterThan(180);
  await expect.poll(async () => Math.abs((await anchor.boundingBox())!.y - (await scroller(page).boundingBox())!.y - before)).toBeLessThan(2);
  expect(await atBottom(page)).toBe(false);
});

test("a stationary corner press with a CSS cap change is not manual resizing", async ({page}, testInfo) => {
  test.skip(testInfo.project.name !== "desktop", "confirmed desktop pointer interleaving");
  await input(page).fill(Array(80).fill("A draft line").join("\n"));
  const box = (await input(page).boundingBox())!;
  const inline = await input(page).evaluate(element => element.style.height);
  await page.mouse.move(box.x + box.width - 18, box.y + box.height - 18);
  await page.mouse.down();
  await page.setViewportSize({width: 1280, height: 600});
  await paint(page);
  expect(await height(page)).toBeLessThanOrEqual(242);
  expect(await input(page).evaluate(element => element.style.height)).toBe(inline);
  await page.mouse.up();
  await page.setViewportSize({width: 1280, height: 900});
  await paint(page);
  await input(page).fill("short");
  await expect.poll(() => height(page)).toBeLessThan(100);
});

for (const finish of ["release", "cancel"]) {
  test(`deferred width reflow completes on tracked gesture ${finish}`, async ({page}, testInfo) => {
    test.skip(testInfo.project.name !== "desktop", "confirmed desktop pointer interleaving");
    await input(page).fill("A wrapping draft with enough words to occupy several lines when the conversation becomes narrower. ".repeat(3));
    const box = (await input(page).boundingBox())!;
    const inline = await input(page).evaluate(element => element.style.height);
    await page.mouse.move(box.x + box.width - 18, box.y + box.height - 18);
    await page.mouse.down();
    await page.setViewportSize({width: 390, height: 900});
    await paint(page);
    expect(await input(page).evaluate(element => element.style.height)).toBe(inline);
    if (finish === "cancel") await input(page).dispatchEvent("pointercancel");
    else await page.mouse.up();
    await expect.poll(() => height(page)).toBeGreaterThan(box.height + 40);
    if (finish === "cancel") await page.mouse.up();
  });
}

test("remount sizes the retained draft immediately", async ({page}) => {
  await page.setViewportSize({width: 1280, height: 900});
  const draft = Array(12).fill("Retained draft line").join("\n");
  await input(page).fill(draft);
  const before = await height(page);
  await page.getByRole("button", {name: "For you", exact: true}).click();
  await expect(input(page)).toHaveCount(0);
  await page.locator(".channel-button").filter({hasText: "# global"}).click();
  await expect(input(page)).toHaveValue(draft);
  await expect.poll(() => height(page)).toBeGreaterThanOrEqual(before - 2);
});

test("manual target survives viewport, width and retained-draft remount until clear", async ({page}, testInfo) => {
  test.skip(testInfo.project.name !== "desktop", "native resize handle is unavailable on touch");
  await input(page).fill("Manual draft");
  const box = (await input(page).boundingBox())!;
  const initialInline = await input(page).evaluate(element => element.style.height);
  await page.mouse.move(box.x + box.width - 3, box.y + box.height - 3);
  await page.mouse.down();
  await page.mouse.move(box.x + box.width - 3, box.y + box.height + 100, {steps: 8});
  await page.mouse.up();
  await paint(page);
  const target = await height(page);
  expect(target).toBeGreaterThan(box.height + 40);
  expect(await input(page).evaluate(element => element.style.height)).not.toBe(initialInline);
  expect(Math.abs(await input(page).evaluate(element => parseFloat(element.style.height)) - target)).toBeLessThanOrEqual(2);
  for (const theme of ["light", "dark"]) {
    await page.evaluate(theme => { document.documentElement.dataset.theme = theme; }, theme);
    await page.screenshot({path: testInfo.outputPath(`manual-before-reflow-${theme}.png`)});
  }
  await page.setViewportSize({width: 1100, height: 300});
  await paint(page);
  expect(await height(page)).toBeLessThanOrEqual(122);
  await page.setViewportSize({width: 1280, height: 900});
  await paint(page);
  expect(Math.abs(await height(page) - target)).toBeLessThanOrEqual(2);
  await page.getByRole("button", {name: "For you", exact: true}).click();
  await page.locator(".channel-button").filter({hasText: "# global"}).click();
  await expect(input(page)).toHaveValue("Manual draft");
  expect(Math.abs(await height(page) - target)).toBeLessThanOrEqual(2);
  await input(page).pressSequentially(" more words");
  expect(Math.abs(await height(page) - target)).toBeLessThanOrEqual(2);
  for (const theme of ["light", "dark"]) {
    await page.evaluate(theme => { document.documentElement.dataset.theme = theme; }, theme);
    await page.screenshot({path: testInfo.outputPath(`manual-after-reflow-${theme}.png`)});
  }
  await input(page).fill("");
  await expect.poll(() => height(page)).toBeLessThan(100);
});

for (const theme of ["light", "dark"]) {
  test(`automatic sizing retains text, caret and cap in ${theme}`, async ({page}, testInfo) => {
    await page.evaluate(theme => { document.documentElement.dataset.theme = theme; }, theme);
    await page.screenshot({path: testInfo.outputPath(`empty-${theme}.png`)});
    await input(page).pressSequentially("beforeafter");
    await input(page).press("Home");
    await input(page).press("ArrowRight");
    await input(page).press("Shift+Enter");
    await expect(input(page)).toHaveValue("b\neforeafter");
    expect(await input(page).evaluate(element => (element as HTMLTextAreaElement).selectionStart)).toBe(2);
    await input(page).fill(Array(100).fill("Long draft line").join("\n"));
    await expect.poll(() => height(page)).toBeLessThanOrEqual(Math.round(page.viewportSize()!.height * .4) + 2);
    expect(await input(page).evaluate(element => element.scrollHeight > element.clientHeight)).toBe(true);
    await page.screenshot({path: testInfo.outputPath(`long-${theme}.png`)});
    await input(page).fill("short");
    await expect.poll(() => height(page)).toBeLessThan(100);
  });
}
