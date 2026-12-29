import type {Page} from "@playwright/test";
import type {RealBrowserRoom} from "./room-connection-real-fixture";
import {settings} from "./settings-and-pairing-helpers";
import {expect, navigation, openRoom, test} from "./shell-and-storage-fixture";
import {trustedBrowserRow} from "./trusted-browser-helpers";

const namedTitle = "Teamup Dev · Teamup";

async function incomingChannel(room: RealBrowserRoom, senderHandle: string) {
  const operator = await room.coreCall<{session_handle: string}>(
    "POST", "/v1/sessions/operator", {connector_protocol: 1, attach_human: true},
  );
  expect(operator.status).toBe(201);
  const handle = operator.body.session_handle;
  let recipient: string;
  let channel: string;
  try {
    const snapshot = await room.coreCall<{caller: {member_id: string}}>("GET", "/v1/snapshot", undefined, handle);
    expect(snapshot.status).toBe(200);
    recipient = snapshot.body.caller.member_id;
    const created = await room.coreCall<{id: string}>(
      "POST", "/v1/channels", {name: "incoming", description: "Incoming messages"},
      handle, {"Idempotency-Key": "incoming-channel"},
    );
    expect(created.status).toBe(201);
    channel = created.body.id;
  } finally {
    expect((await room.coreCall("DELETE", "/v1/session", undefined, handle)).status).toBe(204);
  }
  let sent = 0;
  return async (count: number) => {
    // The browser leaves this channel unopened until the case explicitly reads it.
    for (let index = 0; index < count; index++) {
      sent++;
      const admitted = await room.coreCall("POST", "/v1/messages", {
        channel_id: channel,
        recipient_member_ids: [recipient],
        priority: "normal",
        content: {format: "text/plain", text: `Incoming message ${sent}`},
        reply_to_message_id: null,
        selector_provenance: null,
      }, senderHandle, {"Idempotency-Key": `incoming-message-${sent}`});
      expect(admitted.status).toBe(201);
    }
  };
}

function nameRoom(room: RealBrowserRoom) {
  room.teamup("config", "set", "display_name", "Teamup Dev");
  room.teamup("config", "reload");
}

function unreadSummary(page: Page, total: number) {
  return page.waitForResponse(async response => {
    if (response.status() !== 200 || response.request().method() !== "GET" ||
      !/\/api\/v1\/members\/[^/]+\/unread$/.test(new URL(response.url()).pathname)) return false;
    return (await response.json() as {total: number}).total === total;
  }, {timeout: 8_000});
}

test("the named tab counts incoming messages and clears when they are read", async ({page, room, agent}) => {
  nameRoom(room);
  const send = await incomingChannel(room, agent.handle);
  const initial = unreadSummary(page, 0);
  await openRoom(page, room);
  await initial;
  await expect(page).toHaveTitle(namedTitle);

  const titleUpdated = unreadSummary(page, 3).then(() =>
    expect.soft(page, "the title updates within one second of the unread summary").toHaveTitle(`(3) ${namedTitle}`, {timeout: 1_000}),
  );
  await send(3);
  await titleUpdated;

  await navigation(page);
  await page.getByRole("button", {name: "For you", exact: true}).click();
  await page.getByRole("button", {name: "Mark all as read", exact: true}).click();
  const cleared = unreadSummary(page, 0);
  await page.getByRole("dialog", {name: "Mark 3 messages in 1 channel as read?", exact: true})
    .getByRole("button", {name: "Mark all as read", exact: true}).click();
  await cleared;
  await expect(page).toHaveTitle(namedTitle);
});

test("the named tab caps its count with 120 unread messages", async ({page, room, agent}) => {
  nameRoom(room);
  const send = await incomingChannel(room, agent.handle);
  await send(120);
  const loaded = unreadSummary(page, 120);
  await openRoom(page, room);
  await loaded;
  await expect(page).toHaveTitle(`(99+) ${namedTitle}`);
});

test("the unnamed room puts the count before Teamup", async ({page, room, agent}) => {
  const send = await incomingChannel(room, agent.handle);
  await send(2);
  const loaded = unreadSummary(page, 2);
  await openRoom(page, room);
  await loaded;
  await expect(page).toHaveTitle("(2) Teamup");
});

test("fresh pairing keeps its own title while messages are waiting", async ({page, room, agent}) => {
  nameRoom(room);
  const send = await incomingChannel(room, agent.handle);
  await send(3);

  await page.goto(room.launchURL);
  await expect(page.getByRole("textbox", {name: "Enter code", exact: true})).toBeVisible();
  await expect(page).toHaveTitle("Teamup room");
});

test("returning to pairing clears the count while messages are still unread", async ({page, room, agent}) => {
  nameRoom(room);
  const send = await incomingChannel(room, agent.handle);
  await send(3);
  const loaded = unreadSummary(page, 3);
  await openRoom(page, room);
  await loaded;
  await expect.soft(page).toHaveTitle(`(3) ${namedTitle}`, {timeout: 1_000});

  const panel = await settings(page);
  await panel.getByRole("tab", {name: "Access", exact: true}).click();
  await trustedBrowserRow(page, "Disposable browser")
    .getByRole("button", {name: "Revoke Disposable browser", exact: true}).click();
  await page.getByRole("dialog", {name: "Revoke Disposable browser?", exact: true})
    .getByRole("button", {name: "Revoke", exact: true}).click();
  await expect(page.getByRole("dialog", {name: "Browser connection", exact: true})).toBeVisible();
  await expect(page).toHaveTitle(namedTitle);
});
