import {renderToStaticMarkup} from "react-dom/server";
import {describe, expect, it} from "vitest";
import {ReadReceipts} from "./app";
import type {Message} from "./types";

describe("own receipt display", () => {
  const at = "2026-10-13T22:00:00Z";
  const message = {id: "msg_1", accepted_sequence: 1, sender_member_id: "mem_other", channel_id: "chn_1", recipient_member_ids: ["mem_self", "mem_other", "removed"],
    content: {format: "text/plain", text: "hello"}, priority: "normal", created_at: at} as Message;
  const render = (read_state: Message["read_state"]) => renderToStaticMarkup(<ReadReceipts message={{...message, read_state}} memberByID={new Map([["mem_self", {display_name:"mem_self",membership:"active"}], ["mem_other", {display_name:"mem_other",membership:"active"}], ["removed", {membership:"dismissed"}]]) as never} hideMemberID="mem_self" />);
  it("hides own Seen indicators, retaining Removed warnings", () => {
    const read = render([{member_id: "mem_self", owes_reply: true, seen_at: at, reply_state: null, replied_at: null}, {member_id: "mem_other", owes_reply: true, seen_at: at, reply_state: null, replied_at: null}]);
    expect(read).not.toContain("mem_self"); expect(read).toContain('aria-label="Seen by mem_other; show who"');
    const seen = render([{member_id: "mem_self", owes_reply: true, seen_at: at, reply_state: null, replied_at: null}, {member_id: "mem_other", owes_reply: true, seen_at: at, reply_state: null, replied_at: null}]);
    expect(seen).not.toContain("mem_self"); expect(seen).toContain('aria-label="Seen by mem_other; show who"');
    expect(render([{member_id: "removed", owes_reply: true, seen_at: null, reply_state: null, replied_at: null}])).toContain("removed: Removed");
  });
});
