import {renderToStaticMarkup} from "react-dom/server";
import {describe, expect, it} from "vitest";
import {ReadReceipts} from "./app";
import type {Message} from "./types";

describe("own receipt display", () => {
  const at = "2026-10-13T22:00:00Z";
  const message = {id: "msg_1", accepted_sequence: 1, sender_member_id: "mem_other", channel_id: "chn_1", recipient_member_ids: ["mem_self", "mem_other"],
    content: {format: "text/plain", text: "hello"}, priority: "normal", created_at: at} as Message;
  const render = (read_state: Message["read_state"]) => renderToStaticMarkup(<ReadReceipts message={{...message, read_state}} memberByID={new Map()} hideMemberID="mem_self" />);
  it("hides own read and seen indicators, not other people's or own closed warnings", () => {
    const read = render([{member_id: "mem_self", state: "acknowledged", acknowledged_at: at}, {member_id: "mem_other", state: "acknowledged", acknowledged_at: at}]);
    expect(read).not.toContain("mem_self"); expect(read).toContain('aria-label="Seen by mem_other; show who"');
    const seen = render([{member_id: "mem_self", state: "unread", seen_at: at}, {member_id: "mem_other", state: "unread", seen_at: at}]);
    expect(seen).not.toContain("mem_self"); expect(seen).toContain('aria-label="Seen by mem_other; show who"');
    expect(render([{member_id: "mem_self", state: "closed", closed_reason: "recipient_dismissed", closed_at: at}])).toContain("mem_self: recipient dismissed");
  });
});
