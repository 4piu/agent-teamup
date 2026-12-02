import {openPaired, expectPageConnected} from "./auth-helpers";
import {expect, test, type APIRequestContext, type Page} from "./csp-test";
import {expectWindowCount, conversationRows} from "./conversation-window";
import {actionControl} from "./message-actions";
import {openPhoneSearch, openSettings as openRoomSettings, toggleChoiceAtPaintedCenter} from "./phone-controls";
import {p5Receipt} from "./p5-receipt-fixture";

const mock = `http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}`;
const scroller = (page: Page) => page.locator("#message-scroller");
const paint = (page: Page) => page.evaluate(() => new Promise<void>(done => requestAnimationFrame(() => requestAnimationFrame(() => done()))));
const questionID = "at409_question_150";

function message(sequence: number, patch: Record<string, unknown> = {}) {
  return {
    id: `at409_message_${sequence}`, accepted_sequence: sequence, sender_member_id: "human_peer", channel_id: "chn_global",
    recipient_member_ids: ["human_self"], content: {format: "text/plain", text: `AT-409 history message ${sequence}`},
    priority: "normal", reply_to_message_id: null, created_at: new Date(Date.UTC(2026, 10, 30, 12, 0, sequence)).toISOString(),
    read_state: [p5Receipt("human_self", "2026-11-30T12:00:00Z")], attachments: [], ...patch
  };
}

async function open(page: Page, request: APIRequestContext, count = 450, question = false) {
  const history = Array.from({length: count}, (_, index) => message(index + 1));
  if (question) history[149] = message(150, {id: questionID, content: {format: "text/plain", text: "Choose and explain"}, question_batch: {
    answerer_member_id: "human_self", state: "open", sequence: count,
    questions: [
      {id: "choice", prompt: "Which mode?", multi_select: false, choices: [{id: "safe", label: "Safe", recommended: true}, {id: "fast", label: "Fast"}]},
      {id: "detail", prompt: "Why?", multi_select: false, choices: []}
    ], answers: null, closed_by_member_id: null, closed_at: null, reply_status: null, reply_message_id: null
  }});
  await openHistory(page, request, history);
}

async function openHistory(page: Page, request: APIRequestContext, history: ReturnType<typeof message>[]) {
  await request.post(`${mock}/test/reset`);
  await request.post(`${mock}/test/seed-demo`);
  const count = history.length;
  await request.post(`${mock}/test/mailbox`, {data: {history, inbox: {messages: [], has_more: false, next_after_sequence: count, unseen_total: 0, unseen_urgent: 0}}});
  const snapshot = await (await request.get(`${mock}/test/snapshot`)).json();
  await request.post(`${mock}/test/snapshot?notify=0`, {data: {...snapshot, through_sequence: count}});
  await openPaired(page);
  await expectPageConnected(page);
  await expectWindowCount(page, Math.min(100, count));
}

async function firstVisible(page: Page) {
  return scroller(page).evaluate(element => {
    const view = element.getBoundingClientRect();
    const row = [...element.querySelectorAll<HTMLElement>("li[data-message-id]")].find(item => {
      const box = item.getBoundingClientRect(); return box.bottom > view.top && box.top < view.bottom;
    });
    if (!row) throw new Error("no visible conversation row");
    const article = row.querySelector("article")!;
    return {id: row.dataset.messageId!, top: article.getBoundingClientRect().top - view.top};
  });
}

async function armFirstFrame(page: Page, id: string, windowCount?: number) {
  await page.evaluate(({id, windowCount}) => {
    const host = window as unknown as {__at409First?: Promise<number>; __at409Resolve?: (value: number) => void};
    host.__at409First = new Promise<number>(resolve => { host.__at409Resolve = resolve; });
    const list = document.querySelector("#message-scroller .message-list")!;
    const observer = new MutationObserver(() => {
      if (windowCount !== undefined && list.getAttribute("data-window-count") !== String(windowCount)) return;
      observer.disconnect();
      requestAnimationFrame(() => {
        const root = document.querySelector("#message-scroller")!, article = root.querySelector<HTMLElement>(`li[data-message-id="${CSS.escape(id)}"] article`);
        host.__at409Resolve?.(article ? article.getBoundingClientRect().top - root.getBoundingClientRect().top : Number.NaN);
      });
    });
    observer.observe(list, {subtree: true, childList: true, attributes: true, attributeFilter: ["style", "data-index", "data-window-count"]});
  }, {id, windowCount});
}

async function firstAndSettled(page: Page, before: {id: string; top: number}) {
  const first = await page.evaluate(() => (window as unknown as {__at409First: Promise<number>}).__at409First);
  await paint(page);
  const settled = await page.locator(`[data-message-id="${before.id}"] article`).evaluate((article, top) => article.getBoundingClientRect().top - document.querySelector("#message-scroller")!.getBoundingClientRect().top - top, before.top);
  expect(Math.abs(first - before.top), "first painted frame holds the reader's place").toBeLessThanOrEqual(1);
  expect(Math.abs(settled), "settled layout holds the reader's place").toBeLessThanOrEqual(1);
}

async function loadOlderWithoutScrolling(page: Page, expected: number) {
  const before = await firstVisible(page);
  await armFirstFrame(page, before.id);
  await page.getByRole("button", {name: "Load older messages", exact: true}).evaluate((button: HTMLButtonElement) => button.click());
  await expectWindowCount(page, expected);
  await firstAndSettled(page, before);
}

test.beforeEach(async ({request}) => { await request.post(`${mock}/test/reset`); });

test("AT418 manual Load older at the top holds the message being read", async ({page, request}) => {
  await open(page, request);
  await scroller(page).evaluate(element => { element.scrollTop = 0; });
  await paint(page);
  const before = await firstVisible(page);
  await page.getByRole("button", {name: "Load older messages", exact: true}).click();
  await expectWindowCount(page, 200);

  await expect.poll(async () => {
    const article = page.locator(`[data-message-id="${before.id}"] article`);
    if (!await article.count()) return Number.POSITIVE_INFINITY;
    return Math.abs(await article.evaluate(element =>
      element.getBoundingClientRect().top - document.querySelector("#message-scroller")!.getBoundingClientRect().top) - before.top);
  }).toBeLessThanOrEqual(4);
});

for (const input of ["click", "Enter", "wheel then click"] as const) {
  test(`AT438 manual Load older holds a variable-height article within 1 px by ${input}`, async ({page, request}) => {
    const paragraph = "The next history page includes short notes and longer replies. A reader should keep the message they were reading even as earlier rows are measured.";
    const history = Array.from({length: 450}, (_, index) => {
      const paragraphs = [1, 6, 2, 8, 3, 5][index % 6];
      return message(index + 1, {content: {format: "text/markdown", text: Array<string>(paragraphs).fill(paragraph).join("\n\n")}});
    });
    await openHistory(page, request, history);

    const root = scroller(page);
    const loadOlder = page.getByRole("button", {name: "Load older messages", exact: true});
    if (input === "wheel then click") {
      // Keep the wheel gesture a navigation to the manual control.
      await openRoomSettings(page);
      const auto = page.getByRole("checkbox", {name: "Load more messages on scroll", exact: true});
      await toggleChoiceAtPaintedCenter(page, auto);
      await expect(auto).not.toBeChecked();
      await page.getByRole("button", {name: "Close", exact: true}).click();
      await root.hover();
      expect(await root.evaluate(element => element.scrollTop)).toBeGreaterThan(0);
      await page.mouse.wheel(0, -await root.evaluate(element => element.scrollHeight));
    } else {
      await root.evaluate(element => { element.scrollTop = 0; });
    }
    await expect.poll(() => root.evaluate(async element => {
      const height = element.scrollHeight;
      if (element.scrollTop !== 0) return false;
      await new Promise<void>(done => requestAnimationFrame(() => requestAnimationFrame(() => done())));
      return element.scrollTop === 0 && element.scrollHeight === height;
    }), {message: "the original window is settled at the top before Load older"}).toBe(true);
    await expectWindowCount(page, 100);

    if (input === "Enter") {
      await root.focus();
      await page.keyboard.press("Tab");
      await expect(loadOlder).toBeFocused();
    }
    const before = await firstVisible(page);
    await armFirstFrame(page, before.id, 200);
    if (input === "Enter") {
      await page.keyboard.press("Enter");
    } else {
      await loadOlder.click();
    }
    await expectWindowCount(page, 200);
    await firstAndSettled(page, before);
  });
}

test("AT409 A-1/A-3 mounts only the view and holds two prepends plus a trimmed autoload prepend", async ({page, request}) => {
  await open(page, request);
  await scroller(page).evaluate(element => { element.scrollTop = element.scrollHeight / 2; }); await paint(page);
  await loadOlderWithoutScrolling(page, 200);
  await loadOlderWithoutScrolling(page, 300);

  // Arm history autoload just inside its top threshold. Starting at zero made
  // the following upward wheel a no-op, so the hook never observed a smaller
  // scrollTop and correctly did not request a page.
  await scroller(page).evaluate(element => {
    element.scrollTop = 48;
    element.dispatchEvent(new Event("scroll"));
  }); await paint(page);
  let release!: () => void, received!: () => void;
  const held = new Promise<void>(done => { release = done; });
  const requested = new Promise<void>(done => { received = done; });
  const olderPage = (url: URL) => url.pathname.endsWith("/api/v1/messages") && url.searchParams.has("at_or_before_sequence");
  await page.route(olderPage, async route => { received(); await held; await route.continue(); });
  const autoload = page.waitForResponse(response => {
    const url = new URL(response.url());
    return olderPage(url);
  });
  try {
    await scroller(page).hover(); await page.mouse.wheel(0, -120);
    await requested;
    await expect.poll(() => scroller(page).evaluate(element => element.scrollTop)).toBe(0);
    await paint(page);
    const before = await firstVisible(page); await armFirstFrame(page, before.id);
    release();
    await autoload;
    await expectWindowCount(page, 300);
    await firstAndSettled(page, before);
  } finally {
    release();
    await page.unroute(olderPage);
  }

  const geometry = await scroller(page).evaluate(element => {
    const view = element.getBoundingClientRect();
    const mounted = [...element.querySelectorAll<HTMLElement>("li[data-message-id]")];
    const visible = mounted.filter(row => { const box = row.getBoundingClientRect(); return box.bottom > view.top && box.top < view.bottom; });
    return {mounted: mounted.length, visible: visible.length, scrollHeight: element.scrollHeight, clientHeight: element.clientHeight};
  });
  expect(geometry.mounted).toBeLessThanOrEqual(geometry.visible + 10);
  expect(geometry.scrollHeight).toBeGreaterThan(geometry.clientHeight);
});

test("AT409 A-4 an image growth above the view and a width change hold the first visible row within 1 px", async ({page, request}) => {
  await open(page, request, 300);
  await loadOlderWithoutScrolling(page, 200);
  await scroller(page).evaluate(element => { element.scrollTop = element.scrollHeight / 2; }); await paint(page);
  const before = await firstVisible(page);
  const firstFrame = await page.evaluate(async id => {
    const root = document.querySelector("#message-scroller")!, anchor = root.querySelector<HTMLElement>(`li[data-message-id="${CSS.escape(id)}"] article`)!;
    const view = root.getBoundingClientRect();
    const above = [...root.querySelectorAll<HTMLElement>("li[data-message-id]")].reverse().find(row => row.getBoundingClientRect().bottom <= view.top)!;
    const image = document.createElement("img"); image.alt = "delayed AT409 image"; image.style.display = "block";
    above.querySelector(".message-content")!.append(image);
    const measured = new Promise<number>((resolve, reject) => {
      image.addEventListener("load", () => requestAnimationFrame(() => resolve(anchor.getBoundingClientRect().top - root.getBoundingClientRect().top)), {once: true});
      image.addEventListener("error", () => reject(new Error("fixture image did not decode")), {once: true});
    });
    image.src = "data:image/svg+xml,%3Csvg xmlns='http://www.w3.org/2000/svg' width='8' height='180'%3E%3Crect width='8' height='180' fill='blue'/%3E%3C/svg%3E";
    return measured;
  }, before.id);
  expect(Math.abs(firstFrame - before.top)).toBeLessThanOrEqual(1);
  await paint(page); expect(Math.abs((await firstVisible(page)).top - before.top)).toBeLessThanOrEqual(1);

  const widthBefore = await firstVisible(page);
  await page.evaluate(id => {
    const host = window as unknown as {__at409Resize?: Promise<number>};
    const root = document.querySelector("#message-scroller")!, anchor = root.querySelector<HTMLElement>(`li[data-message-id="${CSS.escape(id)}"] article`)!;
    host.__at409Resize = new Promise(resolve => new ResizeObserver((_entries, observer) => {
      if (innerWidth !== 900) return;
      observer.disconnect(); requestAnimationFrame(() => resolve(anchor.getBoundingClientRect().top - root.getBoundingClientRect().top));
    }).observe(root));
  }, widthBefore.id);
  await page.setViewportSize({width: 900, height: 900});
  const widthFirst = await page.evaluate(() => (window as unknown as {__at409Resize: Promise<number>}).__at409Resize);
  expect(Math.abs(widthFirst - widthBefore.top)).toBeLessThanOrEqual(1);
  await paint(page); expect(Math.abs((await firstVisible(page)).top - widthBefore.top)).toBeLessThanOrEqual(1);
});

test("AT409 A-8 a focused message menu row unmounts to the scroller", async ({page, request}, info) => {
  test.skip(info.project.name !== "phone", "the row action menu is the touch presentation");
  // Keep the touch input model while using the menu presentation rather than the sub-640 bottom sheet.
  await page.setViewportSize({width: 850, height: 900});
  await open(page, request, 300);
  await loadOlderWithoutScrolling(page, 200);
  const target = conversationRows(page).filter({visible: true}).last();
  const id = await target.getAttribute("data-message-id");
  const trigger = await actionControl(page, target, "Reply"); await trigger.click();
  const item = page.locator('[role="menu"][data-open] [role="menuitem"]').first(); await item.focus(); await expect(item).toBeFocused();
  await scroller(page).evaluate(element => { element.scrollTop = 0; }); await paint(page);
  await expect(page.locator(`[data-message-id="${id}"]`)).toHaveCount(0);
  await expect(page.locator('[role="menu"][data-open]')).toHaveCount(0);
  await expect(scroller(page)).toBeFocused();
});

test("AT409 A-9 a half-answered question survives an unmount and return", async ({page, request}) => {
  await open(page, request, 300, true);
  await loadOlderWithoutScrolling(page, 200);
  const revealQuestion = async () => {
    await openPhoneSearch(page);
    const search = page.getByRole("combobox", {name: "Search messages", exact: true});
    await search.fill("Choose and explain");
    const result = page.getByRole("dialog", {name: "Search messages", exact: true}).locator(".search-result").filter({hasText: "Choose and explain"}).first();
    await expect(result).toBeVisible(); await result.locator(".ui-list-primary").click();
    await expect(page.locator(`[data-message-id="${questionID}"]`)).toHaveCount(1);
  };
  await revealQuestion();
  const row = page.locator(`[data-message-id="${questionID}"]`); await expect(row).toHaveCount(1);
  const form = row.getByRole("region", {name: "Questions for you"});
  await form.getByRole("radio", {name: /Safe/}).check();
  await form.getByRole("textbox", {name: "Answer to question 2"}).fill("Keep this explanation");
  await scroller(page).evaluate(element => { element.scrollTop = element.scrollHeight; }); await paint(page); await expect(row).toHaveCount(0);
  await revealQuestion();
  await expect(form.getByRole("radio", {name: /Safe/})).toBeChecked();
  await expect(form.getByRole("textbox", {name: "Answer to question 2"})).toHaveValue("Keep this explanation");
});

test("AT409 A-10 Ctrl+F or Command+F opens Teamup search except inside a modal", async ({page, request, browserName}) => {
  await open(page, request, 100);
  const chord = browserName === "webkit" ? "Meta+f" : "Control+f";
  const search = page.getByRole("combobox", {name: "Search messages"});
  await scroller(page).focus(); await page.keyboard.press(chord); await expect(search).toBeFocused();
  await page.keyboard.press("Escape");
  const composer = page.getByRole("textbox", {name: "Message", exact: true}); await composer.focus(); await page.keyboard.press(chord); await expect(search).toBeFocused();
  await page.keyboard.press("Escape");
  await openRoomSettings(page);
  const modal = page.getByRole("dialog", {name: "Settings", exact: true});
  const focused = modal.getByRole("button", {name: "Close", exact: true}); await focused.focus(); await page.keyboard.press(chord);
  await expect(modal).toBeVisible(); await expect(focused).toBeFocused();
  await expect(page.getByRole("dialog", {name: "Search messages", exact: true})).toHaveCount(0);
});
