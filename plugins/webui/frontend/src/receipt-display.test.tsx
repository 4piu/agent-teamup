import {renderToStaticMarkup} from "react-dom/server";
import {describe, expect, it} from "vitest";
import {ReadReceipts} from "./app";
import type {Message} from "./types";

const at = "2026-10-13T20:00:00Z";
const message: Message = {id: "msg_receipts", accepted_sequence: 1, sender_member_id: "sender", channel_id: "channel",
  recipient_member_ids: ["reader", "viewer", "closed"], content: {format: "text/plain", text: "Hello"},
  priority: "normal", reply_to_message_id: null, created_at: at, read_state: [
    {member_id: "reader", state: "acknowledged", acknowledged_at: at},
    {member_id: "viewer", state: "unread", seen_at: at},
    {member_id: "closed", state: "closed", closed_reason: "recipient_dismissed", closed_at: at}
  ]};
const render = (value = message, showReceipts?: boolean) => renderToStaticMarkup(
  <ReadReceipts message={value} memberByID={new Map()} showReceipts={showReceipts} />);

describe("read receipt display", () => {
  it("shows read and seen indicators by default", () => {
    expect(render()).toContain('aria-label="Read by reader"');
    expect(render()).toContain('aria-label="Seen by viewer"');
  });
  it("hides read and seen without hiding failures or changing the message", () => {
    const before = JSON.stringify(message);
    const markup = render(message, false);
    expect(markup).not.toContain('role="img"');
    expect(markup).toContain("⚠ closed: recipient dismissed");
    expect(JSON.stringify(message)).toBe(before);
  });
  it("omits an empty receipts footer when there are no failures", () => {
    expect(render({...message, read_state: message.read_state!.slice(0, 2)}, false)).toBe("");
    expect(render({...message, read_state: null}, false)).toBe("");
  });
});
