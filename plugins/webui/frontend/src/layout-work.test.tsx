// @vitest-environment jsdom
// AT-472 (LW-2): the row sets the state its CSS used to find with `:has()` (see css-has-subjects.test.ts).
import {renderToStaticMarkup} from "react-dom/server";
import {describe, expect, it} from "vitest";
import {MessageRow} from "./message-row";
import type {Message} from "./types";

const base: Message = {id: "msg_1", accepted_sequence: 1, sender_member_id: "sender", channel_id: "channel", recipient_member_ids: ["a"],
  content: {format: "text/plain", text: "Hello"}, priority: "normal", reply_to_message_id: null, created_at: "2026-10-24T08:30:00Z", read_state: []};
const row = (message: Partial<Message>, continued: boolean) => renderToStaticMarkup(<MessageRow message={{...base, ...message}} senderName="Owner" recipientNames="A"
  continued={continued} receipts={null} composeLocked={false} onReply={() => undefined} now={Date.parse("2026-10-24T12:00:00Z")} timeZone="UTC" />);

describe("LW-2 message row state attributes", () => {
  it("marks a continuation with no badge and no deadline for the actions column", () => {
    expect(row({}, true)).toContain('data-plain-continuation="true"');
  });
  it("does not mark a first message, an urgent or low one, or one with a reply deadline", () => {
    expect(row({}, false)).not.toContain("data-plain-continuation");
    expect(row({priority: "urgent"}, true)).not.toContain("data-plain-continuation");
    expect(row({priority: "low"}, true)).not.toContain("data-plain-continuation");
    expect(row({reply_by: "2026-10-24T09:00:00Z"}, true)).not.toContain("data-plain-continuation");
  });
  it("marks a row with a reply deadline", () => {
    expect(row({reply_by: "2026-10-24T09:00:00Z"}, true)).toContain('data-reply-deadline="true"');
    expect(row({}, true)).not.toContain("data-reply-deadline");
  });
});
