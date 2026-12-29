import {expectComposerText} from "./composer-editor-helpers";
import {openPaired, expectPageConnected} from "./auth-helpers";
import AxeBuilder from "./axe";
import {expectLayoutBounds} from "./bounds";
import {expect, test, type APIRequestContext, type Page, type Route} from "./csp-test";
import {batchMessageIDs, batchReadsMessage} from "./message-batch-route";
import {message, openHistory} from "./conversation-history-fixture";
import {messageAction} from "./message-actions";
import {openPhoneSearch} from "./phone-controls";

// Q&A in the browser , against the mock room.
// Decision: drive the real inline form and the Questions view and count what
// reached the mock's ledger. Serves: proof that nothing submits by accident,
// that a draft is shared and survives navigation, that a lost response is
// retried only as itself, and that the server's terminal answer wins.
// Evidence: unit tests cover the state and the stores; only a browser shows
// the focus, the keyboard and the two views over one draft. Alternative:
// unit tests only. Cost: a mock with Q&A routes, no real-core claim (the real
// core has its own opt-in spec).
const mock = `http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}`;
const questions = [
  {id: "q1", prompt: "Which default?", multi_select: false, choices: [{id: "a", label: "last_state", recommended: true}, {id: "b", label: "off", recommended: false}]},
  {id: "q2", prompt: "Which platforms?", multi_select: true, choices: [{id: "x", label: "Linux", recommended: false}, {id: "y", label: "Linux", recommended: false}, {id: "z", label: "macOS", recommended: false}]},
  {id: "q3", prompt: "Anything else?", multi_select: false, choices: []}
];
const openBatch = (patch: Record<string, unknown> = {}) => ({answerer_member_id: "human_self", state: "open", questions, answers: null, closed_by_member_id: null, closed_at: null,
  reply_status: null, reply_message_id: null, ...patch});
const asked = (id: string, patch: Record<string, unknown> = {}, batch: Record<string, unknown> = {}) => ({id, sender_member_id: "human_peer", channel_id: "chn_global", recipient_member_ids: ["human_self"],
  content: {format: "text/plain", text: "Please decide"}, question_batch: openBatch(batch), ...patch});

const seed = (request: APIRequestContext, messages: unknown[]) => request.post(`${mock}/test/qa-seed`, {data: messages});
const script = (request: APIRequestContext, steps: unknown[]) => request.post(`${mock}/test/qa-script`, {data: steps});
type Entry = {operation: string; message_id?: string; key?: string; body?: string; outcome?: string; reply_created?: boolean; state?: string; after?: number; returned?: number};
const ledger = async (request: APIRequestContext) => (await (await request.get(`${mock}/test/qa-ledger`)).json()) as {ledger: Entry[]; replies: number};
const posts = async (request: APIRequestContext, operation: "submit" | "withdraw" | "dismiss") => (await ledger(request)).ledger.filter((entry) => entry.operation === operation);
const stored = (page: Page) => page.evaluate(() => Object.keys(localStorage).filter((key) => key.startsWith("qa-")));

async function load(page: Page) {
  await openPaired(page);
  await expectPageConnected(page);
}
async function openQuestions(page: Page) {
  if (page.viewportSize()!.width < 600) await page.getByRole("button", {name: "Channels", exact: true}).click();
  await page.getByRole("button", {name: /^Questions/}).click();
  await expect(page.locator("#messages-heading")).toHaveText("Questions");
}
async function questionsEntry(page: Page, keyboard = false) {
  if (page.viewportSize()!.width < 600) {
    const channels = page.getByRole("button", {name: "Channels", exact: true});
    if (keyboard) { await channels.focus(); await channels.press("Enter"); }
    else await channels.click();
  }
  return page.getByRole("button", {name: /^Questions/}).filter({visible: true}).first();
}
const inline = (page: Page) => page.getByRole("region", {name: "Questions for you"});

test.beforeEach(async ({request}) => {
  await request.post(`${mock}/test/reset`);
  await script(request, []);
});
test.afterAll(async ({request}) => { await script(request, []); await request.post(`${mock}/test/reset`); });

test("opening Questions puts visible focus on the phone switch and names it", async ({page, request}, info) => {
  await seed(request, [asked("msg_questions")]);
  await load(page);
  const phone = info.project.name === "phone";

  const entry = await questionsEntry(page);
  await entry.click();
  await expect(page.locator("#messages-heading")).toHaveText("Questions");
  const group = page.getByRole("group", {name: phone ? "Questions" : "Show", exact: true});
  await expect(group).toBeVisible();
  if (!phone) {
    await expect(page.locator("#messages-heading")).toBeFocused();
    return;
  }

  const selected = group.getByRole("button", {pressed: true});
  await expect(selected).toContainText("Needs your answer");
  await expect(selected).toBeVisible();
  await expect(selected).toBeFocused();
  const box = await selected.boundingBox();
  expect(box).not.toBeNull();
  expect(box!.x).toBeGreaterThanOrEqual(0);
  expect(box!.y).toBeGreaterThanOrEqual(0);
  expect(box!.x + box!.width).toBeLessThanOrEqual(390);
  expect(box!.y + box!.height).toBeLessThanOrEqual(844);

  // The defect affected a hardware-keyboard user. Re-open from a fresh view
  // with Enter so the focused half must also carry the visible keyboard ring.
  await page.reload();
  await expectPageConnected(page);
  const keyboardEntry = await questionsEntry(page, true);
  await keyboardEntry.focus();
  await keyboardEntry.press("Enter");
  const keyboardGroup = page.getByRole("group", {name: "Questions", exact: true});
  const keyboardSelected = keyboardGroup.getByRole("button", {pressed: true});
  await expect(keyboardSelected).toBeFocused();
  const focus = await keyboardSelected.evaluate((node) => {
    const style = getComputedStyle(node);
    return {input: document.documentElement.dataset.input, focusVisible: node.matches(":focus-visible"),
      outlineStyle: style.outlineStyle, outlineWidth: parseFloat(style.outlineWidth)};
  });
  expect(focus.input).toBe("keyboard");
  expect(focus.focusVisible).toBe(true);
  expect(focus.outlineStyle).not.toBe("none");
  expect(focus.outlineWidth).toBeGreaterThan(0);
});

test("the answerer's inline form starts empty, and neither selecting, typing nor Enter submits", async ({page, request}) => {
  await seed(request, [asked("msg_q1")]);
  await load(page);
  const form = inline(page);
  await expect(form).toBeVisible();
  await expect(form.getByRole("radio")).toHaveCount(2);
  await expect(form.getByRole("checkbox")).toHaveCount(3);
  await expect(form.getByText("Recommended", {exact: true})).toBeVisible();
  for (const radio of await form.getByRole("radio").all()) await expect(radio).not.toBeChecked();
  for (const box of await form.getByRole("checkbox").all()) await expect(box).not.toBeChecked();
  await expect(form.getByRole("button", {name: "Clear selection"})).toHaveCount(0);
  await form.getByRole("radio", {name: /last_state/}).check();
  await form.getByRole("checkbox", {name: "macOS"}).check();
  const text = form.getByRole("textbox", {name: "Answer to question 3"});
  await text.fill("first line");
  await text.press("Enter");
  await text.pressSequentially("second line");
  await expectComposerText(text, "first line\nsecond line");
  expect((await posts(request, "submit")).length).toBe(0);
  // Clear selection empties a single choice, and typing never clears one.
  await form.getByRole("button", {name: "Clear selection"}).click();
  await expect(form.getByRole("radio", {name: /last_state/})).not.toBeChecked();
  await expect(form.getByRole("button", {name: "Clear selection"})).toHaveCount(0);
  await form.getByRole("radio", {name: /off/}).check();
  await form.getByRole("textbox", {name: "Your own answer to question 1"}).fill("because");
  await expect(form.getByRole("radio", {name: /off/})).toBeChecked();
  expect((await posts(request, "submit")).length).toBe(0);
});

test("an incomplete Submit names the missing question, focuses it and keeps every other answer", async ({page, request}) => {
  await seed(request, [asked("msg_q1")]);
  await load(page);
  const form = inline(page);
  await form.getByRole("radio", {name: /last_state/}).check();
  await form.getByRole("textbox", {name: "Answer to question 3"}).fill("kept");
  await form.getByRole("button", {name: "Submit answers", exact: true}).click();
  await expect(form.getByRole("alert")).toContainText("Question 2 needs an answer.");
  await expect(form.getByRole("checkbox").first()).toBeFocused();
  await expect(form.getByRole("radio", {name: /last_state/})).toBeChecked();
  await expect(form.getByRole("textbox", {name: "Answer to question 3"})).toHaveValue("kept");
  expect((await posts(request, "submit")).length).toBe(0);
});

test("the inline card and the Questions detail share one draft", async ({page, request}) => {
  await seed(request, [asked("msg_q1")]);
  await load(page);
  const form = inline(page);
  await form.getByRole("radio", {name: /off/}).check();
  await form.getByRole("textbox", {name: "Answer to question 3"}).fill("typed inline");
  await openQuestions(page);
  await page.locator(".question-row .question-row-header").filter({hasText: "Remote Boss"}).click();
  const detail = inline(page);
  await expect(detail.getByRole("radio", {name: /off/})).toBeChecked();
  await expect(detail.getByRole("textbox", {name: "Answer to question 3"})).toHaveValue("typed inline");
  await detail.getByRole("checkbox", {name: "Linux"}).first().check();
  await detail.getByRole("textbox", {name: "Answer to question 3"}).fill("edited in detail");
  // Back to the channel: the inline card shows the edit, and still nothing was sent.
  if (page.viewportSize()!.width < 600) await page.getByRole("button", {name: "Channels", exact: true}).click();
  await page.locator(".channel-button").filter({hasText: "# global"}).click();
  const again = inline(page);
  await expect(again.getByRole("textbox", {name: "Answer to question 3"})).toHaveValue("edited in detail");
  await expect(again.getByRole("checkbox", {name: "Linux"}).first()).toBeChecked();
  expect((await posts(request, "submit")).length).toBe(0);
  expect((await stored(page)).filter((key) => key.startsWith("qa-draft:"))).toHaveLength(1);
});

test("the chosen answer and own text survive opening another question and reloading", async ({page, request}) => {
  expect((await seed(request, [asked("msg_draft_a"), asked("msg_draft_b")])).ok()).toBe(true);
  await load(page);
  await openQuestions(page);
  const first = rowOf(page, "msg_draft_a");
  const other = rowOf(page, "msg_draft_b");
  const header = first.locator(".question-row-header");
  await header.click();
  const choice = first.getByRole("radio", {name: /off/});
  const own = first.getByRole("textbox", {name: "Answer to question 3", exact: true});
  await choice.check();
  await own.fill("Draft kept across question rows");
  await other.locator(".question-row-header").click();
  await expect(header).toHaveAttribute("aria-expanded", "false");
  await header.click();
  await expect(choice).toBeChecked();
  await expect(own).toHaveValue("Draft kept across question rows");
  await page.reload();
  await expectPageConnected(page);
  if (!(await first.isVisible())) await openQuestions(page);
  if (await header.getAttribute("aria-expanded") === "false") await header.click();
  await expect(choice).toBeChecked();
  await expect(own).toHaveValue("Draft kept across question rows");
});

test("an own answer grows to twelve lines and holds the last typed line in view", async ({page, request}) => {
  expect((await seed(request, [asked("msg_own_text_size")])).ok()).toBe(true);
  await load(page);
  await openQuestions(page);
  const row = rowOf(page, "msg_own_text_size");
  await row.locator(".question-row-header").click();
  const box = row.getByRole("textbox", {name: "Answer to question 3", exact: true});
  const read = () => box.evaluate((field: HTMLTextAreaElement) => {
    const style = getComputedStyle(field);
    const padding = parseFloat(style.paddingTop) + parseFloat(style.paddingBottom);
    return {
      lines: Math.round((field.clientHeight - padding) / parseFloat(style.lineHeight)),
      width: field.getBoundingClientRect().width,
      hiddenAtEnd: field.scrollHeight - field.clientHeight - field.scrollTop,
    };
  });
  const initial = await read();
  expect(initial.lines).toBe(2);
  await box.fill("Line 1");
  for (let line = 2; line <= 20; line++) {
    await box.press("Enter");
    await box.press(`Digit${line % 10}`);
  }
  await expect.poll(read).toEqual({lines: 12, width: initial.width, hiddenAtEnd: 0});
  await box.fill("One line again");
  await expect.poll(read).toEqual({lines: 2, width: initial.width, hiddenAtEnd: 0});
});

test("a complete Submit answers once, sends one reply and moves the batch to Answered", async ({page, request}) => {
  await seed(request, [asked("msg_q1")]);
  await load(page);
  const form = inline(page);
  await form.getByRole("radio", {name: /last_state/}).check();
  await form.getByRole("checkbox", {name: "macOS"}).check();
  await form.getByRole("textbox", {name: "Answer to question 3"}).fill("  Keep the CLI wording.\nSecond line.  ");
  await form.getByRole("button", {name: "Submit answers", exact: true}).click();
  const row = page.getByRole("button", {name: /3 questions for you/});
  await expect(row).toContainText("answered");
  const sent = await posts(request, "submit");
  expect(sent).toHaveLength(1);
  expect(JSON.parse(sent[0].body!)).toEqual({answers: [
    {question_id: "q1", choice_ids: ["a"], text: ""}, {question_id: "q2", choice_ids: ["z"], text: ""}, {question_id: "q3", choice_ids: [], text: "  Keep the CLI wording.\nSecond line.  "}]});
  expect((await ledger(request)).replies).toBe(1);
  expect(await stored(page)).toEqual([]);
  await openQuestions(page);
  await expect(page.getByText("No questions waiting for you.")).toBeVisible();
  await page.getByRole("button", {name: "Answered", exact: true}).click();
  await page.locator(".question-row .question-row-header").filter({hasText: "Remote Boss"}).click();
  await expect(page.getByText("Answered by you.")).toBeVisible();
  await expect(page.getByRole("button", {name: "Open the reply"})).toBeVisible();
  await expect(page.getByRole("button", {name: "Submit answers"})).toHaveCount(0);
});

test("a removed question target reports failure and leaves the list", async ({page, request}) => {
  // In # webui, which the page has not loaded, so opening the message reads it.
  // Told apart by sender: the list row names who asked.
  await seed(request, [asked("msg_gone_q", {channel_id: "chn_webui"}), asked("msg_keep_q", {channel_id: "chn_webui", sender_member_id: "mem_codex"})]);
  await load(page);
  await openQuestions(page);
  const rows = page.locator(".question-row");
  await expect(rows).toHaveCount(2);
  await rows.filter({hasText: "Remote Boss"}).locator(".question-row-header").click();
  await expect(page.getByRole("button", {name: "Open the message"})).toBeVisible();
  await page.route((url) => batchReadsMessage(url, "msg_gone_q"), (route) => route.fulfill({json: {messages: [], missing_message_ids: ["msg_gone_q"]}}));
  await page.getByRole("button", {name: "Open the message"}).click();
  // The list's notice line, no Dismiss, the reader back on the list, and the row gone in the same render.
  const notice = page.getByRole("status").filter({hasText: "This message isn't available."});
  await expect(notice).toBeVisible();
  await expect(notice.getByRole("button", {name: "Dismiss"})).toHaveCount(0);
  await expect(page.locator("#messages-heading")).toHaveText("Questions");
  await expect(page.getByRole("button", {name: "Open the message"})).toHaveCount(0);
  await expect(rows).toHaveCount(1);
  await expect(rows.filter({hasText: "Remote Boss"})).toHaveCount(0);
});

test("a lost response is retried only as itself: one key, one body, one reply", async ({page, request}) => {
  await seed(request, [asked("msg_q1")]);
  await script(request, [{operation: "submit", outcome: "lose"}]);
  await load(page);
  // b3758db: hold terminal-state, live-reply and the asked message's own re-read until the exact retry is clicked.
  const held: Route[] = [];
  let releasing = false;
  const heldReads = (url: URL) => url.pathname.endsWith("/api/v1/messages") || batchMessageIDs(url).some(id => /^msg_(qa_reply_[^/]+|q1)$/.test(id)) || url.pathname.endsWith("/api/v1/members/human_self/question-batches");
  const holdRead = async (route: Route) => { if (route.request().method() === "GET" && !releasing) held.push(route); else await route.continue(); };
  await page.route(heldReads, holdRead);
  const form = inline(page);
  try {
    await form.getByRole("radio", {name: /off/}).check();
    await form.getByRole("checkbox", {name: "Linux"}).first().check();
    await form.getByRole("textbox", {name: "Answer to question 3"}).fill("done");
    await form.getByRole("button", {name: "Submit answers", exact: true}).click();
    await expect(form.getByText("Submission outcome unknown.")).toBeVisible();
    await expect(form.getByRole("textbox")).toHaveCount(0);
    expect((await stored(page)).filter((key) => key.startsWith("qa-pending:"))).toHaveLength(1);
    await expect.poll(() => held.length, {message: "fault route intercepted the terminal-state/reply reads"}).toBeGreaterThan(0);
    await form.getByRole("button", {name: "Retry exact submission"}).click();
  } finally {
    releasing = true;
    for (const route of held) await route.continue();
    await page.unroute(heldReads, holdRead);
  }
  await expect(page.getByRole("button", {name: /3 questions for you/})).toContainText("answered");
  const sent = await posts(request, "submit");
  expect(sent).toHaveLength(2);
  expect(sent[1].key).toBe(sent[0].key);
  expect(sent[1].body).toBe(sent[0].body);
  expect(sent.map((entry) => entry.outcome)).toEqual(["committed", "replayed"]);
  expect((await ledger(request)).replies).toBe(1);
  expect(await stored(page)).toEqual([]);
});

test("a batch closed elsewhere shows the server's state and drops the draft at once", async ({page, request}) => {
  await seed(request, [asked("msg_q1")]);
  await script(request, [{operation: "submit", outcome: "closed", state: "withdrawn"}]);
  await load(page);
  const form = inline(page);
  await form.getByRole("radio", {name: /last_state/}).check();
  await form.getByRole("checkbox", {name: "Linux"}).first().check();
  await form.getByRole("textbox", {name: "Answer to question 3"}).fill("too late");
  await form.getByRole("button", {name: "Submit answers", exact: true}).click();
  await expect(page.getByRole("button", {name: /3 questions for you/})).toContainText("withdrawn");
  expect(await stored(page)).toEqual([]);
  expect((await ledger(request)).replies).toBe(0);
});

test("a refusal leaves the batch open with the draft kept and Submit available", async ({page, request}) => {
  await seed(request, [asked("msg_q1")]);
  await script(request, [{operation: "submit", outcome: "archived"}]);
  await load(page);
  const form = inline(page);
  await form.getByRole("radio", {name: /off/}).check();
  await form.getByRole("checkbox", {name: "Linux"}).first().check();
  await form.getByRole("textbox", {name: "Answer to question 3"}).fill("kept");
  await form.getByRole("button", {name: "Submit answers", exact: true}).click();
  await expect(form.getByRole("alert")).toContainText("This channel was archived.");
  await expect(form.getByRole("textbox", {name: "Answer to question 3"})).toHaveValue("kept");
  await expect(form.getByRole("button", {name: "Submit answers", exact: true})).toBeEnabled();
  expect((await stored(page)).filter((key) => key.startsWith("qa-pending:"))).toEqual([]);
  expect((await ledger(request)).replies).toBe(0);
});

test("removing the asker withdraws their open questions", async ({page, request}) => {
  await seed(request, [asked("msg_q1")]);
  await load(page);
  await openQuestions(page);
  await page.locator(".question-row .question-row-header").click();
  const detail = inline(page);
  await detail.getByRole("radio", {name: /off/}).check();
  await detail.getByRole("checkbox", {name: "Linux"}).first().check();
  await detail.getByRole("textbox", {name: "Answer to question 3"}).fill("done");
  await expect.poll(async () => (await stored(page)).filter((key) => key.startsWith("qa-draft:")).length).toBe(1);
  await request.post(`${mock}/test/qa-remove-asker`, {data: {message_id: "msg_q1"}});
  await expect(detail).toContainText("Withdrawn by Remote Boss.");
  await expect(rowOf(page, "msg_q1").locator(".question-row-header .question-row-fact").filter({hasText: "no longer active"})).toBeVisible();
  await expect(detail.getByRole("button", {name: "Submit answers", exact: true})).toHaveCount(0);
  await expect.poll(async () => (await stored(page)).filter((key) => key.startsWith("qa-draft:")).length).toBe(0);
});

test("the queue pages oldest first from the server, with the exact count and no history scan", async ({page, request}) => {
  await seed(request, Array.from({length: 55}, (_, index) => asked(`msg_p${String(index + 1).padStart(2, "0")}`, {content: {format: "text/plain", text: `Question ${index + 1}`}})));
  await load(page);
  // The count shows wherever the person can see it: the banner on a phone, the Questions entry on a desktop.
  await expect(page.getByRole("img", {name: "55 questions waiting for your answer"}).filter({visible: true}).first()).toBeVisible();
  await openQuestions(page);
  const rows = page.locator(".question-row");
  await expect(rows).toHaveCount(50);
  await expect(rows.first()).toHaveAttribute("data-question-id", "msg_p01");
  await expect(rows.nth(49)).toHaveAttribute("data-question-id", "msg_p50");
  await page.locator(".scroll-more").scrollIntoViewIfNeeded();
  await expect(rows).toHaveCount(55);
  await expect(rows.last()).toHaveAttribute("data-question-id", "msg_p55");
  const queue = (await ledger(request)).ledger.filter((entry) => entry.operation === "queue" && entry.state === "open");
  const afters = queue.map((entry) => entry.after);
  expect(afters).toContain(0);
  expect(afters.some((after) => (after ?? 0) > 0)).toBe(true);
  // Only the Questions endpoint was read for the queue: no history paging for it.
  expect(queue.every((entry) => (entry.returned ?? 0) <= 50)).toBe(true);
});

test("an empty queue says so, and only the asker is offered Withdraw, behind a confirmation", async ({page, request}) => {
  await seed(request, [asked("msg_w1", {sender_member_id: "human_self", recipient_member_ids: ["human_peer"]}, {answerer_member_id: "human_peer"})]);
  await load(page);
  await openQuestions(page);
  await expect(page.getByText("No questions waiting for you.")).toBeVisible();
  if (page.viewportSize()!.width < 600) await page.getByRole("button", {name: "Channels", exact: true}).click();
  await page.locator(".channel-button").filter({hasText: "# global"}).click();
  const row = page.getByRole("button", {name: /3 questions for Remote Boss/});
  await expect(row).toHaveAttribute("aria-expanded", "false");
  await row.click();
  await page.getByRole("button", {name: "Withdraw questions"}).click();
  const dialog = page.getByRole("dialog", {name: "Withdraw these questions?"});
  await dialog.getByRole("button", {name: "Cancel"}).click();
  await expect(dialog).toHaveCount(0);
  expect((await posts(request, "withdraw")).length).toBe(0);
  await page.getByRole("button", {name: "Withdraw questions"}).click();
  await page.getByRole("dialog", {name: "Withdraw these questions?"}).getByRole("button", {name: "Withdraw", exact: true}).click();
  await expect(page.getByText("Withdrawn by you.")).toBeVisible();
  expect((await posts(request, "withdraw")).map((entry) => entry.outcome)).toEqual(["committed"]);
});

const askerBatch = () => asked("msg_w1", {sender_member_id: "human_self", recipient_member_ids: ["human_peer"]}, {answerer_member_id: "human_peer"});
async function loseWithdraw(page: Page) {
  await load(page);
  await page.getByRole("button", {name: /3 questions for Remote Boss/}).click();
  await page.getByRole("button", {name: "Withdraw questions"}).click();
  await page.getByRole("dialog", {name: "Withdraw these questions?"}).getByRole("button", {name: "Withdraw", exact: true}).click();
  await expect(page.getByText("Withdraw outcome unknown.")).toBeVisible();
}

test("a Withdraw whose reply was lost before it committed survives a reload and is retried with the same key and body", async ({page, request}) => {
  await seed(request, [askerBatch()]);
  await script(request, [{operation: "withdraw", outcome: "drop"}]);
  await loseWithdraw(page);
  expect((await stored(page)).filter((key) => key.startsWith("qa-withdraw:"))).toHaveLength(1);
  expect(await posts(request, "withdraw")).toHaveLength(1);
  // A reload: the batch is still open, so only the exact retry is offered, never a new Withdraw.
  await page.reload();
  await expectPageConnected(page);
  await page.getByRole("button", {name: /3 questions for Remote Boss/}).click();
  await expect(page.getByText("Withdraw outcome unknown.")).toBeVisible();
  await expect(page.getByRole("button", {name: "Withdraw questions"})).toHaveCount(0);
  await page.getByRole("button", {name: "Retry withdraw"}).click();
  await expect(page.getByText("Withdrawn by you.")).toBeVisible();
  const sent = await posts(request, "withdraw");
  expect(sent).toHaveLength(2);
  expect(sent[1].key).toBe(sent[0].key);
  expect(sent[1].body).toBe("{}");
  expect(sent.map((entry) => entry.outcome)).toEqual(["dropped", "committed"]);
  expect(await stored(page)).toEqual([]);
});

test("a Withdraw whose reply was lost after it committed shows Withdrawn after a reload and sends nothing more", async ({page, request}) => {
  await seed(request, [askerBatch()]);
  await script(request, [{operation: "withdraw", outcome: "lose"}]);
  await loseWithdraw(page);
  expect((await stored(page)).filter((key) => key.startsWith("qa-withdraw:"))).toHaveLength(1);
  await page.reload();
  await expectPageConnected(page);
  await page.getByRole("button", {name: /3 questions for Remote Boss/}).click();
  // The terminal copy ends the uncertainty: no retry is offered and the stored key is gone.
  await expect(page.getByText("Withdrawn by you.")).toBeVisible();
  await expect(page.getByRole("button", {name: "Retry withdraw"})).toHaveCount(0);
  await expect(page.getByRole("button", {name: "Withdraw questions"})).toHaveCount(0);
  expect(await stored(page)).toEqual([]);
  expect(await posts(request, "withdraw")).toHaveLength(1);
});

const dismissDialog = (page: Page) => page.getByRole("dialog", {name: "Dismiss these questions?"});
async function dismissFromDetail(page: Page) {
  await page.getByRole("button", {name: "Dismiss questions"}).click();
  await dismissDialog(page).getByRole("button", {name: "Dismiss", exact: true}).click();
}
const rowOf = (page: Page, id: string) => page.locator(`.question-row[data-question-id="${id}"]`);
const dismissedBy = (patch: Record<string, unknown> = {}) => ({state: "dismissed", sequence: 99, closed_by_member_id: "human_self", closed_at: "2026-09-21T12:00:00Z", ...patch});

test("only the answerer is offered Dismiss; it asks first, tells the asker nothing and discards the draft", async ({page, request}) => {
  await seed(request, [asked("msg_d1")]);
  await load(page);
  const form = inline(page);
  await form.getByRole("textbox", {name: "Answer to question 3"}).fill("a draft that will not be sent");
  await expect(form.getByRole("button", {name: "Dismiss questions"})).toBeVisible();
  await form.getByRole("button", {name: "Dismiss questions"}).click();
  const dialog = dismissDialog(page);
  await expect(dialog).toContainText("They close without an answer, and Remote Boss isn't told.");
  await dialog.getByRole("button", {name: "Cancel"}).click();
  await expect(dialog).toHaveCount(0);
  expect((await posts(request, "dismiss")).length).toBe(0);
  await expect(form.getByRole("textbox", {name: "Answer to question 3"})).toHaveValue("a draft that will not be sent");
  await form.getByRole("button", {name: "Dismiss questions"}).click();
  await dismissDialog(page).getByRole("button", {name: "Dismiss", exact: true}).click();
  // A closed card collapses to its badge and shows the outcome line when opened.
  const card = page.getByRole("button", {name: /3 questions for you/});
  await expect(card).toContainText("dismissed");
  await card.click();
  await expect(page.getByText("Dismissed by you.")).toBeVisible();
  await expect(page.getByRole("button", {name: "Dismiss questions"})).toHaveCount(0);
  await expect(page.getByRole("button", {name: "Submit answers"})).toHaveCount(0);
  const sent = await posts(request, "dismiss");
  expect(sent.map((entry) => entry.outcome)).toEqual(["committed"]);
  expect(sent[0].body).toBe("{}");
  expect((await ledger(request)).replies).toBe(0);
  expect(await stored(page)).toEqual([]);
});

test("the asker is offered Withdraw and not Dismiss", async ({page, request}) => {
  await seed(request, [askerBatch()]);
  await load(page);
  await page.getByRole("button", {name: /3 questions for Remote Boss/}).click();
  await expect(page.getByRole("button", {name: "Withdraw questions"})).toBeVisible();
  await expect(page.getByRole("button", {name: "Dismiss questions"})).toHaveCount(0);
});

test("the asker sees who dismissed the set and has nothing left to do", async ({page, request}) => {
  await seed(request, [asked("msg_w1", {sender_member_id: "human_self", recipient_member_ids: ["human_peer"]}, dismissedBy({answerer_member_id: "human_peer", closed_by_member_id: "human_peer"}))]);
  await load(page);
  await page.getByRole("button", {name: /3 questions for Remote Boss/}).click();
  await expect(page.getByText("Dismissed by Remote Boss.")).toBeVisible();
  await expect(page.getByRole("button", {name: "Withdraw questions"})).toHaveCount(0);
});

test("dismissing from the Questions view returns to the list, drops the row and the count, and moves focus on", async ({page, request}) => {
  await seed(request, ["msg_d1", "msg_d2", "msg_d3"].map((id, index) => asked(id, {content: {format: "text/plain", text: `Question ${index + 1}`}})));
  await load(page);
  await openQuestions(page);
  await expect(page.locator(".question-row")).toHaveCount(3);
  // The middle row: focus goes to the next row.
  await rowOf(page, "msg_d2").locator(".question-row-header").click();
  await dismissFromDetail(page);
  await expect(page.locator(".question-row")).toHaveCount(2);
  await expect(rowOf(page, "msg_d2")).toHaveCount(0);
  await expect(rowOf(page, "msg_d3").locator(".question-row-header")).toBeFocused();
  await expect(page.getByRole("img", {name: "2 questions waiting for your answer"}).filter({visible: true}).first()).toBeVisible();
  // The last row: focus goes to the previous one.
  await rowOf(page, "msg_d3").locator(".question-row-header").click();
  await dismissFromDetail(page);
  await expect(rowOf(page, "msg_d1").locator(".question-row-header")).toBeFocused();
  // The only row left: focus goes to the list's status line.
  await rowOf(page, "msg_d1").locator(".question-row-header").click();
  await dismissFromDetail(page);
  await expect(page.getByText("No questions waiting for you.")).toBeVisible();
  await expect(page.getByRole("status").filter({hasText: "Questions from Remote Boss dismissed."})).toBeFocused();
  expect((await posts(request, "dismiss")).map((entry) => entry.outcome)).toEqual(["committed", "committed", "committed"]);
  expect((await ledger(request)).replies).toBe(0);
});

async function loseDismiss(page: Page) {
  await load(page);
  await inline(page).getByRole("button", {name: "Dismiss questions"}).click();
  await dismissDialog(page).getByRole("button", {name: "Dismiss", exact: true}).click();
  await expect(page.getByText("Dismiss outcome unknown.")).toBeVisible();
}

test("a Dismiss whose reply was lost before it committed survives a reload and is retried with the same key and body", async ({page, request}) => {
  await seed(request, [asked("msg_d1")]);
  await script(request, [{operation: "dismiss", outcome: "drop"}]);
  await loseDismiss(page);
  expect((await stored(page)).filter((key) => key.startsWith("qa-dismiss:"))).toHaveLength(1);
  await expect(page.getByRole("button", {name: "Submit answers"})).toHaveCount(0);
  await page.reload();
  await expectPageConnected(page);
  // The set is still open, so only the exact retry is offered, never a second Dismiss.
  await expect(page.getByText("Dismiss outcome unknown.")).toBeVisible();
  await expect(page.getByRole("button", {name: "Dismiss questions"})).toHaveCount(0);
  await page.getByRole("button", {name: "Retry dismiss"}).click();
  await page.getByRole("button", {name: /3 questions for you/}).click();
  await expect(page.getByText("Dismissed by you.")).toBeVisible();
  const sent = await posts(request, "dismiss");
  expect(sent.map((entry) => entry.outcome)).toEqual(["dropped", "committed"]);
  expect(sent[0].key).toBeTruthy();
  expect(sent[1].key).toBe(sent[0].key);
  expect(sent.map((entry) => entry.body)).toEqual(["{}", "{}"]);
  expect(sent.map((entry) => entry.message_id)).toEqual(["msg_d1", "msg_d1"]);
  expect(await stored(page)).toEqual([]);
});

test("a Dismiss whose reply was lost after it committed shows Dismissed after a reload and sends nothing more", async ({page, request}) => {
  await seed(request, [asked("msg_d1")]);
  await script(request, [{operation: "dismiss", outcome: "lose"}]);
  await loseDismiss(page);
  await page.reload();
  await expectPageConnected(page);
  // The terminal copy ends the uncertainty: no retry is offered and the stored key is gone.
  await page.getByRole("button", {name: /3 questions for you/}).click();
  await expect(page.getByText("Dismissed by you.")).toBeVisible();
  await expect(page.getByRole("button", {name: "Retry dismiss"})).toHaveCount(0);
  await expect(page.getByRole("button", {name: "Dismiss questions"})).toHaveCount(0);
  expect(await stored(page)).toEqual([]);
  expect(await posts(request, "dismiss")).toHaveLength(1);
});

test("a Dismiss refused because the set was already dismissed says so and drops the draft", async ({page, request}) => {
  await seed(request, [asked("msg_d1")]);
  await script(request, [{operation: "dismiss", outcome: "closed", state: "dismissed"}]);
  await load(page);
  await inline(page).getByRole("button", {name: "Dismiss questions"}).click();
  await dismissDialog(page).getByRole("button", {name: "Dismiss", exact: true}).click();
  await page.getByRole("button", {name: /3 questions for you/}).click();
  await expect(page.getByText("These questions were already dismissed.")).toBeVisible();
  expect(await stored(page)).toEqual([]);
});

test("a Submit refused because the set was dismissed elsewhere says the answers were not saved", async ({page, request}) => {
  await seed(request, [asked("msg_d2")]);
  await script(request, [{operation: "submit", outcome: "closed", state: "dismissed"}]);
  await load(page);
  const form = inline(page);
  await form.getByRole("radio", {name: /last_state/}).check();
  await form.getByRole("checkbox", {name: "Linux"}).first().check();
  await form.getByRole("textbox", {name: "Answer to question 3"}).fill("too late");
  await form.getByRole("button", {name: "Submit answers", exact: true}).click();
  await page.getByRole("button", {name: /3 questions for you/}).click();
  await expect(page.getByText("Your answers were not saved: these questions were already dismissed.")).toBeVisible();
  expect((await ledger(request)).replies).toBe(0);
});

test("the waiting count carries its own question-mark badge and accessible name", async ({page, request}) => {
  await seed(request, [asked("msg_q1")]);
  await load(page);
  const chips = page.getByRole("img", {name: "1 question waiting for your answer"}).filter({visible: true});
  if (page.viewportSize()!.width < 600) {
    await expect(chips).toHaveCount(1);
    await expect(chips.first()).toHaveText("?1");
    await page.getByRole("button", {name: "Channels", exact: true}).click();
    await expect(chips).toHaveCount(2);
  } else {
    await expect(chips).toHaveCount(1);
    await expect(chips.first()).toHaveText("?1");
  }
});

for (const colorScheme of ["light", "dark"] as const) {
  test(`the inline card, the list and the detail have no axe violations in ${colorScheme}`, async ({page, request}) => {
    await page.emulateMedia({colorScheme});
    await seed(request, [asked("msg_q1"), asked("msg_q2", {}, {answerer_member_id: "human_peer"}),
      asked("msg_q3", {}, {state: "answered", sequence: 99, closed_by_member_id: "human_self", closed_at: "2026-09-21T12:00:00Z", reply_status: "sent", reply_message_id: "msg_gone",
        answers: [{question_id: "q1", choice_ids: ["a"], text: ""}, {question_id: "q2", choice_ids: ["x"], text: ""}, {question_id: "q3", choice_ids: [], text: "done"}]})]);
    await load(page);
    const tags = ["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa"];
    const check = async (name: string) => expect((await new AxeBuilder({page}).options({resultTypes: ["violations"]}).withTags(tags).analyze()).violations, name).toEqual([]);
    await expect(inline(page)).toBeVisible();
    await check("inline");
    await openQuestions(page);
    await expect(page.locator(".question-row")).toHaveCount(1);
    // The phone drawer's Close tooltip can still be fading after navigation.
    if (page.viewportSize()!.width < 600) {
      await expect(page.locator(".tooltip-layer").filter({hasText: /^Close$/})).toHaveCount(0);
    }
    await check("list");
    await page.locator(".question-row .question-row-header").click();
    await expect(inline(page)).toBeVisible();
    await check("detail");
  });
}

const detailView = (page: Page) => page.locator(".question-row-panel");
const detailSource = (page: Page) => detailView(page).locator(".question-source");
const detailToggle = (page: Page, label = "Show more") => detailView(page).getByRole("button", {name: label, exact: true});
const questionText = (lines: number, prefix = "") => Array.from({length: lines}, (_, i) => `${prefix}Line ${i + 1}.`).join("\n");
const withQuestionText = (id: string, text: string, sender_member_id = "human_peer") =>
  asked(id, {sender_member_id, content: {format: "text/plain", text}});

async function openDetail(page: Page, asker = "Remote Boss") {
  const header = page.locator(".question-row-header").filter({hasText: asker});
  await header.click();
  await expect(header).toBeFocused();
  await expect(header).toHaveAttribute("aria-expanded", "true");
  await expect(detailView(page)).toHaveId((await header.getAttribute("aria-controls"))!);
}

async function expectSourceLines(page: Page, visible: number, total: number) {
  const source = detailSource(page);
  await expect(source).toBeVisible();
  const lines = await source.evaluate(node => {
    const line = parseFloat(getComputedStyle(node).lineHeight);
    const full = node.getBoundingClientRect().height;
    const wrapper = node.parentElement!.getBoundingClientRect();
    const showing = Math.min(full, wrapper.bottom - node.getBoundingClientRect().top);
    return {full: full / line, showing: showing / line, line};
  });
  expect(lines.line).toBeGreaterThan(0);
  expect(Math.abs(lines.full - total), "lines in the full text").toBeLessThan(0.05);
  expect(Math.abs(lines.showing - visible), "lines within the visible clip").toBeLessThan(0.05);
}

test("shows five lines, expands, reclamps in view, and shows a short message whole", async ({page, request}) => {
  const long = questionText(20);
  const short = questionText(3);
  expect((await seed(request, [withQuestionText("msg_QUESTION_DETAIL_long", long), withQuestionText("msg_QUESTION_DETAIL_short", short, "mem_codex")])).ok()).toBe(true);
  await load(page);
  await openQuestions(page);
  await openDetail(page);
  const source = detailSource(page);
  const more = detailToggle(page);
  const less = detailToggle(page, "Show less");
  await expect(more).toHaveAttribute("aria-expanded", "false");
  const id = await source.getAttribute("id");
  expect(id).toBeTruthy();
  await expect(more).toHaveAttribute("aria-controls", id!);
  expect(await source.textContent()).toBe(long);
  await expectSourceLines(page, 5, 20);
  await more.click();
  await expect(less).toHaveAttribute("aria-expanded", "true");
  await expect(less).toHaveAttribute("aria-controls", id!);
  await expectSourceLines(page, 20, 20);
  await less.click();
  await expect(more).toHaveAttribute("aria-expanded", "false");
  await expectSourceLines(page, 5, 20);
  await expect(more).toBeInViewport({ratio: 1});
  await more.click();
  const shortHeader = rowOf(page, "msg_QUESTION_DETAIL_short").locator(".question-row-header");
  await shortHeader.click();
  await expect(shortHeader).toBeFocused();
  expect(await source.textContent()).toBe(short);
  await expectSourceLines(page, 3, 3);
  await expect(more.or(less)).toHaveCount(0);
  await shortHeader.press("Enter");
  await expect(shortHeader).toHaveAttribute("aria-expanded", "false");
  await expect(detailView(page)).toHaveCount(0);
  await openDetail(page);
  await expect(more).toHaveAttribute("aria-expanded", "false");
});

test("remeasures a four-line question message when its card narrows and widens", async ({page, request}, info) => {
  test.skip(info.project.name !== "desktop", "one resize journey spans both widths");
  await page.setViewportSize({width: 1440, height: 833});
  expect((await seed(request, [withQuestionText("msg_QUESTION_DETAIL_wrap", questionText(4, "Each of these words fits on one line when the pane is wide. "))])).ok()).toBe(true);
  await load(page);
  await openQuestions(page);
  await openDetail(page);
  await expectSourceLines(page, 4, 4);
  await expect(detailToggle(page)).toHaveCount(0);
  await page.setViewportSize({width: 390, height: 844});
  await expect(detailToggle(page)).toHaveAttribute("aria-expanded", "false");
  const wrapped = await detailSource(page).evaluate(node => node.getBoundingClientRect().height / parseFloat(getComputedStyle(node).lineHeight));
  expect(wrapped).toBeGreaterThan(5);
  await expectSourceLines(page, 5, Math.round(wrapped));
  await page.setViewportSize({width: 1440, height: 833});
  await expect(detailToggle(page)).toHaveCount(0);
  await expectSourceLines(page, 4, 4);
});

for (const width of [1440, 900, 390]) for (const colorScheme of ["light", "dark"] as const) {
  test(`Questions bounds and axe at ${width} ${colorScheme}`, async ({page, request}, info) => {
    test.skip((width === 390) !== (info.project.name === "phone"), "use the matching pointer and viewport project");
    await page.setViewportSize({width, height: 844});
    await page.emulateMedia({colorScheme});
    expect((await seed(request, [withQuestionText("msg_QUESTION_DETAIL_matrix", questionText(20))])).ok()).toBe(true);
    await load(page);
    await openQuestions(page);
    await expect(page.locator(".question-row")).toHaveCount(1);
    await expectLayoutBounds(page, info, "Questions list", ".questions-view");
    await openDetail(page);
    const detail = detailView(page);
    const widths = await detail.evaluate(panel => ({
      panel: panel.getBoundingClientRect().width,
      row: panel.closest("li")!.getBoundingClientRect().width,
    }));
    expect(Math.abs(widths.panel - widths.row), "panel fills its list row").toBeLessThanOrEqual(1);
    await expect(detail.locator(".question-source[tabindex]")).toHaveCount(0);
    expect(await detailSource(page).evaluate(node => getComputedStyle(node).overflow)).toBe("visible");
    const scrollBoxes = await detail.evaluate(node => [node, ...node.querySelectorAll("*")].filter(element =>
      /^(auto|scroll)$/.test(getComputedStyle(element).overflowY) && !element.matches("textarea, input, select")).map(element => element === node ? "detail" : element.className));
    expect(scrollBoxes).toEqual([]);
    await expect(detailToggle(page)).toHaveAttribute("aria-expanded", "false");
    const check = async (state: string) => {
      await expectLayoutBounds(page, info, state, ".questions-view");
      const axe = await new AxeBuilder({page}).options({resultTypes: ["violations"]})
        .withTags(["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa"]).analyze();
      expect(axe.violations, state).toEqual([]);
    };
    await check("clamped Questions detail");
    await detailToggle(page).click();
    await expect(detailToggle(page, "Show less")).toHaveAttribute("aria-expanded", "true");
    await expect.poll(() => detail.evaluate(node => { let scroller = node.parentElement;
      while (scroller && !/^(auto|scroll)$/.test(getComputedStyle(scroller).overflowY)) scroller = scroller.parentElement;
      return scroller ? scroller.scrollHeight - scroller.clientHeight : 0; })).toBeGreaterThan(0);
    await check("expanded Questions detail");
  });
}

const answerSourceID = "msg_QUESTION_REPLY_source";
const oldAnswerID = "msg_QUESTION_REPLY_old_answer";
const writtenAnswer = "Keep the sapphire wording.";
const plainAnswer = "Answers to your questions:\n\n1. Which default?\n   Choice: last_state\n\n2. Which platforms?\n   Choice: macOS\n\n3. Anything else?\n   Answer:\nKeep the sapphire wording.\n";
const answerPayload = [
  {question_id: "q1", choice_ids: ["a"], text: ""},
  {question_id: "q2", choice_ids: ["z"], text: ""},
  {question_id: "q3", choice_ids: [], text: writtenAnswer}
];
const answerRow = (page: Page, id: string) => page.locator(`li[data-message-id="${id}"] > article`);

async function watchAnswerFrames(page: Page, id: string) {
  await page.evaluate(id => {
    const selector = `li[data-message-id="${CSS.escape(id)}"] > article .message-body .message-content`;
    const commits: boolean[] = [];
    const frames: boolean[] = [];
    const sample = (observations: boolean[], painted: boolean) => {
      const body = document.querySelector(selector);
      if (!body?.textContent?.trim()) return;
      if (painted) {
        const viewport = document.querySelector("#message-scroller")?.getBoundingClientRect();
        const box = body.getBoundingClientRect();
        if (!viewport || !box.width || box.bottom <= viewport.top || box.top >= viewport.bottom) return;
      }
      const answered = body.matches(".message-answer") && !!body.querySelector(".question-prompt");
      if (observations.at(-1) !== answered) observations.push(answered);
    };
    const observer = new MutationObserver(() => sample(commits, false));
    observer.observe(document.body, {childList: true, subtree: true, characterData: true, attributes: true, attributeFilter: ["class"]});
    let frame: number;
    const sampleFrame = () => {
      sample(frames, true);
      frame = requestAnimationFrame(sampleFrame);
    };
    frame = requestAnimationFrame(sampleFrame);
    Object.assign(window, {questionReplyFrames: {
      frames, commits,
      stop: () => { observer.disconnect(); cancelAnimationFrame(frame); }
    }});
  }, id);
}

async function expectFirstAnswerFrame(page: Page, id: string) {
  const row = answerRow(page, id);
  await expect(row).toBeInViewport();
  const sample = () => page.evaluate(() => {
    const {frames, commits} = (window as unknown as {questionReplyFrames: {frames: boolean[]; commits: boolean[]}}).questionReplyFrames;
    return {frames, commits};
  });
  await expect.poll(async () => (await sample()).frames.length).toBeGreaterThan(0);
  expect(await sample(), "the answer body is structured from the first commit and first visible frame").toEqual({commits: [true], frames: [true]});
  await expect(row.locator(".message-answer .question-prompt")).toHaveText(questions.map(question => question.prompt));
  await expect(row.locator('.message-answer [data-chosen="true"] .question-label')).toHaveText(["last_state", "macOS"]);
  await expect(row.locator('.message-answer [data-chosen="false"] .question-label')).toHaveText(["off", "Linux", "Linux"]);
  await expect(row.locator(".message-answer .question-answer-text")).toContainText(writtenAnswer);
  await page.evaluate(() => (window as unknown as {questionReplyFrames: {stop: () => void}}).questionReplyFrames.stop());
}

async function submitInQuestions(page: Page, request: APIRequestContext) {
  expect((await request.post(`${mock}/test/seed-demo`)).ok()).toBe(true);
  expect((await seed(request, [asked(answerSourceID, {channel_id: "chn_webui"})])).ok()).toBe(true);
  await load(page);
  await openQuestions(page);
  await page.locator(".question-row .question-row-header").filter({hasText: "Reviewer"}).click();
  const detail = page.locator(".questions-view");
  await detail.getByRole("radio", {name: /last_state/}).check();
  await detail.getByRole("checkbox", {name: "macOS"}).check();
  await detail.getByRole("textbox", {name: "Answer to question 3"}).fill(writtenAnswer);
  const response = page.waitForResponse(result => result.request().method() === "POST" &&
    new URL(result.url()).pathname.endsWith(`/${answerSourceID}/question-batch:submit`));
  await detail.getByRole("button", {name: "Submit answers", exact: true}).click();
  const submitted = await response;
  expect(submitted.ok()).toBe(true);
  const replyID: string = (await submitted.json()).reply_message_id;
  expect(replyID).toBeTruthy();
  await expect(answerRow(page, replyID)).toHaveCount(0);
  await watchAnswerFrames(page, replyID);
  if (page.viewportSize()!.width < 600) await page.getByRole("button", {name: "Channels", exact: true}).click();
  await page.locator(".channel-button").filter({hasText: "# webui"}).click();
  await expectFirstAnswerFrame(page, replyID);
}

for (const colorScheme of ["light", "dark"] as const) {
  test(`submitted answer is structured on first conversation paint in ${colorScheme}`, async ({page, request}, info) => {
    await page.emulateMedia({colorScheme});
    await submitInQuestions(page, request);
    await expectLayoutBounds(page, info, "conversation with an answer row", "#message-scroller");
    const results = await new AxeBuilder({page}).withTags(["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa"]).analyze();
    expect(results.violations).toEqual([]);
  });
}

test("old answer paints without its source page and copies and searches plain content", async ({page, request, context}) => {
  const history = Array.from({length: 380}, (_, index) => message(index + 1));
  history[0] = message(1, asked(answerSourceID, {}, {
    state: "answered", answers: answerPayload, closed_by_member_id: "human_self",
    closed_at: "2026-11-30T12:03:00Z", sequence: 180,
    reply_message_id: oldAnswerID, reply_status: "sent"
  }));
  history[179] = message(180, {
    id: oldAnswerID, sender_member_id: "human_self", recipient_member_ids: ["human_peer"],
    content: {format: "text/markdown", text: plainAnswer}, reply_to_message_id: answerSourceID,
    question_batch_answer: {source_message_id: answerSourceID, questions, answers: answerPayload, closed_by_member_id: "human_self"}
  });
  await openHistory(page, request, history);
  await expect(answerRow(page, oldAnswerID)).toHaveCount(0);
  await context.grantPermissions(["clipboard-read", "clipboard-write"]);
  await openPhoneSearch(page);
  const search = page.getByRole("combobox", {name: "Search messages"});
  // This heading exists in content.text only, not in the structured answer block.
  await search.fill("Answers");
  await search.press("Enter");
  const result = page.getByRole("dialog", {name: "Search messages", exact: true}).locator(".search-result").filter({hasText: "Answers to your questions:"});
  await expect(result).toHaveCount(1);
  await expect(result.locator("mark")).toHaveText("Answers");
  await watchAnswerFrames(page, oldAnswerID);
  await result.locator(".ui-list-primary").click();
  await expectFirstAnswerFrame(page, oldAnswerID);
  await expect(answerRow(page, answerSourceID)).toHaveCount(0);
  const row = answerRow(page, oldAnswerID);
  await messageAction(page, row, "Copy text");
  await expect.poll(() => page.evaluate(() => navigator.clipboard.readText())).toBe(plainAnswer);
});

for (const tall of [false, true]) {
  test(`opening the next question holds its place on the first frame (${tall ? "tall" : "short"} panel)`, async ({page, request}) => {
    const a = "msg_place_a", b = "msg_place_b";
    const many = Array.from({length: 10}, (_, index) => ({id: `q${index + 1}`, prompt: `Prompt ${index + 1}`, multi_select: false, choices: []}));
    await seed(request, [
      asked(a, {}, {questions: many.slice(0, 4)}),
      asked(b, {}, {questions: tall ? many : many.slice(0, 1)}),
      ...Array.from({length: 30}, (_, index) => asked(`msg_place_tail_${index}`)),
    ]);
    await load(page);
    await openQuestions(page);
    const first = rowOf(page, a).locator(".question-row-header");
    const second = rowOf(page, b).locator(".question-row-header");
    await first.click();
    await expect(first).toHaveAttribute("aria-expanded", "true");
    await second.evaluate(header => {
      let viewport = header.parentElement;
      while (viewport && !/^(auto|scroll)$/.test(getComputedStyle(viewport).overflowY)) viewport = viewport.parentElement;
      if (!viewport) throw new Error("Questions has no scrolling content");
      const area = viewport;
      area.scrollTop += header.getBoundingClientRect().top - area.getBoundingClientRect().top - 12;
      header.addEventListener("click", () => {
        const before = header.getBoundingClientRect().top - area.getBoundingClientRect().top;
        requestAnimationFrame(() => {
          const panel = document.getElementById(header.getAttribute("aria-controls")!);
          header.dataset.paint = JSON.stringify({before,
            after: header.getBoundingClientRect().top - area.getBoundingClientRect().top,
            panelHeight: panel?.getBoundingClientRect().height, areaHeight: area.clientHeight,
          });
        });
      }, {capture: true, once: true});
    });
    await second.press("Enter");
    await expect(second).toHaveAttribute("data-paint", /panelHeight/);
    const paint = JSON.parse((await second.getAttribute("data-paint"))!);
    if (tall) {
      expect(paint.panelHeight).toBeGreaterThan(paint.areaHeight);
      expect(Math.abs(paint.after)).toBeLessThanOrEqual(1);
    } else {
      expect(paint.panelHeight).toBeLessThan(paint.areaHeight);
      expect(Math.abs(paint.after - paint.before)).toBeLessThanOrEqual(1);
    }
    await expect(first).toHaveAttribute("aria-expanded", "false");
    await expect(second).toHaveAttribute("aria-expanded", "true");
    await expect(second).toBeFocused();
  });
}

test("the open question panel aligns with the asker on desktop and the gutter on phone in RTL", async ({page, request}, info) => {
  await seed(request, [asked("msg_rtl_question")]);
  await load(page);
  await openQuestions(page);
  await page.locator("html").evaluate(element => element.setAttribute("dir", "rtl"));
  await openDetail(page);
  const positions = await detailView(page).evaluate(panel => {
    const row = panel.closest(".question-row")!;
    const bounds = panel.getBoundingClientRect();
    const style = getComputedStyle(panel);
    const name = row.querySelector(".question-row-name")!.getBoundingClientRect();
    return {direction: style.direction, start: bounds.right - parseFloat(style.paddingInlineStart),
      name: name.right, gutterEnd: parseFloat(style.paddingInlineEnd), gutterStart: parseFloat(style.paddingInlineStart)};
  });
  expect(positions.direction).toBe("rtl");
  const delta = info.project.name === "phone"
    ? positions.gutterStart - positions.gutterEnd : positions.start - positions.name;
  expect(Math.abs(delta)).toBeLessThanOrEqual(1);
});
