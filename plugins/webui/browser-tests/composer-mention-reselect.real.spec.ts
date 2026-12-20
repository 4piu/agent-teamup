import {composerSelection, expectComposerText} from "./composer-editor-helpers";
import {chooseRecipient, clearDefaultRecipients} from "./composer-helpers";
import {expect, test, type Page, type TestInfo} from "./csp-test";
import {PolishRoom} from "./pagepolish-fixture";

const name = "PM";
const prefix = "Hi @PM";
const suffix = ", hope this message reaches you well.";
const messages = (url: URL) => url.pathname.endsWith("/api/v1/messages");
const input = (page: Page) => page.getByRole("textbox", {name: "Message", exact: true});
const picker = (page: Page) => page.getByRole("listbox", {name: "Members to mention", exact: true});
let room: PolishRoom;
let pmID: string;

test.beforeAll(async () => {
  room = new PolishRoom();
  await room.start();
  pmID = (await room.agent(name)).id;
});

test.afterAll(async () => { await room?.stop(); });

test.beforeEach(async ({page}) => {
  await room.pair(page);
  await expect(page.locator("#messages-heading")).toHaveText("# global");
  await clearDefaultRecipients(page);
  await chooseRecipient(page, {label: name});
});

function mention() {
  return {start: 3, length: 3, kind: "member", id: pmID};
}

async function pickPM(page: Page, info: TestInfo) {
  await input(page).pressSequentially(prefix);
  const option = picker(page).getByRole("option", {name: /\bPM\b/});
  await expect(option).toBeVisible();
  if (info.project.name.endsWith("phone") && info.project.use.browserName === "webkit") {
    await input(page).press("Tab");
  } else if (info.project.name.endsWith("phone")) {
    await option.tap();
  } else {
    await option.click();
  }
  await expectComposerText(input(page), prefix + " ");
}

async function send(page: Page, info: TestInfo) {
  const answer = page.waitForResponse(response => messages(new URL(response.url())) &&
    response.request().method() === "POST");
  await page.getByRole("button", {name: "Send message", exact: true}).click();
  const response = await answer;
  const request = response.request().postDataJSON();
  const body = await response.json();
  await info.attach("room-send", {
    body: JSON.stringify({request, status: response.status(), body}),
    contentType: "application/json",
  });
  return {request, status: response.status(), body};
}

test("reselecting a member in the composer sends one mention and the room admits it", async ({page}, info) => {
  const box = input(page);
  await pickPM(page, info);
  await box.pressSequentially(suffix);
  await expectComposerText(box, prefix + " " + suffix);

  for (const _ of " " + suffix) await box.press("ArrowLeft");
  await expect.poll(() => composerSelection(box)).toEqual([prefix.length, prefix.length]);
  await expect(picker(page)).toHaveCount(0);
  await box.press("Tab");
  await expect(picker(page)).toHaveCount(0);
  const draft = prefix + " " + suffix;
  await expectComposerText(box, draft);

  const {request, status, body} = await send(page, info);
  expect(request.content.text).toBe(draft);
  expect(request.mentions).toEqual([mention()]);
  expect(status).toBe(201);
  expect(body.message.mentions).toEqual([expect.objectContaining(mention())]);
  await expectComposerText(box, "");
  await expect(page.locator(`[data-message-id="${body.message.id}"]`)).toContainText(suffix);
});

test("the composer explains a room refusal for overlapping mentions", async ({page}, info) => {
  await pickPM(page, info);
  let composedMentions: unknown;
  await page.route(messages, async route => {
    if (route.request().method() !== "POST") {
      await route.fallback();
      return;
    }
    const payload = route.request().postDataJSON();
    composedMentions = payload.mentions;
    await route.continue({postData: {...payload, mentions: [...payload.mentions, ...payload.mentions]}});
  });

  const {status, body} = await send(page, info);
  expect(composedMentions).toEqual([mention()]);
  expect(status).toBe(400);
  expect(body.error).toMatchObject({
    code: "invalid_request",
    message: "invalid chat request: mention 2: spans must be sorted and must not overlap",
  });
  await expectComposerText(input(page), prefix + " ");
  await expect(page.locator(".composer").getByRole("alert")).toHaveText(
    "A mentioned person or channel left. Remove the mention.",
  );
});
