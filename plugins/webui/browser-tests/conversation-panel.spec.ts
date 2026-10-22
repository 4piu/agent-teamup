import {expect, test, type Page} from "@playwright/test";
import {openPaired} from "./auth-helpers";
import {openMemberCard, personRow} from "./member-card-helpers";

const mock = `http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}`;
const claude = "claude-live 6b4ffc41";
const worker = "opencode-worker a1b2c3";

test.beforeEach(async ({request}) => { await request.post(`${mock}/test/reset`); await request.post(`${mock}/test/seed-demo`); });

async function openWithProcessesExpanded(page: Page) {
  await openPaired(page);
  await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
  if (page.viewportSize()!.width < 600) await page.getByRole("button", {name: "Members", exact: true}).click();
  const card = await openMemberCard(page, personRow(page, claude));
  await card.getByRole("button", {name: "Conversation", exact: true}).click();
  const panel = page.getByRole("dialog", {name: `Conversation with ${claude}`});
  await expect(panel).toBeVisible();
  await panel.getByRole("button", {name: /processes still running/}).click();
  await expect(panel.getByRole("region", {name: "Processes"}).getByText(/--testNamePattern=case-9/)).toBeVisible();
  return panel;
}

// The dialog itself never scrolls. With the worst combination on screen (long working-now text, ten expanded processes, a
// populated queued strip and the composer at its tallest) the composer stays in view, the transcript overflows, and each
// bounded region that overflows scrolls on its own.
test("the panel never scrolls as a whole, in the worst combination", async ({page, request}) => {
  await request.post(`${mock}/test/process-page`, {data: {mode: "many"}});
  await request.post(`${mock}/test/managed-conversation`, {data: {action: "running-long"}});
  // The contract's desktop size is 1440×900; the phone project keeps its own 390×844.
  if (page.viewportSize()!.width >= 600) await page.setViewportSize({width: 1440, height: 900});
  const panel = await openWithProcessesExpanded(page);
  const message = panel.getByRole("textbox", {name: `Direct message to ${claude}`});
  const send = panel.locator("form.conversation-composer button[type=submit]");
  for (let index = 1; index <= 6; index++) {
    await message.fill(`Queued message ${index}: please look at this after the current turn, and keep it short`);
    await send.click();
    await expect(panel.getByText(`Queued message ${index}:`, {exact: false}).first()).toBeVisible();
  }
  await message.fill(Array.from({length: 200}, (_, index) => `line ${index} of a long draft`).join("\n"));
  // The tallest permitted composer: the textarea at its computed maximum, 40dvh (360 px at a 900 px height).
  await message.evaluate((element) => { element.style.height = "9999px"; });
  const viewportHeight = page.viewportSize()!.height;
  const textareaHeight = await message.evaluate((element) => element.getBoundingClientRect().height);
  expect(textareaHeight).toBeCloseTo(viewportHeight * 0.4, 0);
  if (viewportHeight === 900) expect(Math.round(textareaHeight)).toBe(360);
  const measures = await panel.evaluate((dialog) => {
    const box = dialog.getBoundingClientRect();
    const region = (selector: string) => {
      const element = dialog.querySelector(selector) as HTMLElement | null;
      if (!element) return undefined;
      const before = element.scrollTop;
      element.scrollTop = element.scrollHeight;
      const scrolled = element.scrollTop > before;
      return {overflows: element.scrollHeight > element.clientHeight, scrolled, overflowY: getComputedStyle(element).overflowY};
    };
    const composer = (dialog.querySelector("form.conversation-composer") as HTMLElement).getBoundingClientRect();
    return {scrollHeight: dialog.scrollHeight, clientHeight: dialog.clientHeight, top: box.top, bottom: box.bottom, viewport: innerHeight,
      composerTop: composer.top, composerBottom: composer.bottom, now: region(".transcript-now"), processes: region(".process-list"), queued: region(".queued-strip"), transcript: region(".transcript-scroll")};
  });
  expect(measures.scrollHeight).toBe(measures.clientHeight);
  expect(measures.bottom).toBeLessThanOrEqual(measures.viewport + 1);
  expect(measures.composerTop).toBeGreaterThanOrEqual(measures.top);
  expect(measures.composerBottom).toBeLessThanOrEqual(measures.bottom + 1);
  expect(measures.transcript?.overflows).toBe(true);
  for (const region of [measures.now, measures.processes, measures.queued]) {
    expect(region).toBeDefined();
    if (region!.overflows) { expect(region!.overflowY).toMatch(/auto|scroll/); expect(region!.scrolled).toBe(true); }
  }
});

// The mock refuses what the real proxy refuses, so a call the proxy would turn away fails here too; /test hooks are exempt.
test("the mock refuses a route the real proxy does not allow, and serves room actions", async ({page}) => {
  await openPaired(page);
  await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
  // Called from the page, like the app's own requests, so the paired cookie applies.
  const base = (await (await page.request.get(`${mock}/test/auth`)).json()).path as string;
  const call = (method: string, path: string) => page.evaluate(async ([m, p]) => {
    const reply = await fetch(p, {method: m, headers: {"content-type": "application/json"}, body: m === "GET" ? undefined : "{}"});
    return {status: reply.status, text: await reply.text()};
  }, [method, `${base}${path}`]);
  const refused = await call("GET", "api/v1/deliveries");
  expect(refused.status).toBe(404);
  expect(refused.text).toBe("route is not available to the browser\n");
  expect((await call("GET", "api/v1/session:use")).status).toBe(404); // listed for POST only
  expect((await call("GET", "api/v1/members/mem_1/room-actions/extra")).status).toBe(404);
  expect((await call("GET", "api/v1/members/mem_1/room-actions?from_us=1&to_us=2")).status).toBe(200);
});

// An ended turn whose room actions were read shows their counts, never an unknown.
test("an ended turn shows the room actions it read", async ({page}) => {
  await openPaired(page);
  await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
  if (page.viewportSize()!.width < 600) await page.getByRole("button", {name: "Members", exact: true}).click();
  const card = await openMemberCard(page, personRow(page, worker));
  await card.getByRole("button", {name: "Conversation", exact: true}).click();
  const log = page.getByRole("dialog", {name: `Conversation with ${worker}`}).getByRole("log", {name: `Conversation with ${worker}`});
  await expect(log.getByText("Ended · sent 2, acknowledged 1", {exact: true}).first()).toBeVisible();
  await expect(log.getByText(/unknown/)).toHaveCount(0);
});

// The transcript's visually hidden speaker labels are positioned against the transcript scroller, so they cannot escape it.
// With a real-sized history, the dialog does not scroll, and bringing the last hidden label into view moves only the
// transcript.
test("a hidden speaker label brought into view scrolls only the transcript", async ({page, request}) => {
  await request.post(`${mock}/test/managed-conversation`, {data: {action: "long", count: 70, shaped: true}});
  const wide = page.viewportSize()!.width >= 600;
  if (wide) await page.setViewportSize({width: 1440, height: 900});
  await openPaired(page);
  await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
  if (page.viewportSize()!.width < 600) await page.getByRole("button", {name: "Members", exact: true}).click();
  const card = await openMemberCard(page, personRow(page, worker));
  await card.getByRole("button", {name: "Conversation", exact: true}).click();
  const panel = page.getByRole("dialog", {name: `Conversation with ${worker}`});
  const log = panel.getByRole("log", {name: `Conversation with ${worker}`});
  await expect(log.getByText("Question 70", {exact: false}).first()).toBeVisible();
  const more = panel.getByRole("button", {name: /Load earlier/});
  for (let pages = 0; pages < 4 && await more.count() > 0; pages++) {
    await more.click();
    // The button either goes (the last page arrived) or comes back enabled.
    await expect(async () => { if (await more.count() > 0) await expect(more).toBeEnabled(); }).toPass();
  }
  const labels = log.locator(".visually-hidden");
  expect(await labels.count()).toBeGreaterThanOrEqual(120); // 70 turns, a question and an answer each
  const before = await panel.evaluate((dialog) => ({scrollHeight: dialog.scrollHeight, clientHeight: dialog.clientHeight}));
  expect(before.scrollHeight).toBe(before.clientHeight);
  const after = await panel.evaluate((dialog) => {
    const scroller = dialog.querySelector(".transcript-scroll") as HTMLElement;
    scroller.scrollTop = 0;
    const labels = dialog.querySelectorAll(".transcript .visually-hidden");
    labels[labels.length - 1].scrollIntoView({block: "center"});
    return {dialogTop: dialog.scrollTop, dialogHeight: dialog.scrollHeight, clientHeight: dialog.clientHeight, scrollerTop: scroller.scrollTop, pageTop: document.scrollingElement?.scrollTop ?? 0};
  });
  expect(after.dialogTop).toBe(0);
  expect(after.dialogHeight).toBe(after.clientHeight);
  expect(after.pageTop).toBe(0);
  expect(after.scrollerTop).toBeGreaterThan(0);
});
