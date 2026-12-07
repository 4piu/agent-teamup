import {openPaired, expectPageConnected} from "./auth-helpers";
import {type APIRequestContext, type Page} from "./csp-test";
import {expectWindowCount} from "./conversation-window";
import {replyReceipt} from "./receipt-fixture";

const mock = `http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}`;

export function message(sequence: number, patch: Record<string, unknown> = {}) {
  return {
    id: `VIRTUAL_HISTORY_message_${sequence}`, accepted_sequence: sequence, sender_member_id: "human_peer", channel_id: "chn_global",
    recipient_member_ids: ["human_self"], content: {format: "text/plain", text: `virtual-history history message ${sequence}`},
    priority: "normal", reply_to_message_id: null, created_at: new Date(Date.UTC(2026, 10, 30, 12, 0, sequence)).toISOString(),
    read_state: [replyReceipt("human_self", "2026-11-30T12:00:00Z")], attachments: [], ...patch
  };
}

export async function openHistory(page: Page, request: APIRequestContext, history: ReturnType<typeof message>[]) {
  await request.post(`${mock}/test/reset`);
  await request.post(`${mock}/test/seed-demo`);
  const count = history.length;
  await request.post(`${mock}/test/mailbox`, {data: {history, inbox: {messages: [], has_more: false, next_after_sequence: count, unseen_total: 0, unseen_urgent: 0}}});
  const snapshot = await (await request.get(`${mock}/test/snapshot`)).json();
  await request.post(`${mock}/test/snapshot?notify=0`, {data: {...snapshot, through_sequence: count}});
  await openPaired(page);
  await expectPageConnected(page);
  await expectWindowCount(page, Math.min(100, count));
}

export function variableHeightHistory(paragraph = "The next history page includes short notes and longer replies. A reader should keep the message they were reading even as earlier rows are measured.") {
  return Array.from({length: 450}, (_, index) => {
    const paragraphs = [1, 6, 2, 8, 3, 5][index % 6];
    return message(index + 1, {content: {format: "text/markdown", text: Array<string>(paragraphs).fill(paragraph).join("\n\n")}});
  });
}
