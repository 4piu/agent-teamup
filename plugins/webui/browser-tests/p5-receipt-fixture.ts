import {expect, type APIRequestContext, type Page} from "@playwright/test";

const mock = `http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}`;

// P5 R-22/R-28/R-35: independently authored ReadState wire fixture; no
// acknowledgment fields. Keep these seeds local to the migrated callers.
export const p5Receipt = (member_id: string, seen_at: string | null = null) => ({
  member_id, seen_at, reply_state: null, replied_at: null,
});

export async function unseenDemoMessage(request: APIRequestContext, id = "msg_079") {
  const response = await request.get(`${mock}/test/room/api/v1/messages/${id}`);
  expect(response.ok()).toBe(true);
  const message = await response.json();
  expect((await request.post(`${mock}/test/update-read-state`, {data: {
    id, read_state: message.recipient_member_ids.map((memberID: string) => p5Receipt(memberID)),
  }})).ok()).toBe(true);
}

// R-14: active-only snapshot plus an actual retained member document. A
// receipt does not carry membership or a per-message closed-reason field.
export async function dismissedReceiptMember(page: Page, request: APIRequestContext, id: string) {
  const response = await request.get(`${mock}/test/snapshot`);
  expect(response.ok()).toBe(true);
  const snapshot = await response.json();
  const member = snapshot.members.find((entry: {id: string}) => entry.id === id);
  expect(member).toBeDefined();
  await page.route(url => url.pathname.endsWith(`/api/v1/members/${id}`), route =>
    route.fulfill({json: {...member, membership: "dismissed", presence: "offline"}}));
  snapshot.members = snapshot.members.filter((entry: {id: string}) => entry.id !== id);
  snapshot.live.members = snapshot.live.members.filter((entry: {id: string}) => entry.id !== id);
  snapshot.through_sequence++;
  expect((await request.post(`${mock}/test/snapshot`, {data: snapshot})).ok()).toBe(true);
}
