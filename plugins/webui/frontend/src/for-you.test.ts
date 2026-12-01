import {describe, expect, it} from "vitest";
import {preview, rowFactsText} from "./for-you";
import {readPersonalChanges} from "./personal-window";
import {RoomController} from "./state";
import type {Message, MessagePage} from "./types";
import type {RoomTransport} from "./transport";

const message = (sequence: number): Message => ({id: `msg_${sequence}`, accepted_sequence: sequence, sender_member_id: "peer",
  channel_id: "channel", recipient_member_ids: ["self"], content: {format: "text/plain", text: "hi"}, priority: "normal", created_at: "2026-10-13T20:00:00Z"});

describe("For you paging", () => {
  it("repeats the member filter and backward cursor on each passive request", async () => {
    const paths: string[] = [];
    const room = new RoomController({fetchJSON: async (path: string) => {paths.push(path); return {messages: [], has_more: false};}} as unknown as RoomTransport);
    await room.involvingMessages("mem_self", 400);
    await room.involvingMessages("mem_self", 199);
    expect(paths.map((path) => Object.fromEntries(new URL(path, "http://local").searchParams))).toEqual([
      {involving_member_id: "mem_self", at_or_before_sequence: "400", limit: "20"},
      {involving_member_id: "mem_self", at_or_before_sequence: "199", limit: "20"}]);
    expect(paths.every((path) => path.startsWith("/api/v1/messages?"))).toBe(true);
  });
  it("reconnect merges at a loaded message within two pages", async () => {
    const cursors: number[] = [];
    const pages: MessagePage[] = [
      {messages: [message(30), message(40)], has_more: true, next_at_or_before_sequence: 29},
      {messages: [message(9), message(20)], has_more: true, next_at_or_before_sequence: 8}];
    const result = await readPersonalChanges(async (before) => {cursors.push(before); return pages.shift()!;}, 100, [message(20)]);
    expect(cursors).toEqual([100, 29]);
    expect(result.messages.map((item) => item.accepted_sequence)).toEqual([30, 40, 9, 20]);
    expect(result.has_more).toBe(true);
    expect(result.next_at_or_before_sequence).toBe(8);
  });
  it("accepts an empty/end page without looping and rejects a non-progressing continuation", async () => {
    expect(await readPersonalChanges(async () => ({messages: [], has_more: false}), 100, [message(10)])).toEqual({messages: [], has_more: false,reachedLoaded:false});
    await expect(readPersonalChanges(async () => ({messages: [message(30)], has_more: true, next_at_or_before_sequence: 30}), 100, [message(10)]))
      .rejects.toThrow("invalid message cursor");
  });
  it("summaries keep Unicode code points intact and mark omitted text", () => {
    expect(preview("hello")).toBe("hello");
    expect(preview("😀".repeat(201))).toBe("😀".repeat(200) + "…");
  });
});

describe("row facts in the head line (AT-417)", () => {
  const attachment = (n: number) => ({id: `att_${n}`}) as unknown as NonNullable<Message["attachments"]>[number];
  it("joins a reply and its attachment count with a middle dot, and is empty for a plain row", () => {
    const base = message(1);
    expect(rowFactsText(base, "plural")).toBe("");
    expect(rowFactsText({...base, reply_to_message_id: "msg_0"}, "plural")).toBe("Reply to a message");
    expect(rowFactsText({...base, reply_to_message_id: "msg_0", attachments: [attachment(1), attachment(2)]}, "plural")).toBe("Reply to a message · 2 attachments");
  });
  it("keeps each view's own wording: For you says attachments for one, search says attachment, Mentions has no count", () => {
    const one = {...message(1), attachments: [attachment(1)]};
    expect(rowFactsText(one, "plural")).toBe("1 attachments");
    expect(rowFactsText(one, "counted")).toBe("1 attachment");
    expect(rowFactsText({...one, reply_to_message_id: "msg_0"})).toBe("Reply to a message");
  });
});
