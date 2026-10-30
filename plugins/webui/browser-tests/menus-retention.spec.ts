import {expect, test} from "@playwright/test";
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
  await openPaired(page);
  await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
  const cdp = await page.context().newCDPSession(page);
  const counters = async () => { await cdp.send("HeapProfiler.collectGarbage"); await cdp.send("HeapProfiler.collectGarbage"); return cdp.send("Memory.getDOMCounters"); };
  const person = page.locator("#roster-panel .person").filter({hasText: "Claude 98d7fe32"});
  const cases = [
    {open: () => person.getByRole("button", {name: "Actions for Claude 98d7fe32"}).click(), role: "menu"},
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
  await block();
  const after = await counters();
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
  await person.getByRole("button", {name: "Actions for Claude 98d7fe32"}).click();
  await expect(page.getByRole("menu")).toBeVisible();
  await page.keyboard.press("Escape");
  await expect(page.getByRole("menu")).toHaveCount(0);
  if (phone) { await page.getByRole("button", {name: "Close", exact: true}).click(); await page.getByRole("button", {name: "Channels", exact: true}).click(); }
  const channel = page.locator("#channel-panel li").filter({hasText: "# webui"});
  await channel.hover();
  await openChannelDetails(page, channel, "# webui");
  const details = page.getByRole("dialog", {name: "# webui", exact: true});
  await expect(details.getByRole("group", {name: "Position in sidebar"})).toBeVisible();
  await page.keyboard.press("Escape");
  await expect(details).toHaveCount(0);
  if (phone) await page.getByRole("button", {name: "Channels", exact: true}).click();
  await page.getByRole("button", {name: "Your status", exact: true}).click();
  await expect(page.getByRole("dialog", {name: "Choose your status"})).toBeVisible();
  expect(await page.evaluate(() => (window as unknown as {__csp: string[]}).__csp)).toEqual([]);
});
