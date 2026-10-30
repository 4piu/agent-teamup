import {renderToStaticMarkup} from "react-dom/server";
import {describe, expect, it} from "vitest";
import {ReadReceipts} from "./app";
import type {Message} from "./types";

const at = "2026-10-13T20:00:00Z";
const message: Message = {id: "msg_receipts", accepted_sequence: 1, sender_member_id: "sender", channel_id: "channel",
  recipient_member_ids: ["reader", "viewer", "closed"], content: {format: "text/plain", text: "Hello"},
  priority: "normal", reply_to_message_id: null, created_at: at, read_state: [
    {member_id: "reader", seen_at: at, reply_state: null, replied_at: null},
    {member_id: "viewer", seen_at: at, reply_state: null, replied_at: null},
    {member_id: "closed", seen_at: null, reply_state: null, replied_at: null}
  ]};
const render = (value = message, showReceipts?: boolean) => renderToStaticMarkup(
  <ReadReceipts message={value} memberByID={new Map([["reader", {display_name:"reader",membership:"active"}], ["viewer", {display_name:"viewer",membership:"active"}], ["closed", {membership: "dismissed"}]]) as never} showReceipts={showReceipts} />);

describe("read receipt display", () => {
  it("shows Seen indicators by default", () => {
    // One line for everyone who read or saw it, and one trigger that opens the names.
    expect(render()).toContain('aria-label="Seen by 2; show who"');
    expect(render().match(/class="[^"]*receipt-trigger/g)).toHaveLength(1);
  });
  it("names the person when there is one", () => {
    expect(render({...message, read_state: [message.read_state![0]]})).toContain('aria-label="Seen by reader; show who"');
  });
  it("hides Seen without hiding failures or changing the message", () => {
    const before = JSON.stringify(message);
    const markup = render(message, false);
    expect(markup).not.toContain("Seen by");
    expect(markup).not.toContain("receipt-trigger");
    expect(markup).toContain("⚠ closed: Removed");
    expect(JSON.stringify(message)).toBe(before);
  });
  it("omits an empty receipts footer when there are no failures", () => {
    expect(render({...message, read_state: message.read_state!.slice(0, 2)}, false)).toBe("");
    expect(render({...message, read_state: null}, false)).toBe("");
  });
});
