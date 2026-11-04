import {expect, test} from "@playwright/test";
import {openPaired, expectPageConnected} from "./auth-helpers";
import {receiptList} from "./message-actions";

// REPLYFROM A-8 / R-7. Wire-shaped A-1 state after its deadline; desktop and
// phone. A-1's real-server case proves that only B enters reminded state.
const mock = `http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}`;
test("REPLYFROM A-8 only the owing recipient has an Overdue row", async ({page, request}) => {
  expect((await request.post(`${mock}/test/reset`)).ok()).toBe(true);
  expect((await request.post(`${mock}/test/seed-demo`)).ok()).toBe(true);
  try {
    const snapshot = await (await request.get(`${mock}/test/snapshot`)).json();
    const template = snapshot.members.find((m: {id: string}) => m.id === "mem_codex");
    const recipients = ["mem_replyfrom_b", "mem_replyfrom_c", "mem_replyfrom_d"];
    const members = recipients.map((id, i) => ({...template, id, display_name: `Replyfrom ${["B", "C", "D"][i]}`, membership: "active"}));
    snapshot.members.push(...members); snapshot.live.members.push(...members);
    snapshot.channels = snapshot.channels.map((channel: object) => ({...channel, kind: "room"}));
    snapshot.through_sequence = 200;
    expect((await request.post(`${mock}/test/snapshot`, {data: snapshot})).ok()).toBe(true);
    const at = "2026-11-01T04:00:00Z";
    const message = {id: "msg_replyfrom_page", accepted_sequence: 200, sender_member_id: "human_self", channel_id: "chn_global",
      recipient_member_ids: recipients, content: {format: "text/plain", text: "Replyfrom: B owes, C and D are copied."}, priority: "normal",
      reply_to_message_id: null, regarding_message_id: null, created_at: at, reply_by: "2026-11-01T04:00:02Z",
      attachments: [], question_batch: null, read_state: recipients.map((member_id, i) => ({member_id, seen_at: at,
        owes_reply: i === 0, reply_state: i === 0 ? "reminded" : null, replied_at: null}))};
    expect((await request.post(`${mock}/test/mailbox`, {data: {history: [message], inbox: {messages: [], has_more: false,
      next_after_sequence: 200, unseen_total: 0, unseen_urgent: 0}}})).ok()).toBe(true);
    await openPaired(page); await expectPageConnected(page);
    const row = page.locator(`#message-scroller li[data-message-id="${message.id}"]`);
    const list = await receiptList(page, row);
    await expect(list.locator(".receipt-name")).toHaveText(["Replyfrom B", "Replyfrom C", "Replyfrom D"]);
    for (let i = 0; i < 3; i++) {
      await expect(list.locator("li").nth(i).getByText("Overdue", {exact: true})).toHaveCount(i === 0 ? 1 : 0);
    }
  } finally { expect((await request.post(`${mock}/test/reset`)).ok()).toBe(true); }
});
