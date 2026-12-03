import {expect, test} from "./csp-test";

const mock = `http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}`;
const path = "/test/room/api/v1/messages:batch-get";
const message = {id: "msg_batch_found", accepted_sequence: 1, sender_member_id: "mem_codex", channel_id: "chn_global",
  recipient_member_ids: ["human_self"], content: {format: "text/plain", text: "Found"}, priority: "normal",
  reply_to_message_id: null, regarding_message_id: null, created_at: "2026-12-03T00:00:00Z", reply_by: null,
  attachments: [], question_batch: null, reactions: {sequence: 1, items: [], more_emoji: 0, next_cursor: null}, read_state: []};

test.beforeEach(async ({request}) => {
  await request.post(`${mock}/test/reset`);
  await request.post(`${mock}/test/mailbox`, {data: {history: [message], inbox: {messages: [], has_more: false,
    next_after_sequence: 1, unseen_total: 0, unseen_urgent: 0}}});
});

test("AT-469 mock serves ordered found and missing batch messages and records one read", async ({request}) => {
  const response = await request.get(`${mock}${path}?message_ids=${message.id},msg_batch_missing`);
  expect(response.status()).toBe(200);
  expect(await response.json()).toEqual({messages: [message], missing_message_ids: ["msg_batch_missing"]});
  const reads = await (await request.get(`${mock}/test/read-log?clear=1`)).json();
  expect(reads.reads.filter((read: {path: string}) => read.path === "/api/v1/messages:batch-get")).toEqual([
    expect.objectContaining({path: "/api/v1/messages:batch-get", query: `?message_ids=${message.id},msg_batch_missing`}),
  ]);
});

test("AT-469 mock refuses a batch over 100 IDs", async ({request}) => {
  const ids = Array.from({length: 101}, (_, index) => `msg_batch_${index}`).join(",");
  const response = await request.get(`${mock}${path}?message_ids=${ids}`);
  expect(response.status()).toBe(400);
  expect(await response.json()).toEqual({error: {code: "invalid_request", message: "message_ids must name 1 to 100 distinct message IDs."}});
});
