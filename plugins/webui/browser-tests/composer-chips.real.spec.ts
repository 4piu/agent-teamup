import {chooseRecipient, clearDefaultRecipients} from "./composer-helpers";
import {composerSelection, expectComposerText} from "./composer-editor-helpers";
import {expect, test, type Page, type TestInfo} from "./csp-test";
import {PolishRoom} from "./pagepolish-fixture";

const input = (page: Page) => page.getByRole("textbox", {name: "Message", exact: true});
const members = (page: Page) => page.getByRole("listbox", {name: "Members to mention", exact: true});
const chips = (page: Page) => input(page).locator(".mention-chip");
let room: PolishRoom;
const ids = new Map<string, string>();

test.beforeAll(async () => {
  room = new PolishRoom();
  await room.start();
  for (const name of ["PM", "Pat", "Bob", "Bob the Go Dev"]) ids.set(name, (await room.agent(name)).id);
});

test.afterAll(async () => { await room?.stop(); });

test.beforeEach(async ({page}) => {
  await room.pair(page);
  await expect(page.locator("#messages-heading")).toHaveText("# global");
  await clearDefaultRecipients(page);
  await chooseRecipient(page, {label: "PM"});
});

function span(start: number, name: string) {
  return {start, length: [...name].length + 1, kind: "member", id: ids.get(name)};
}

async function pickPM(page: Page, info: TestInfo, prefix = "Hi ") {
  const box = input(page);
  await box.pressSequentially(prefix + "@P");
  const option = members(page).getByRole("option", {name: /\bPM\b/});
  await expect(option).toBeVisible();
  if (info.project.name === "webkit-phone") await box.press("Tab");
  else if (info.project.name.endsWith("-phone")) await option.tap();
  else await option.click();
  await expectComposerText(box, prefix + "@PM ");
}

async function send(page: Page, info: TestInfo, label = "room-admission") {
  const answer = page.waitForResponse(response => response.request().method() === "POST" &&
    new URL(response.url()).pathname.endsWith("/api/v1/messages"));
  await page.getByRole("button", {name: "Send message", exact: true}).click();
  const response = await answer;
  const payload = response.request().postDataJSON();
  const body = await response.json();
  await info.attach(label, {body: JSON.stringify({payload, status: response.status(), body}), contentType: "application/json"});
  expect(response.status()).toBe(201);
  expect(body.message.content.text).toBe(payload.content.text);
  await expectComposerText(input(page), "");
  return {text: payload.content.text, mentions: payload.mentions ?? []};
}

async function checkCaret(page: Page, offset: number) {
  await expect.poll(() => composerSelection(input(page))).toEqual([offset, offset]);
}

test("a picker mention is a chip and sends one exact span", async ({page}, info) => {
  await pickPM(page, info);
  await input(page).pressSequentially(", hello");
  await expect(chips(page)).toHaveText(["@PM"]);
  expect(await send(page, info)).toEqual({text: "Hi @PM , hello", mentions: [span(3, "PM")]});
});

test("Tab directly after a selected mention cannot reopen the picker or duplicate a span", async ({page}, info) => {
  await pickPM(page, info);
  const box = input(page);
  const suffix = ", hope this message reaches you well.";
  await box.pressSequentially(suffix);
  for (const _ of " " + suffix) await box.press("ArrowLeft");
  await checkCaret(page, 6);
  await expect(members(page)).toHaveCount(0);
  await box.press("Tab");
  await expect(members(page)).toHaveCount(0);
  expect(await send(page, info)).toEqual({text: "Hi @PM " + suffix, mentions: [span(3, "PM")]});
});

test("navigation, deletion and selection treat a chip as one unit", async ({page}, info) => {
  const box = input(page);
  await pickPM(page, info);
  await box.press("ArrowLeft");
  await checkCaret(page, 6);
  await box.press("ArrowLeft");
  await checkCaret(page, 3);
  await box.press("ArrowRight");
  await checkCaret(page, 6);
  await box.press("Backspace");
  await expectComposerText(box, "Hi  ");
  await expect(chips(page)).toHaveCount(0);

  await box.fill("");
  await pickPM(page, info);
  await box.press("ArrowLeft");
  await box.press("ArrowLeft");
  await box.press("Delete");
  await expectComposerText(box, "Hi  ");

  await box.fill("");
  await pickPM(page, info);
  await box.pressSequentially("after");
  // Select from within the preceding ordinary text into the chip.
  await box.evaluate(element => {
    const chip = element.querySelector(".mention-chip");
    const walker = document.createTreeWalker(element, NodeFilter.SHOW_TEXT);
    const before = walker.nextNode();
    if (!chip?.firstChild || !before) throw new Error("The editor must render an inline chip and its preceding text");
    getSelection()!.setBaseAndExtent(before, 1, chip.firstChild, 1);
  });
  await box.press("x");
  await expectComposerText(box, "Hx after");
  await expect(chips(page)).toHaveCount(0);
  expect(await send(page, info)).toEqual({text: "Hx after", mentions: []});
});

async function observeClipboardPaste(box: ReturnType<typeof input>) {
  await box.evaluate(element => element.addEventListener("paste", event => {
    const {clipboardData} = event as ClipboardEvent;
    element.setAttribute("data-test-clipboard", clipboardData?.getData("text/plain") ?? "");
    element.setAttribute("data-test-clipboard-types", JSON.stringify(clipboardData?.types ?? []));
  }, {capture: true, once: true}));
}

async function expectPlainClipboard(box: ReturnType<typeof input>) {
  await expect(box).toHaveAttribute("data-test-clipboard", "@PM");
  const types = JSON.parse((await box.getAttribute("data-test-clipboard-types"))!);
  expect(types).toContain("text/plain");
  expect(types).not.toContain("text/html");
}

test("copying a chip gives plain text and paste adds no new span", async ({page}, info) => {
  const box = input(page);
  await pickPM(page, info);
  await box.press("ArrowLeft");
  await box.press("Shift+ArrowLeft");
  await expect.poll(() => page.evaluate(() => getSelection()?.toString())).toBe("@PM");
  await observeClipboardPaste(box);
  await box.press("ControlOrMeta+c");
  await box.press("End");
  await box.press("ControlOrMeta+v");
  await expectComposerText(box, "Hi @PM @PM");
  await expect(chips(page)).toHaveText(["@PM"]);
  expect(await send(page, info)).toEqual({text: "Hi @PM @PM", mentions: [span(3, "PM")]});
  await expectPlainClipboard(box);
});

test("typed exact names resolve on delimiters while partial names stay plain", async ({page}, info) => {
  const box = input(page);
  await box.fill("🚀 ");
  await box.pressSequentially("@PM @pm,@Pa");
  await expect(chips(page)).toHaveText(["@PM", "@PM"]);
  expect(await send(page, info)).toEqual({text: "🚀 @PM @PM,@Pa", mentions: [span(2, "PM"), span(6, "PM")]});
});

test("an exact prefix stays plain until the longer name is complete", async ({page}, info) => {
  const box = input(page);
  await box.pressSequentially("@Bob ");
  await expectComposerText(box, "@Bob ");
  await expect(chips(page)).toHaveCount(0);
  await box.pressSequentially("the Go Dev ");
  await expect(chips(page)).toHaveText(["@Bob the Go Dev"]);
  expect(await send(page, info)).toEqual({text: "@Bob the Go Dev ", mentions: [span(0, "Bob the Go Dev")]});
});

test("a reload restores the same two chips and outgoing draft", async ({page}, info) => {
  const draft = {text: "Hi @PM , ask @Pat.", mentions: [span(3, "PM"), span(13, "Pat")]};
  async function writeDraft() {
    await pickPM(page, info);
    await input(page).pressSequentially(", ask @Pat.");
    await expect(chips(page)).toHaveText(["@PM", "@Pat"]);
  }
  await writeDraft();
  expect(await send(page, info, "send-without-reload")).toEqual(draft);

  await writeDraft();
  await expect.poll(() => page.evaluate(value => Object.entries(localStorage).some(([key, raw]) => {
    if (!key.includes('"draft"')) return false;
    const stored = JSON.parse(raw);
    return stored.text === value.text && JSON.stringify(stored.mentions?.map((mention: {start: number; length: number; kind: string; id: string}) =>
      [mention.start, mention.length, mention.kind, mention.id])) ===
      JSON.stringify(value.mentions.map(mention => [mention.start, mention.length, mention.kind, mention.id]));
  }), draft)).toBe(true);
  await page.reload();
  await expectComposerText(input(page), draft.text);
  await expect(chips(page)).toHaveText(["@PM", "@Pat"]);
  expect(await send(page, info, "send-after-reload")).toEqual(draft);
});

test("rich paste and drop give plain text without creating mentions", async ({page}, info) => {
  const box = input(page);
  await box.focus();
  await box.evaluate(element => {
    const clipboardData = new DataTransfer();
    clipboardData.setData("text/plain", "@PM ");
    clipboardData.setData("text/html", "<b>@PM </b>");
    element.dispatchEvent(new ClipboardEvent("paste", {clipboardData, bubbles: true, cancelable: true}));
  });
  await expectComposerText(box, "@PM ");
  await expect(chips(page)).toHaveCount(0);
  await expect(box.locator("b, strong")).toHaveCount(0);

  await box.evaluate(element => {
    const source = document.createElement("div");
    source.id = "plain-drag-source";
    source.textContent = "Drag text into the message";
    source.draggable = true;
    source.addEventListener("dragstart", event => {
      event.dataTransfer!.setData("text/plain", "@Pat ");
      event.dataTransfer!.setData("text/html", "<i>@Pat </i>");
    });
    element.before(source);
  });
  const source = page.locator("#plain-drag-source");
  await source.dragTo(box);
  await source.evaluate(element => element.remove());
  await expectComposerText(box, "@PM @Pat ");
  await expect(chips(page)).toHaveCount(0);
  await expect(box.locator("i, em")).toHaveCount(0);
  expect(await send(page, info)).toEqual({text: "@PM @Pat ", mentions: []});
});

test("typing a delimiter after pasting an exact channel name makes a chip", async ({page}, info) => {
  const global = await room.operator(async handle => {
    const response = await room.coreCall<{channels: {id: string; name: string}[]}>("GET", "/v1/channels", undefined, handle);
    expect(response.status).toBe(200);
    const channel = response.body.channels.find(candidate => candidate.name === "global");
    if (!channel) throw new Error("The scratch room must contain its global channel");
    return channel;
  });

  const box = input(page);
  await box.evaluate(element => {
    const source = document.createElement("textarea");
    source.id = "paste-channel-source";
    source.value = "#global";
    element.before(source);
    source.select();
  });
  const source = page.locator("#paste-channel-source");
  await source.press("ControlOrMeta+c");
  await source.evaluate(element => element.remove());
  await box.press("ControlOrMeta+v");
  await expectComposerText(box, "#global");
  await expect(chips(page)).toHaveCount(0);
  await box.press(",");
  await expect(chips(page)).toHaveText(["#global"]);
  expect(await send(page, info)).toEqual({
    text: "#global,",
    mentions: [{start: 0, length: 7, kind: "channel", id: global.id}],
  });
});

test("undo restores the typed mention spelling and redo restores its chip", async ({page}, info) => {
  const box = input(page);
  await box.pressSequentially("Ask @pm,");
  await expect(chips(page)).toHaveText(["@PM"]);
  await box.press("ControlOrMeta+z");
  await expectComposerText(box, "Ask @pm,");
  await expect(chips(page)).toHaveCount(0);
  await box.press("ControlOrMeta+Shift+z");
  await expect(chips(page)).toHaveText(["@PM"]);
  expect(await send(page, info)).toEqual({text: "Ask @PM,", mentions: [span(4, "PM")]});
});

test("cutting a chip removes its span and pasting puts back only the label", async ({page}, info) => {
  const box = input(page);
  await pickPM(page, info);
  await box.press("ArrowLeft");
  await box.press("Shift+ArrowLeft");
  await expect.poll(() => page.evaluate(() => getSelection()?.toString())).toBe("@PM");
  await observeClipboardPaste(box);
  await box.press("ControlOrMeta+x");
  await expectComposerText(box, "Hi  ");
  await expect(chips(page)).toHaveCount(0);
  await box.press("ControlOrMeta+v");
  await expectComposerText(box, "Hi @PM ");
  await expect(chips(page)).toHaveCount(0);
  expect(await send(page, info)).toEqual({text: "Hi @PM ", mentions: []});
  await expectPlainClipboard(box);
});
