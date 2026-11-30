import {expect, test} from "./csp-test";
import {openPaired} from "./auth-helpers";
import {openChannelDetails} from "./message-actions";

// AT-65 (C3): the real menus and popover, in the room, keep nothing after 50 open and close cycles (the S1 oracle).
const mock = `http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}`;

test.beforeEach(async ({request}) => {
  await request.post(`${mock}/test/reset`);
  await request.post(`${mock}/test/seed-demo`);
});
test.afterAll(async ({request}) => { await request.post(`${mock}/test/reset`); });

test("the member menu and status popover retain no nodes or listeners after 50 cycles", async ({page, browserName}, info) => {
  test.skip(browserName !== "chromium" || info.project.name !== "desktop", "Chromium exposes the DOM/listener retention counters");
  // Repeated open and close cycles plus forced collections; the default 30 s
  // cut the run short before it compared the counters.
  test.setTimeout(300_000);
  await page.addInitScript(() => {
    const records: any[] = []; (window as any).__listenerRecords = records;
    const ids = new WeakMap<object, number>(); let next = 0;
    const id = (value: object) => { let n = ids.get(value); if (!n) { n = ++next; ids.set(value, n); } return n; };
    const native = EventTarget.prototype.addEventListener;
    EventTarget.prototype.addEventListener = function(this: EventTarget, type: string, callback: any, options?: any) {
      const result = native.call(this, type, callback, options);
      if (callback && (typeof callback === "function" || typeof callback === "object")) records.push({target: new WeakRef(this), callback: new WeakRef(callback), type, capture: typeof options === "boolean" ? options : !!options?.capture, targetID: id(this), callbackID: id(callback), stack: new Error().stack});
      return result;
    } as any;
  });
  await openPaired(page);
  await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
  const cdp = await page.context().newCDPSession(page);
  const snapshots: unknown[] = [];
  const snapshot = async (label: string) => {
    const value = await cdp.send("Runtime.evaluate", {includeCommandLineAPI: true, returnByValue: true, expression: `(() => {
      const output = new Map(), targets = new Map();
      for (const record of window.__listenerRecords) {
        const target = record.target.deref(), callback = record.callback.deref(); if (!target || !callback) continue;
        let events = targets.get(target); if (!events) {events = getEventListeners(target); targets.set(target, events);}
        if (!(events[record.type] || []).some(event => event.listener === callback && event.useCapture === record.capture)) continue;
        const key = record.targetID + "|" + record.type + "|" + record.callbackID + "|" + record.capture;
        output.set(key, {key, type: record.type, capture: record.capture, target: target instanceof Element ? target.outerHTML.slice(0,300) : target.constructor.name + (target.media ? ":" + target.media : ""), connected: target instanceof Node ? target.isConnected : null, stack: record.stack});
      }
      return [...output.values()];
    })()`});
    if (value.exceptionDetails) throw new Error(JSON.stringify(value.exceptionDetails));
    snapshots.push({label, listeners: value.result.value});
  };
  const counters = async () => {
    // AT-276: removed listeners remain in native counters until collection
    // settles. Ian's loaded discriminator establishes this precondition.
    for (let pass = 0; pass < 6; pass++) {
      await cdp.send("HeapProfiler.collectGarbage");
      await page.waitForTimeout(150);
    }
    return cdp.send("Memory.getDOMCounters");
  };
  const person = page.locator("#roster-panel .person").filter({hasText: "Claude 98d7fe32"});
  const cases = [
    {open: async () => { await person.hover(); await person.getByRole("button", {name: "Actions for Claude 98d7fe32"}).click(); }, role: "menu"},
    {open: () => page.getByRole("button", {name: "Your status", exact: true}).click(), role: "dialog"}
  ] as const;
  const cycle = async (item: typeof cases[number]) => {
    await item.open();
    const surface = item.role === "menu" ? page.getByRole("menu") : page.getByRole("dialog", {name: "Choose your status"});
    await expect(surface).toBeVisible();
    await page.keyboard.press("Escape");
    await expect(surface).toHaveCount(0);
  };
  const settle = async () => {
    // Pointer and focus away from the triggers, so no tooltip or focus ring is mid-change when the counters are read.
    await page.mouse.move(1, 1);
    await page.evaluate(() => (document.activeElement as HTMLElement | null)?.blur());
    await page.waitForTimeout(400);
  };
  const block = async () => { for (const item of cases) for (let i = 0; i < 50; i++) await cycle(item); await settle(); };
  // Two warm-up blocks: the first use of each surface allocates its one-time state (measured: flat from the third block on).
  await block(); await block();
  const before = await counters();
  await snapshot("before");
  await block();
  const after = await counters();
  if (after.nodes > before.nodes || after.jsEventListeners > before.jsEventListeners) {
    // Keep the original counters/oracle. Inventory only explains a failure;
    // weak references do not keep either targets or callbacks alive.
    try {
      await snapshot("after");
      const [baseline, final] = snapshots as {listeners: {key: string}[]}[];
      const keys = new Set(baseline.listeners.map(listener => listener.key));
      const finalKeys = new Set(final.listeners.map(listener => listener.key));
      await info.attach("retained-listener-inventory", {
        contentType: "application/json",
        body: JSON.stringify({before, after,
          coverage: "Native-live registrations observed by the page's addEventListener hook; browser-internal/other-world listeners may not have a page registration stack.",
          inventoryBefore: baseline.listeners.length, inventoryAfter: final.listeners.length,
          added: final.listeners.filter(listener => !keys.has(listener.key)),
          removed: baseline.listeners.filter(listener => !finalKeys.has(listener.key))}, null, 2)
      });
    } catch (error) {
      await info.attach("retained-listener-inventory-error", {contentType: "text/plain", body: String(error)});
    }
  }
  expect({retainedNodes: Math.max(0, after.nodes - before.nodes), retainedListeners: Math.max(0, after.jsEventListeners - before.jsEventListeners)}).toEqual({retainedNodes: 0, retainedListeners: 0});
});

test("opening the member menu, channel details and status popover raises no CSP violation", async ({page}) => {
  await page.addInitScript(() => {
    (window as unknown as {__csp: string[]}).__csp = [];
    document.addEventListener("securitypolicyviolation", (event) => (window as unknown as {__csp: string[]}).__csp.push(`${event.violatedDirective} ${event.blockedURI}`));
  });
  await openPaired(page);
  await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
  // On a phone the lists are drawers; open each before using its menu.
  const phone = page.viewportSize()!.width < 600;
  if (phone) await page.getByRole("button", {name: "Members", exact: true}).click();
  const person = page.locator("#roster-panel .person").filter({hasText: "Claude 98d7fe32"});
  await person.hover();
  await person.getByRole("button", {name: "Actions for Claude 98d7fe32"}).click();
  await expect(page.getByRole("menu")).toBeVisible();
  await page.keyboard.press("Escape");
  await expect(page.getByRole("menu")).toHaveCount(0);
  if (phone) { await page.getByRole("button", {name: "Close", exact: true}).click(); await page.getByRole("button", {name: "Channels", exact: true}).click(); }
  const channel = page.locator("#channel-panel li").filter({hasText: "# webui"});
  await channel.hover();
  await openChannelDetails(page, channel, "# webui");
  const details = page.getByRole("dialog", {name: "# webui", exact: true});
  await expect(details).toBeVisible();
  await page.keyboard.press("Escape");
  await expect(details).toHaveCount(0);
  if (phone) await page.getByRole("button", {name: "Channels", exact: true}).click();
  await page.getByRole("button", {name: "Your status", exact: true}).click();
  await expect(page.getByRole("dialog", {name: "Choose your status"})).toBeVisible();
  expect(await page.evaluate(() => (window as unknown as {__csp: string[]}).__csp)).toEqual([]);
});
