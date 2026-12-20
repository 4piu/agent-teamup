import {openPaired} from "./auth-helpers";
import AxeBuilder from "./axe";
import {expect, test, type APIRequestContext, type Page} from "./csp-test";
import {chooseRecipient,clearDefaultRecipients} from "./composer-helpers";
import {reachMessage} from "./conversation-window";
import {demoRoom} from "./demo-room.mjs";
const mock = `http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}`;
const payload = '  λ & <tag> "quoted" \\path\t\n\n';
const markdown = `Prose before.\n\n\`\`\`txt\n${payload}\`\`\`\n\nOther prose.\n\n\`\`\`js\nsecond();\n\`\`\`\n\n    indented & code\n`;
async function append(request: APIRequestContext, text = markdown) {
  await request.post(`${mock}/test/append-message`, {data: {id: "polish_message", accepted_sequence: 201, sender_member_id: "mem_codex", channel_id: "chn_global", recipient_member_ids: ["human_self"], content: {format: "text/markdown", text}, priority: "normal", reply_to_message_id: null, created_at: "2026-10-15T01:00:00Z", read_state: []}});
}
async function clearHistory(request: APIRequestContext) {
  const {inbox} = demoRoom();
  await expect(await request.post(`${mock}/test/mailbox`, {data: {
    history: [],
    inbox: {...inbox, messages: [], unseen_total: 0, unseen_urgent: 0},
  }})).toBeOK();
}
async function load(page: Page, messageID?: string) {
  await openPaired(page);
  await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
  if (messageID) await reachMessage(page, messageID);
}
const row = (page: Page) => page.locator('[data-message-id="polish_message"]');
test.beforeEach(async ({request}) => {await request.post(`${mock}/test/reset`); await request.post(`${mock}/test/seed-demo`);});
test.afterAll(async ({request}) => {await request.post(`${mock}/test/reset`);});

test("each code block copies only its exact payload through the real clipboard", async ({page, context, request}) => {
  await context.grantPermissions(["clipboard-read", "clipboard-write"]);
  await append(request); await load(page, "polish_message");
  const message = row(page), buttons = message.getByRole("button", {name: "Copy code", exact: true});
  await expect(buttons).toHaveCount(3);
  for (const [index, text] of [payload, "second();\n", "indented & code\n"].entries()) {
    await buttons.nth(index).focus(); await page.keyboard.press("Enter");
    await expect(message.locator(".code-copy-status").nth(index)).toHaveText("Code copied.");
    expect(await page.evaluate(() => navigator.clipboard.readText())).toBe(text);
    await expect(buttons.nth(index)).toBeFocused();
  }
  const original = await buttons.first().elementHandle();
  await page.getByRole("textbox", {name: "Message", exact: true}).fill("draft rerender");
  expect(await original!.evaluate(element => element.isConnected)).toBe(true);
});

test("denied code copy is compact, explicit and never retries itself (recording stub)", async ({page, request}) => {
  await page.addInitScript(() => {Object.defineProperty(navigator, "clipboard", {value: {writeText: async (text: string) => {const state = window as unknown as {copyCalls: string[]}; (state.copyCalls ??= []).push(text); throw new DOMException("Denied", "NotAllowedError");}}});});
  await append(request); await load(page, "polish_message");
  const snippet = row(page).locator(".code-snippet").first(), button = snippet.getByRole("button", {name: "Copy code"});
  await button.focus(); await page.keyboard.press("Enter");
  await expect(snippet.getByRole("status")).toHaveText("Copy failed.");
  expect(await page.evaluate(() => (window as unknown as {copyCalls:string[]}).copyCalls)).toEqual([payload]);
  await page.getByRole("textbox", {name: "Message", exact: true}).fill("unrelated rerender");
  expect(await page.evaluate(() => (window as unknown as {copyCalls:string[]}).copyCalls)).toEqual([payload]);
  await button.click();
  await expect.poll(() => page.evaluate(() => (window as unknown as {copyCalls:string[]}).copyCalls.length)).toBe(2);
});

for (const latestSuccess of [true, false]) {
  test(`latest code-copy ${latestSuccess ? "success" : "failure"} survives stale completion (controlled recording stub)`, async ({page, request}) => {
    await page.addInitScript(() => {
      const state = window as unknown as {copyRequests: Array<{text: string; resolve: () => void; reject: (error: Error) => void}>};
      state.copyRequests = [];
      Object.defineProperty(navigator, "clipboard", {value: {writeText: (text: string) => new Promise<void>((resolve, reject) => state.copyRequests.push({text, resolve, reject}))}});
    });
    await append(request); await load(page, "polish_message");
    const snippets = row(page).locator(".code-snippet"), first = snippets.first(), second = snippets.nth(1);
    const button = first.getByRole("button", {name: "Copy code", exact: true});
    const other = second.getByRole("button", {name: "Copy code", exact: true});
    const identity = await button.elementHandle();
    await button.focus(); await page.keyboard.press("Enter"); await page.keyboard.press("Enter");
    await expect(button).toBeFocused(); await expect(button).toBeEnabled();
    await other.focus(); await page.keyboard.press("Enter");
    expect(await page.evaluate(() => (window as unknown as {copyRequests: Array<{text: string}>}).copyRequests.map(item => item.text))).toEqual([payload, payload, "second();\n"]);
    const settle = async (index: number, success: boolean) => {
      await page.evaluate(async ({index, success}) => {
        const pending = (window as unknown as {copyRequests: Array<{resolve: () => void; reject: (error: Error) => void}>}).copyRequests[index];
        if (success) pending.resolve(); else pending.reject(new DOMException("Controlled denial", "NotAllowedError"));
        // Drain the write's await continuation, rather than guessing a delay.
        await Promise.resolve(); await Promise.resolve();
      }, {index, success});
    };
    await settle(2, true);
    await expect(second.getByRole("status")).toHaveText("Code copied.");
    await expect(first.getByRole("status")).toHaveText("");
    await settle(1, latestSuccess);
    const expected = latestSuccess ? "Code copied." : "Copy failed.";
    await expect(first.getByRole("status")).toHaveText(expected);
    await settle(0, !latestSuccess);
    await expect(first.getByRole("status")).toHaveText(expected);
    await expect(second.getByRole("status")).toHaveText("Code copied.");
    await expect(other).toBeFocused();
    expect(await identity!.evaluate(element => element.isConnected)).toBe(true);
    expect(await page.evaluate(() => (window as unknown as {copyRequests: unknown[]}).copyRequests.length)).toBe(3);
    // A new explicit activation can update the status after either outcome.
    await button.focus(); await page.keyboard.press("Enter"); await settle(3, true);
    await expect(first.getByRole("status")).toHaveText("Code copied."); await expect(button).toBeFocused();
  });
}

for (const success of [true, false]) {
  test(`unmounted snippet ignores pending copy ${success ? "success" : "failure"} (controlled recording stub)`, async ({page, request}) => {
    await page.addInitScript(() => {
      const state = window as unknown as {pendingCopy: {resolve: () => void; reject: (error: Error) => void}; copyCalls: string[]};
      state.copyCalls = [];
      Object.defineProperty(navigator, "clipboard", {value: {writeText: (text: string) => {
        state.copyCalls.push(text);
        return new Promise<void>((resolve, reject) => {state.pendingCopy = {resolve, reject};});
      }}});
    });
    await append(request); await load(page, "polish_message");
    const snippet = row(page).locator(".code-snippet").first();
    const status = await snippet.getByRole("status").elementHandle();
    const button = snippet.getByRole("button", {name: "Copy code", exact: true});
    await button.focus(); await page.keyboard.press("Enter");
    const select = async (name: string) => {
      if (page.viewportSize()!.width < 600) await page.getByRole("button", {name: "Channels", exact: true}).click();
      await page.locator(".channel-button").filter({hasText: `# ${name}`}).click();
      await expect(page.locator("#messages-heading")).toHaveText(`# ${name}`);
    };
    await select("ops"); await expect(row(page)).toHaveCount(0);
    expect(await status!.evaluate(element => element.isConnected)).toBe(false);
    await page.evaluate(async success => {
      const pending = (window as unknown as {pendingCopy: {resolve: () => void; reject: (error: Error) => void}}).pendingCopy;
      if (success) pending.resolve(); else pending.reject(new DOMException("Controlled denial", "NotAllowedError"));
      await Promise.resolve(); await Promise.resolve();
    }, success);
    expect(await status!.evaluate(element => element.textContent)).toBe("");
    await select("global");
    await expect(row(page).locator(".code-copy-status").first()).toHaveText("");
    expect(await page.evaluate(() => (window as unknown as {copyCalls: string[]}).copyCalls)).toEqual([payload]);
  });
}

test("styled plus supports real keyboard selection, dismissal and stable composer geometry", async ({page}, info) => {
  test.skip(info.project.name !== "desktop", "desktop keyboard sequence; touch checked separately");
  await page.setViewportSize({width: 1440, height: 900});
  await load(page); await clearDefaultRecipients(page);
  const rowGaps: Array<{width: number; above: number; below: number}> = [];
  for (const width of [1440, 900]) {
    await page.setViewportSize({width, height: 900});
    rowGaps.push({width, ...await page.locator(".composer").evaluate((composer) => {
      // Measure the visible outlines: the divider's inner edge to the Priority
      // select, then the Priority select to the message box's border.
      const priority = composer.querySelector<HTMLElement>(".priority-field select")!.getBoundingClientRect();
      const box = composer.querySelector<HTMLElement>(".composer-box #composer-text")!.getBoundingClientRect();
      const outer = composer.getBoundingClientRect();
      const borderTop = parseFloat(getComputedStyle(composer).borderTopWidth);
      return {above: priority.top - outer.top - borderTop, below: box.top - priority.bottom};
    })});
  }
  for (const gaps of rowGaps) expect(
    Math.abs(gaps.above - gaps.below),
    `${gaps.width}px equal visible space above and below the To / Priority row (${gaps.above}px / ${gaps.below}px)`,
  ).toBeLessThanOrEqual(1);
  const picker = page.getByRole("button", {name: "Add recipient", exact: true});
  await expect(picker).toHaveAttribute("aria-haspopup", "dialog");
  const before = await page.locator(".composer").boundingBox();
  await picker.focus(); await page.keyboard.press("Enter"); await page.keyboard.press("Escape");
  await expect(picker).toBeFocused();
  const after = await page.locator(".composer").boundingBox(); expect(after).toEqual(before);
  // Search explicitly, then choose the actual button with the keyboard.
  await page.keyboard.press("Enter");
  await expect(page.getByRole("dialog", {name:"Add recipient",exact:true})).toBeVisible();
  await page.getByRole("textbox", {name:"Find recipient",exact:true}).fill("Reviewer");
  await page.keyboard.press("Tab"); await page.keyboard.press("Enter");
  await expect(page.getByRole("dialog", {name:"Add recipient",exact:true})).toHaveCount(0);
  await expect(page.locator(".recipient-chips li")).toHaveText(["Reviewer"]);
  await expect(picker).toBeFocused();
  await page.keyboard.press("Tab"); await expect(page.getByRole("button",{name:"Remove Reviewer",exact:true})).toBeFocused();
  await page.keyboard.press("Tab"); await expect(page.getByRole("combobox", {name: "Priority"})).toBeFocused();
  await page.keyboard.press("Shift+Tab"); await expect(page.getByRole("button",{name:"Remove Reviewer",exact:true})).toBeFocused();
  await page.keyboard.press("Shift+Tab"); await expect(picker).toBeFocused();
  await picker.click(); await page.keyboard.press("Escape");
  await expect(picker).toBeFocused();
  await picker.click(); await page.getByRole("textbox", {name:"Message",exact:true}).click();
  await expect(page.getByRole("textbox", {name:"Message",exact:true})).toBeFocused();
  await expect(page.locator(".recipient-chips li")).toHaveText(["Reviewer"]);
});

test("touch opens and dismisses the styled plus without resizing the composer", async ({page}, info) => {
  test.skip(info.project.name !== "phone", "touch project picker interaction");
  await load(page); await clearDefaultRecipients(page);
  const picker = page.getByRole("button", {name: "Add recipient", exact: true});
  const before = await page.locator(".composer").boundingBox();
  await picker.tap();
  await expect(page.getByRole("dialog", {name:"Add recipient",exact:true})).toBeVisible();
  expect(await page.locator(".composer").boundingBox()).toEqual(before);
  await page.keyboard.press("Escape");
  await expect(page.getByRole("dialog", {name:"Add recipient",exact:true})).toHaveCount(0);
  await expect(picker).toBeFocused();
  await picker.tap();
  await page.getByRole("textbox", {name: "Message", exact: true}).tap();
  await expect(page.getByRole("dialog", {name:"Add recipient",exact:true})).toHaveCount(0);
  await expect(page.getByRole("textbox", {name: "Message", exact: true})).toBeFocused();
  await expect(page.locator(".recipient-chips li")).toHaveCount(0);
});

for (const theme of ["light", "dark"] as const) {
  test(`320px ${theme}: long and many name pills, plus and code controls stay bounded`, async ({page, request}, info) => {
    await page.setViewportSize({width:320,height:700});
    await page.addInitScript(value => localStorage.setItem('teamup.webui.v1:["prj_browser_test","/test-launch/","theme"]', JSON.stringify(value)), theme);
    const snapshot = await (await request.get(`${mock}/test/snapshot`)).json();
    const longName = "LongRecipient".repeat(12);
    for (const members of [snapshot.members, snapshot.live.members]) members.find(member => member.id === "mem_codex").display_name = longName;
    for(let i=0;i<8;i++) {
      const member = {...snapshot.members.find(member => member.id === "human_peer"), id:`extra_${i}`,display_name:`Person ${i}`};
      snapshot.members.push(member); snapshot.live.members.push({...member});
    }
    await request.post(`${mock}/test/snapshot`,{data:snapshot});
    await clearHistory(request);
    await append(request); await load(page); await clearDefaultRecipients(page);
    const picker = page.getByRole("button",{name:"Add recipient",exact:true});
    await chooseRecipient(page, "mem_codex");
    for(let i=0;i<6;i++)await chooseRecipient(page, `extra_${i}`);
    await expect(page.locator(".recipient-chips li")).toHaveCount(7);
    await picker.click();await expect(page.getByRole("dialog",{name:"Add recipient",exact:true}).locator('[data-recipient-id="mem_codex"]')).toHaveCount(0);await page.keyboard.press("Escape");
    await expect(page.getByRole("button",{name:`Remove ${longName}`,exact:true})).toBeVisible();
    const box = (await picker.boundingBox())!;expect(box.width).toBe(44);expect(box.height).toBe(44);
    expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(true);
    const strip=page.locator(".recipient-chips");
    expect(await strip.evaluate(el=>el.scrollWidth>el.clientWidth)).toBe(true);
    const ys=await strip.locator("li").evaluateAll(els=>els.map(el=>el.getBoundingClientRect().y));
    expect(Math.max(...ys)-Math.min(...ys)).toBeLessThanOrEqual(1);
    await page.getByRole("button",{name:`Remove ${longName}`,exact:true}).scrollIntoViewIfNeeded();
    await page.getByRole("button",{name:`Remove ${longName}`,exact:true}).click();
    await picker.click();await expect(page.getByRole("dialog",{name:"Add recipient",exact:true}).locator('[data-recipient-id="mem_codex"]')).toHaveCount(1);await page.keyboard.press("Escape");
    const code = row(page).getByRole("button",{name:"Copy code"}).first();await code.focus();
    await expect(code).toBeFocused();await expect(code).toBeInViewport();
    const violations = (await new AxeBuilder({page}).options({resultTypes: ["violations"]}).include(".composer").include('[data-message-id="polish_message"]').analyze()).violations;
    expect(violations).toEqual([]);

  });
}

test("overflowing code scrolls with the keyboard inside its named group", async ({page, request}) => {
  await page.setViewportSize({width:320,height:700});
  await clearHistory(request);
  await append(request, "```txt\n" + "wide_code_".repeat(50) + "\n```\n");
  await load(page);
  const code = row(page).getByRole("group", {name: "Code block", exact: true});
  await code.focus(); await expect(code).toBeFocused();
  const before = await code.evaluate(element => ({left:element.scrollLeft,width:element.clientWidth,content:element.scrollWidth}));
  expect(before.content).toBeGreaterThan(before.width);
  await page.keyboard.press("ArrowRight");
  await expect.poll(() => code.evaluate(element => element.scrollLeft)).toBeGreaterThan(before.left);
  await expect(code).toBeFocused();
  expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(true);
});

test("fold continuation is before attachments and receipts and preserves the reading anchor", async ({page, request}) => {
  const text = Array.from({length:30},(_,i)=>`Paragraph ${i} with full text.`).join("\n\n");
  await clearHistory(request);
  await load(page);
  // Send a real mock attachment so the received row uses the existing file component.
  await page.getByRole("textbox",{name:"Message",exact:true}).fill(text);
  await page.getByLabel("Choose attachments",{exact:true}).setInputFiles({name:"fold.log",mimeType:"text/plain",buffer:Buffer.from("fold attachment")});
  const admitted = page.waitForResponse(response =>
    new URL(response.url()).pathname.endsWith("/api/v1/messages") && response.request().method() === "POST");
  await page.getByRole("button",{name:"Send message",exact:true}).click();
  const response = await admitted;
  expect(response.status()).toBe(201);
  expect((await response.json()).message.id).toBe("msg_upload_1");
  const message=page.locator('[data-message-id="msg_upload_1"]');
  await expect(message).toBeVisible();await message.evaluate(element=>element.scrollIntoView({block:"start"}));
  const toggle=message.getByRole("button",{name:"Show more",exact:true});
  const order=await toggle.evaluate(element=>({bodyBefore:Boolean(element.previousElementSibling?.classList.contains("message-body")),attachmentAfter:Boolean(element.compareDocumentPosition(element.parentElement!.querySelector(".attachment-item")!)&Node.DOCUMENT_POSITION_FOLLOWING)}));
  expect(order).toEqual({bodyBefore:true,attachmentAfter:true});
  // The page may follow the sent row to the bottom for a few frames after the person's scrollIntoView: read both boxes in one frame, once the scroller has settled.
  await expect.poll(() => page.locator("#message-scroller").evaluate(async el => { const t = el.scrollTop; await new Promise(r => setTimeout(r, 300)); return el.scrollTop === t; }), {message: "the scroller settles"}).toBe(true);
  const placed = await message.evaluate(el => {
    const content = el.querySelector(".message-content")!.getBoundingClientRect(), button = [...el.querySelectorAll("button")].find(item => item.textContent === "Show more")!.getBoundingClientRect();
    return {bodyBottom: content.y + content.height, toggleTop: button.y};
  });
  expect(placed.toggleTop).toBeGreaterThanOrEqual(placed.bodyBottom - 1);
  const top=(await message.locator("header").boundingBox())!.y;
  await toggle.focus();await page.keyboard.press("Enter");
  await expect(message.locator("article")).toBeFocused();
  await expect(message.locator(".message-content")).toHaveText(text);
  expect(Math.abs((await message.locator("header").boundingBox())!.y-top)).toBeLessThan(2);
  await expect(message.getByRole("button",{name:"fold.log",exact:true})).toBeVisible();
  const less=message.getByRole("button",{name:"Show less",exact:true});await less.focus();await page.keyboard.press("Enter");
  await expect(message.getByRole("button",{name:"Show more",exact:true})).toBeFocused();
});
