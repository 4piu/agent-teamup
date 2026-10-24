import {renderToStaticMarkup} from "react-dom/server";
import {describe, expect, it} from "vitest";
import {ReadReceipts, replyNoticeText} from "./app";
import {replyRecipientState} from "./reply-deadline";
import {MessageRow} from "./message-row";
import type {Message, Notice} from "./types";

const now = "2026-10-24T12:00:00Z";
const message: Message = {
  id: "msg_deadline", accepted_sequence: 1, sender_member_id: "sender", channel_id: "channel",
  recipient_member_ids: ["late", "done"], content: {format: "text/plain", text: "Return the result"},
  priority: "normal", reply_to_message_id: null, created_at: "2026-10-24T08:30:00Z", reply_by: "2026-10-24T09:00:00Z",
  read_state: [
    {member_id: "late", state: "acknowledged", acknowledged_at: "2026-10-24T08:40:00Z", reply_state: "notified", replied_at: null},
    {member_id: "done", state: "acknowledged", acknowledged_at: "2026-10-24T08:41:00Z", reply_state: "replied", replied_at: "2026-10-24T08:50:00Z"},
  ],
};

describe("reply deadline presentation", () => {
  it("shows today's deadline on the message meta line", () => {
    const markup = renderToStaticMarkup(<MessageRow message={message} senderName="Owner" recipientNames="Late, Done" continued={false}
      time="08:30" fullTime="24 October" receipts={null} composeLocked={false} onReply={() => undefined} now={Date.parse(now)} timeZone="UTC" />);
    expect(markup).toContain("Reply by 09:00");
  });

  it("shows Replied and Overdue in recipient rows", () => {
    const names = new Map([
      ["late", {display_name: "Late recipient"}], ["done", {display_name: "Done recipient"}],
    ]) as never;
    const markup = renderToStaticMarkup(<ReadReceipts message={message} memberByID={names} now={Date.parse(now)} />);
    expect(markup).toContain('aria-label="Seen by 2; show who"');
    expect(replyRecipientState(message.read_state![0], message.reply_by, Date.parse(now))).toBe("Overdue");
    expect(replyRecipientState(message.read_state![1], message.reply_by, Date.parse(now))).toBe("Replied");
  });

  it("uses the exact reminder and overdue strings", () => {
    const requested = {kind: "reply_requested", body: {sender_label: "Reviewer", reply_by: "2026-10-24T09:00:00Z"}} as unknown as Exclude<Notice, {kind: "delivery_closed"}>;
    expect(replyNoticeText(requested, {now: Date.parse(now), timeZone: "UTC"})).toBe("Reviewer asked for a reply by 09:00.");
    const overdue = {kind: "reply_overdue", body: {recipient_label: "Codex", reply_by: "2026-10-25T09:00:00Z", presence: "online", paused: false,
      read_state: "read", activity_status: "idle", activity_reason: null}} as unknown as Exclude<Notice, {kind: "delivery_closed"}>;
    expect(replyNoticeText(overdue, {now: Date.parse(now), timeZone: "UTC"})).toBe("No reply from Codex by Oct 25, 09:00. They read it and stopped without replying.");
  });

  it("applies overdue state precedence and the unavailable empty-reason wording", () => {
    const body = {recipient_label: "Worker", reply_by: "2026-10-24T09:00:00Z", presence: "offline", paused: true,
      read_state: "unread", activity_status: "unavailable", activity_reason: "maintenance"};
    expect(replyNoticeText({kind: "reply_overdue", body} as unknown as Exclude<Notice, {kind: "delivery_closed"}>, {now: Date.parse(now), timeZone: "UTC"})).toContain("They're offline.");
    expect(replyNoticeText({kind: "reply_overdue", body: {...body, presence: "online"}} as unknown as Exclude<Notice, {kind: "delivery_closed"}>, {now: Date.parse(now), timeZone: "UTC"})).toContain("They're paused.");
    expect(replyNoticeText({kind: "reply_overdue", body: {...body, presence: "online", paused: false, activity_reason: null}} as unknown as Exclude<Notice, {kind: "delivery_closed"}>,
      {now: Date.parse(now), timeZone: "UTC"})).toContain("They're unavailable.");
  });
});
