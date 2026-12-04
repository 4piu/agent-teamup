import {p5Receipt} from "./p5-receipt-fixture";
import {openPaired, expectPageConnected} from "./auth-helpers";
import AxeBuilder from "./axe";
import {openMemberCard} from "./member-card-helpers";
import {expect, test, type Page} from "./csp-test";
import {chooseRecipient,clearDefaultRecipients,defaultEveryone} from "./composer-helpers";
import {togglePreference} from "./preference-controls";
import {actionControl, touchDevice} from "./message-actions";
import {latestBeforeUnread, seedDemoRead, seedLongDemo} from "./readscroll-test-setup";
import {reachMessage} from "./conversation-window";

// The owner's notes from testing the polished Web UI (2026-10-13): icons with
// tooltips, a floating connection notice, a plain composer with a recipient
// picker, reply quotes that link to the original, a jump-to-latest button,
// the per-agent action menu and the notification bell.
const mock = `http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}`;

async function loadDemo(page: Page) {
  await openPaired(page);
  await expectPageConnected(page);
  await expect(page.locator("#message-scroller li[data-message-id]").first()).toBeVisible();
}
const row = (page: Page, id: string) => page.locator(`#message-scroller li[data-message-id="${id}"]`);
async function openPeople(page: Page) {
  if (page.viewportSize()!.width < 600) await page.getByRole("button", {name: "Members", exact: true}).click();
}

test.beforeEach(async ({request}) => {
  await request.post(`${mock}/test/reset`);
  await request.post(`${mock}/test/seed-demo`);
  await seedDemoRead(request); // nothing unread unless a case seeds its own: the demo opens at its latest message
});
test.afterAll(async ({request}) => { await request.post(`${mock}/test/reset`); });

test("the top bar shows no project ID or connection dot, and connection changes stay announced", async ({page}) => {
  await loadDemo(page);
  await expect(page.locator(".topbar")).not.toContainText("prj_");
  const connection = page.locator(".connection");
  await expect(connection).toHaveClass(/visually-hidden/);
  await expect(connection).toHaveText("");
  await expect(page.locator(".topbar .status-dot")).toHaveCount(0);
  const settingsEntry=page.viewportSize()!.width <= 640 ? "More" : "Settings";
  await expect(page.getByRole("button",{name:settingsEntry,exact:true})).toHaveAttribute("data-tooltip",settingsEntry);
});

test("a lost connection is one notice in the page flow above the messages, never over them", async ({page, request}) => {
  await loadDemo(page);
  await request.post(`${mock}/test/core-down`);
  const notice = page.locator(".ui-notice-stack .ui-alert");
  await expect(notice).toContainText("Lost the live connection. Reconnecting…", {timeout: 15_000});
  expect(["static", "relative"], "in the flow: never absolute, fixed or sticky").toContain(await notice.evaluate((element) => getComputedStyle(element).position));
  const box = (await notice.boundingBox())!;
  expect((await page.locator("#message-scroller").boundingBox())!.y).toBeGreaterThanOrEqual(box.y + box.height - 1);
  await expect(notice.getByRole("button", {name: "Retry", exact: true})).toHaveCount(0);
  await request.post(`${mock}/test/core-up`);
});

test("a reply quotes the original's sender and text and links to it", async ({page}) => {
  await loadDemo(page);
  const reply = row(page, "msg_075");
  const quote = reply.locator(".reply-quote");
  await expect(quote).toContainText("Owner: Status update 74: finished step 74");
  await expect(quote).not.toContainText("msg_");
  await quote.getByRole("button").click();
  const original = row(page, "msg_074").locator("article");
  await expect(original).toBeFocused();
  await expect(original).toHaveAttribute("data-highlight", "true");
});

test("a reply to a message older than the loaded history loads back to it", async ({page, request}) => {
  await seedLongDemo(request, 140); await latestBeforeUnread(page);
  await loadDemo(page);
  // msg_040 replies to msg_039, which is older than the first page: its
  // preview is read from the room, and the link loads back to it.
  await expect(row(page, "msg_039")).toHaveCount(0);
  await reachMessage(page, "msg_040");
  const quote = row(page, "msg_040").locator(".reply-quote");
  await expect(quote).toContainText("opencode-worker a1b2c3: Short note 39");
  await quote.getByRole("button").click();
  await expect(row(page, "msg_039").locator("article")).toBeFocused();
});

test("the jump-to-latest button appears whenever the reader is above the latest message", async ({page}) => {
  await loadDemo(page);
  const jump = page.getByRole("button", {name: /^Jump to latest/});
  await expect(jump).toHaveCount(0);
  await page.locator("#message-scroller").evaluate((element) => { element.scrollTop = 0; });
  await expect(jump).toBeVisible();
  await jump.click();
  // MB-10: latest retains the button while focused; leaving focus removes it.
  await expect(jump).toBeFocused();
  await expect(jump).toHaveAccessibleName("Jump to latest");
  await page.getByRole("textbox", {name:"Message", exact:true}).focus();
  await expect(jump).toHaveCount(0);
  await expect(page.getByRole("textbox", {name:"Message", exact:true})).toBeFocused();
});

test("recipients are chips plus one picker; priority offers Low, Normal and Urgent; the text box is plain", async ({page, request}) => {
  await loadDemo(page);
  await clearDefaultRecipients(page);
  const picker = page.getByRole("button", {name: "Add recipient", exact: true});
  await chooseRecipient(page, {label: "Codex 01a0b89d"});
  await chooseRecipient(page, {label: "Reviewer"});
  const chips = page.locator(".recipient-chips li");
  await expect(chips).toHaveText(["Codex 01a0b89d", "Reviewer"]);
  await page.getByRole("button", {name: "Remove Reviewer"}).click();
  await expect(chips).toHaveText(["Codex 01a0b89d"]);
  // Agents and people are grouped; already-added members are not offered again.
  await picker.click();await expect(page.getByRole("dialog",{name:"Add recipient",exact:true}).getByRole("button",{name:"Codex 01a0b89d",exact:true})).toHaveCount(0);await page.keyboard.press("Escape");
  await expect(page.locator(".recipient-conditions")).toHaveCount(0);
  const text = page.getByRole("textbox", {name: "Message"});
  expect(await text.evaluate((element) => getComputedStyle(element).fontWeight)).toBe("400");
  await expect(page.getByText("Plain-text message")).toHaveCount(0);
  await expect(page.getByRole("combobox", {name: "Priority"}).locator("option")).toHaveText(["Low", "Normal", "Urgent"]);
  await page.getByRole("combobox", {name: "Priority"}).selectOption("urgent");
  await text.fill("Urgent from the priority selector");
  await page.getByRole("button", {name: "Send message"}).click();
  await expect.poll(async () => (await (await request.get(`${mock}/test/last-message`)).json())?.priority).toBe("urgent");
});

test("Everyone adds every other member in one step", async ({page}) => {
  await defaultEveryone(page);
  await loadDemo(page);
  await clearDefaultRecipients(page);
  await chooseRecipient(page, {label: "Everyone in # global (5)"});
  await expect(page.locator(".recipient-chips li")).toHaveText(["Everyone in # global"]);
  await expect(page.getByRole("button", {name: "Add recipient", exact: true})).toHaveCount(0);
});

test("message actions remain ordered and contained in their row", async ({page}) => {
  await loadDemo(page);
  const message = row(page, "msg_079");
  await message.hover();
  const actions = message.locator(".actions-anchor");
  // With a pointer the four actions sit in the header; on touch they are the one overflow button.
  expect(await actions.locator("> button").evaluateAll((buttons) => buttons.map((button) => button.getAttribute("aria-label"))))
    .toEqual(await touchDevice(page) ? ["Message actions"] : ["Add reaction", "Reply", "Reply all", "Copy message"]);
  const rowBox = (await message.boundingBox())!;
  const actionsBox = (await actions.boundingBox())!;
  expect(actionsBox.x).toBeGreaterThanOrEqual(rowBox.x);
  expect(actionsBox.x + actionsBox.width).toBeLessThanOrEqual(rowBox.x + rowBox.width + 1);
});


test("an agent's actions: Message prefills the composer; Pause explains and confirms in a dialog", async ({page}) => {
  await loadDemo(page);
  await openPeople(page);
  const person = page.locator("#roster-panel .person").filter({hasText: "Claude 98d7fe32"});
  const more = person.getByRole("button", {name: "Actions for Claude 98d7fe32"});
  await person.hover();
  await more.click();
  await page.getByRole("menuitem", {name: "Pause room delivery"}).click();
  const dialog = page.getByRole("dialog", {name: "Pause room delivery for Claude 98d7fe32?"});
  await expect(dialog).toContainText("New messages are not delivered to it; they stay unread until you resume.");
  await expect(dialog.getByRole("button", {name: "Cancel"})).toBeFocused();
  await page.keyboard.press("Escape");
  await expect(dialog).toHaveCount(0);
  await more.click();
  await page.getByRole("menuitem", {name: "Message Claude 98d7fe32"}).click();
  await expect(page.locator(".recipient-chips li")).toHaveText(["Claude 98d7fe32"]);
  await expect(page.getByRole("textbox", {name: "Message"})).toBeFocused();
});

test("a refused member action names core's reason and can be dismissed", async ({page}) => {
  // R-51: an unlisted refusal uses shared text; the raw reason stays in the console.
  const consoleMessages: string[] = [];
  page.on("console", message => consoleMessages.push(message.text()));
  await page.route(url => /\/api\/v1\/workers\/mem_claude\/commands$/.test(url.pathname), route => {
    if(route.request().method()!=="POST")return route.continue();
    return route.fulfill({status:400,json:{error:{code:"invalid_request",message:"expected_revision is stale"}}});
  });
  await loadDemo(page);
  await openPeople(page);
  const person = page.locator("#roster-panel .person").filter({hasText: "Claude 98d7fe32"});
  await person.hover();
  await person.getByRole("button", {name: "Actions for Claude 98d7fe32"}).click();
  await page.getByRole("menuitem", {name: "Pause room delivery"}).click();
  // A4/R-51: one shared Alert remains dismissible through Cancel.
  const confirm = page.getByRole("dialog", {name: "Pause room delivery for Claude 98d7fe32?"});
  await confirm.getByRole("button", {name: "Pause room delivery"}).click();
  await expect(confirm.getByRole("alert")).toHaveCount(1);
  await expect(confirm.getByRole("alert")).toHaveText("The room didn't accept this. Check what you entered and try again.");
  await expect.poll(() => consoleMessages.join("\n")).toContain("expected_revision is stale");
  await expect(confirm.getByRole("button", {name: "Pause room delivery"})).toBeEnabled();
  await confirm.getByRole("button", {name: "Cancel"}).click();
  await expect(confirm).toHaveCount(0);
  await expect(person.getByRole("alert")).toHaveCount(0);
});

test("P6 R-30: a managed worker's mail Pause is available for every app", async ({page,request}) => {
  await loadDemo(page);
  await openPeople(page);
  const person = page.locator("#roster-panel .person").filter({hasText:"opencode-worker a1b2c3"});
  await person.hover();
  await person.getByRole("button",{name:"Actions for opencode-worker a1b2c3"}).click();
  const pause=page.getByRole("menuitem",{name:"Pause room delivery",exact:true});
  await expect(pause).not.toHaveAttribute("aria-disabled","true");
  await expect(page.getByRole("menuitem",{name:"Inspect binding",exact:true})).toHaveCount(0);
  await pause.click();
  const dialog=page.getByRole("dialog",{name:"Pause room delivery for opencode-worker a1b2c3?",exact:true});
  await expect(dialog).toBeVisible();
  await expect(dialog).toContainText("Work it is already doing is not stopped");
  expect((await(await request.get(`${mock}/test/worker-posts`)).json()).posts).toEqual([]);
  await dialog.getByRole("button",{name:"Pause room delivery",exact:true}).click();
  await expect(dialog).toHaveCount(0);
  expect((await(await request.get(`${mock}/test/worker-posts`)).json()).posts).toEqual([expect.objectContaining({member_id:"mem_worker1",kind:"pause",args:{}})]);
  await expect(person.locator(".person-badge")).toHaveText("Busy · messages paused");
  const snapshot = await (await request.get(`${mock}/test/snapshot`)).json();
  expect(snapshot.members.find((member:{id:string}) => member.id === "mem_worker1").worker).toMatchObject({state:"running",sub_state:"busy"});
});

test("the people panel shows a glance, and its card shows the session without diagnostics", async ({page}) => {
  await loadDemo(page);
  await openPeople(page);
  const claude = page.locator("#roster-panel .person").filter({hasText: "Claude 98d7fe32"});
  await expect(claude.locator(".person-badge")).toHaveText("Busy");
  for (const moved of ["claude-opus-5-5", "context", "subagents"]) await expect(claude).not.toContainText(moved);
  const card = await openMemberCard(page, claude);
  await expect(card).toContainText("claude-opus-5-5 · high");
  await expect(card).toContainText("38%");
  await expect(card.locator("dd", {hasText: /^2 running$/})).toBeVisible();
  for (const debug of ["from hooks", "Control", "Last observed"]) await expect(card).not.toContainText(debug);
  for (const debug of ["observed", "from hooks", "Kind", "Control", "Last observed"]) await expect(claude).not.toContainText(debug);
});

test("the bell turns notifications on, and a message to me in a hidden tab notifies", async ({page, request}) => {
  // Headless Chromium always reports notifications as denied, so the page
  // gets a recording stand-in for the browser API, and a switch for whether
  // the tab is visible.
  await page.addInitScript(() => {
    const shown: Array<{title: string; body?: string}> = [];
    (window as unknown as {shown: typeof shown}).shown = shown;
    class FakeNotification {
      static permission: NotificationPermission = "default";
      static async requestPermission() { FakeNotification.permission = "granted"; return "granted" as const; }
      onclick: (() => void) | null = null;
      constructor(title: string, options?: {body?: string}) { shown.push({title, body: options?.body}); }
      close() {}
    }
    Object.defineProperty(window, "Notification", {value: FakeNotification});
    let hidden = false;
    (window as unknown as {setHidden: (value: boolean) => void}).setHidden = (value) => { hidden = value; };
    Object.defineProperty(document, "visibilityState", {get: () => hidden ? "hidden" : "visible"});
  });
  await loadDemo(page);
  const bell = page.getByRole("button", {name: "Notifications", includeHidden: true});
  await expect(bell).toHaveAttribute("aria-pressed", "false");
  await togglePreference(page, "notifications");
  await expect(bell).toHaveAttribute("aria-pressed", "true");
  await expect(bell).toHaveAttribute("data-tooltip", "Notifications on");
  await page.evaluate(() => (window as unknown as {setHidden: (value: boolean) => void}).setHidden(true));
  await request.post(`${mock}/test/append-message`, {data: {id: "msg_notify", accepted_sequence: 81, sender_member_id: "mem_codex", channel_id: "chn_global",
    recipient_member_ids: ["human_self"], content: {format: "text/markdown", text: "Ready for review"}, priority: "normal", reply_to_message_id: null,
    created_at: "2026-10-12T10:40:00Z", read_state: [p5Receipt("human_self")]}});
  await expect.poll(() => page.evaluate(() => (window as unknown as {shown: Array<{title: string; body?: string}>}).shown))
    .toContainEqual({title: "Codex 01a0b89d", body: "Ready for review"});
});

for (const colorScheme of ["light", "dark"] as const) {
  test(`the reworked views have no axe violations in the ${colorScheme} theme`, async ({page}) => {
    await page.emulateMedia({colorScheme});
    await loadDemo(page);
    await clearDefaultRecipients(page);
    await chooseRecipient(page, {label: "Codex 01a0b89d"});
    const message = await reachMessage(page, "msg_079");
    await (await actionControl(page, message, "Copy text")).focus();
    await openPeople(page);
    const person = page.locator("#roster-panel .person").filter({hasText: "Claude 98d7fe32"});
    await person.hover();
    await person.getByRole("button", {name: /^Actions for/}).click();
    // Measure the opened view once the tooltip from the action click has finished closing.
    await expect(page.locator(".tooltip-layer[data-closing]")).toHaveCount(0);
    const results = await new AxeBuilder({page}).options({resultTypes: ["violations"]}).withTags(["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa"]).analyze();
    expect(results.violations).toEqual([]);
  });
}
