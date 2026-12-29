import {setChoiceByHit} from "./choice-hit";
import {expect, navigation, openRoom, test} from "./shell-and-storage-fixture";
import {settings} from "./settings-and-pairing-helpers";
import {trustedBrowserRow} from "./trusted-browser-helpers";

test("the page icon follows unread messages and the chosen accent, then resets on return to pairing", async ({page, room, agent}) => {
  const icon = page.locator('head link[rel="icon"]');
  const iconURLs = () => icon.evaluateAll(links => links.map(link => (link as HTMLLinkElement).href));
  const faviconURL = new URL("./favicon.png", room.launchURL).href;
  const pairingCode = page.getByRole("textbox", {name: "Enter code", exact: true});
  await page.goto(room.launchURL);
  await expect(pairingCode).toBeVisible();
  const beforePairing = await iconURLs();

  const snapshot = await openRoom(page, room);
  await expect(icon, "signed-in tab icon is a drawn PNG data URL").toHaveAttribute("href", /^data:image\/png;base64,/);
  await expect(icon).toHaveCount(1);
  const clearIcon = (await icon.getAttribute("href"))!;
  expect(beforePairing, "one static icon before pairing").toEqual([faviconURL]);

  const operator = await room.coreCall<{session_handle: string}>(
    "POST", "/v1/sessions/operator", {connector_protocol: 1, attach_human: true},
  );
  expect(operator.status).toBe(201);
  // An unopened channel keeps the deliveries unread until the browser marks them read.
  const channel = await room.coreCall<{id: string}>(
    "POST", "/v1/channels", {name: "incoming", description: "Incoming messages"},
    operator.body.session_handle, {"Idempotency-Key": "create-incoming-channel"},
  );
  expect(channel.status).toBe(201);
  expect((await room.coreCall("DELETE", "/v1/session", undefined, operator.body.session_handle)).status).toBe(204);

  const deliver = async (count: number) => {
    const sent = await room.coreCall("POST", "/v1/messages", {
      channel_id: channel.body.id,
      recipient_member_ids: [snapshot.caller.member_id],
      priority: "normal",
      content: {format: "text/plain", text: `Incoming message ${count}`},
      reply_to_message_id: null,
      selector_provenance: null,
    }, agent.handle, {"Idempotency-Key": `incoming-message-${count}`});
    expect(sent.status).toBe(201);
    await navigation(page);
    await expect(page.getByRole("button", {
      name: `Jump to first unread in # incoming: ${count} unread messages`, exact: true,
    })).toBeVisible();
  };

  await deliver(1);
  await expect(icon, "first unread delivery adds the dot").not.toHaveAttribute("href", clearIcon);
  await expect(icon).toHaveAttribute("href", /^data:image\/png;base64,/);
  await expect(icon).toHaveCount(1);
  const unreadIcon = (await icon.getAttribute("href"))!;
  await deliver(2);
  await expect(icon, "a second unread delivery keeps the same dot").toHaveAttribute("href", unreadIcon);
  await expect(icon).toHaveCount(1);

  await page.getByRole("button", {name: "For you", exact: true}).click();
  await page.getByRole("button", {name: "Mark all as read", exact: true}).click();
  await page.getByRole("dialog", {name: "Mark 2 messages in 1 channel as read?", exact: true})
    .getByRole("button", {name: "Mark all as read", exact: true}).click();
  await expect(icon, "reading the unread messages removes the dot").toHaveAttribute("href", clearIcon);
  await expect(icon).toHaveCount(1);

  const panel = await settings(page);
  const accent = panel.getByRole("radiogroup", {name: "Accent colour", exact: true});
  await expect(accent.getByRole("radio", {name: "Teal", exact: true})).toBeChecked();
  await setChoiceByHit(accent.getByRole("radio", {name: "Rose", exact: true}));
  await expect(icon, "changing the accent redraws the tab icon").not.toHaveAttribute("href", clearIcon);
  await expect(icon).toHaveAttribute("href", /^data:image\/png;base64,/);
  await expect(icon).toHaveCount(1);

  await panel.getByRole("tab", {name: "Access", exact: true}).click();
  await trustedBrowserRow(page, "Disposable browser")
    .getByRole("button", {name: "Revoke Disposable browser", exact: true}).click();
  await page.getByRole("dialog", {name: "Revoke Disposable browser?", exact: true})
    .getByRole("button", {name: "Revoke", exact: true}).click();
  await expect.poll(iconURLs, {message: "revoking this browser restores one static icon"}).toEqual([faviconURL]);
  await page.getByRole("link", {name: "Open project address", exact: true}).click();
  await expect(pairingCode).toBeVisible();
  await expect.poll(iconURLs, {message: "one static icon on return to pairing"}).toEqual([faviconURL]);

  for (const path of ["/favicon.png", "/apple-touch-icon.png"]) {
    const response = await page.request.get(new URL(path, room.launchURL).href);
    expect(response.status(), path).toBe(200);
    expect(response.headers()["content-type"], path).toBe("image/png");
  }
});
