import {expectComposerText} from "./composer-editor-helpers";
import {expect, test} from "./csp-test";
import {expectPageConnected, openPaired} from "./auth-helpers";
import {chooseRecipient, clearDefaultRecipients} from "./composer-helpers";
import {messageAction} from "./message-actions";
import type {Message, RoomSnapshot} from "../frontend/src/types";

const mock = `http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}`;

test("Reply on your own message keeps the only agent's pill", async ({page, request}) => {
  await request.post(`${mock}/test/reset`);
  await request.post(`${mock}/test/seed-demo`);
  await request.post(`${mock}/test/persist-sends`, {data: {on: true}});
  const room: RoomSnapshot = await (await request.get(`${mock}/test/snapshot`)).json();
  room.members = room.members.filter(member => ["human_self", "mem_claude"].includes(member.id));
  room.live.members = structuredClone(room.members);
  room.cohorts = [{channel_id: "chn_ops", member_ids: ["mem_claude"]}];
  room.through_sequence++;
  expect(room.members.filter(member => member.kind === "human")).toHaveLength(1);
  expect(room.members.filter(member => member.kind === "agent")).toHaveLength(1);
  const agent = room.members.find(member => member.id === "mem_claude")!;
  expect((await request.post(`${mock}/test/snapshot`, {data: room})).ok()).toBe(true);

  await openPaired(page);
  await expectPageConnected(page);
  if (page.viewportSize()!.width < 600) await page.getByRole("button", {name: "Channels", exact: true}).click();
  await page.locator(".channel-button").filter({hasText: /^# ops$/}).click();
  await expect(page.locator("#messages-heading")).toHaveText("# ops");
  await expect(page.locator(".recipient-chips li > span")).toHaveText([agent.display_name]);
  await expect(page.getByRole("button", {name: `Remove ${agent.display_name}`, exact: true})).toBeVisible();
  await clearDefaultRecipients(page);
  await chooseRecipient(page, agent.id);
  await expect(page.locator(".recipient-chips li > span")).toHaveText([agent.display_name]);
  await page.getByRole("textbox", {name: "Message", exact: true}).fill("reply-own: this message goes to the sole agent");
  await page.getByRole("button", {name: "Send message", exact: true}).click();
  await expect.poll(async () => (await (await request.get(`${mock}/test/last-message`)).json())?.content.text)
    .toBe("reply-own: this message goes to the sole agent");
  const sent: Message = await (await request.get(`${mock}/test/last-message`)).json();
  expect(sent.channel_id).toBe("chn_ops");
  expect(sent.recipient_member_ids).toEqual([agent.id]);
  // last-message records admission input; find the actual message in the page.
  const row = page.locator("[data-message-id]").filter({hasText: sent.content.text});
  await expect(row).toHaveCount(1);
  await messageAction(page, row, "Reply");
  await expect(page.locator(".composer-reply")).toContainText(sent.content.text);
  await expect(page.locator(".recipient-chips li > span")).toHaveText([agent.display_name]);
  await expect(page.getByRole("button", {name: "Remove everyone in # ops", exact: true})).toHaveCount(0);
  await page.getByRole("button", {name: "Cancel reply", exact: true}).click();
  await expect(page.locator(".composer-reply")).toHaveCount(0);
  await expect(page.locator(".recipient-chips li > span")).toHaveText([agent.display_name]);
  const input = page.getByRole("textbox", {name: "Message", exact: true});
  await input.fill("Keep this one-member draft");
  for (const channel of ["global", "ops"]) {
    if (page.viewportSize()!.width < 600) await page.getByRole("button", {name: "Channels", exact: true}).click();
    await page.locator(".channel-button").filter({hasText: new RegExp(`^# ${channel}$`)}).click();
    await expect(page.locator("#messages-heading")).toHaveText(`# ${channel}`);
  }
  await expectComposerText(input, "Keep this one-member draft");
  await expect(page.locator(".recipient-chips li > span")).toHaveText([agent.display_name]);
  await clearDefaultRecipients(page);
  await page.getByRole("button", {name: "Add recipient", exact: true}).click();
  const picker = page.getByRole("dialog", {name: "Add recipient", exact: true});
  await expect(picker.locator('[data-recipient-id="*"]')).toHaveCount(0);
  await expect(picker.locator(`[data-recipient-id="${agent.id}"]`)).toHaveText(agent.display_name);
  await picker.locator(`[data-recipient-id="${agent.id}"]`).click();
  await expect(page.locator(".recipient-chips li > span")).toHaveText([agent.display_name]);
});
