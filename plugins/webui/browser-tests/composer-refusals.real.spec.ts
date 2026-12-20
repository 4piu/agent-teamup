import {expectComposerText} from "./composer-editor-helpers";
import {chooseRecipient, clearDefaultRecipients} from "./composer-helpers";
import {expect, test, type Page, type TestInfo} from "./csp-test";
import {AGENT, PolishRoom} from "./pagepolish-fixture";

const input = (page: Page) => page.getByRole("textbox", {name: "Message", exact: true});
const refusal = (page: Page) => page.locator(".composer").getByRole("alert");
const setting = 16 * 1024;
const ceiling = 1024 * 1024;
let room: PolishRoom;

test.beforeAll(async () => {
  test.setTimeout(120_000);
  room = new PolishRoom();
  await room.start();
  await room.agent(AGENT);
});

test.afterAll(async () => { await room?.stop(); });

test.beforeEach(async ({page}) => {
  await room.pair(page);
  await expect(page.locator("#messages-heading")).toHaveText("# global");
  await clearDefaultRecipients(page);
  await chooseRecipient(page, {label: AGENT});
});

async function sendRefusal(page: Page, info: TestInfo) {
  const answer = page.waitForResponse(response => response.request().method() === "POST" &&
    new URL(response.url()).pathname.endsWith("/api/v1/messages"));
  await page.getByRole("button", {name: "Send message", exact: true}).click();
  const response = await answer;
  const {error} = await response.json();
  await info.attach("room-refusal", {
    body: JSON.stringify({status: response.status(), error}),
    contentType: "application/json",
  });
  expect(response.status()).toBe(400);
  expect(error?.code).toBe("invalid_request");
  return {request: response.request(), error};
}

test("a restored draft names a deleted channel and explains how to fix the mention", async ({page}, info) => {
  const target = await room.operator(async handle => {
    const created = await room.coreCall<{id: string; revision: number}>(
      "POST", "/v1/channels", {name: "mention-target"}, handle, {"Idempotency-Key": "create-mention-target"},
    );
    expect(created.status).toBe(201);
    return created.body;
  });
  await input(page).fill("Please review #mention");
  await page.getByRole("listbox", {name: "Channels to mention", exact: true})
    .getByRole("option", {name: /#mention-target/}).click();
  const draft = "Please review #mention-target";
  await expectComposerText(input(page), draft + " ");
  await expect.poll(() => page.evaluate(id => Object.entries(localStorage).some(([key, raw]) =>
    key.includes('"draft"') && JSON.parse(raw).mentions.some(
      (mention: {kind: string; id: string}) => mention.kind === "channel" && mention.id === id,
    )), target.id), {message: "the browser saved the draft with the selected channel mention"}).toBe(true);

  await room.operator(async handle => {
    const deleted = await room.coreCall(
      "POST", `/v1/channels/${target.id}:delete`, {expected_revision: target.revision}, handle,
    );
    expect(deleted.status).toBe(200);
  });
  await page.reload();
  await expectComposerText(input(page), draft + " ");
  const {request, error} = await sendRefusal(page, info);
  expect(request.postDataJSON().mentions).toEqual([{start: 14, length: 15, kind: "channel", id: target.id}]);
  expect(error.message).toMatch(/^invalid chat request: mention 1 .* names no existing channel$/);
  await expectComposerText(input(page), draft + " ");
  await expect(refusal(page)).toHaveText("A mentioned person or channel left. Remove the mention.");
});

test("the composer explains a file media type refused by the room", async ({page}, info) => {
  await input(page).fill("A file for review");
  const mimeType = "application/~custom";
  await page.getByLabel("Choose attachments", {exact: true}).setInputFiles({
    name: "sample.txt", mimeType, buffer: Buffer.from("sample file"),
  });
  const {request, error} = await sendRefusal(page, info);
  expect(request.headers()["content-type"]).toMatch(/^multipart\/form-data;/);
  expect(error.message).toMatch(/^invalid chat request: attachment media type/);
  expect(error.message).toContain(`"${mimeType}"`);
  await expect(refusal(page)).toHaveText("This file's name or type isn't accepted. Rename it and try again.");
});

for (const [boundary, size] of [["room content ceiling", ceiling + 1], ["configured message limit", setting + 1]] as const) {
  test(`one byte over the ${boundary} shows the configured limit`, async ({page}, info) => {
    // ASCII makes the decoded text length exactly the requested byte count.
    await input(page).fill("x".repeat(size));
    const {request, error} = await sendRefusal(page, info);
    expect(Buffer.byteLength(request.postDataJSON().content.text)).toBe(size);
    await expect(refusal(page)).toHaveText("This is over the 16 KB limit.");
    expect(error.details).toMatchObject({setting: "max_message_bytes", limit: setting, size});
  });
}
