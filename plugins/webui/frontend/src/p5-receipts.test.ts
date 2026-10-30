import {describe, expect, it} from "vitest";
import {mergeReadState} from "./state";
import {replyRecipientState} from "./reply-deadline";
import {failureText} from "./failure";
import {HTTPError} from "./transport";
import type {ReadState} from "./types";

const at = "2026-10-30T12:00:00Z";
const receipt = (reply_state: null | "reminded" | "notified" | "replied", seen_at: string | null = null) =>
  ({member_id: "recipient", seen_at, reply_state, replied_at: reply_state === "replied" ? at : null}) as ReadState;

describe("P5 receipt state", () => {
  it("uses the room's reply state despite an earlier or later browser deadline", () => {
    expect(replyRecipientState(receipt(null), "2000-01-01T00:00:00Z", Date.parse(at), "agent")).toBeUndefined();
    for (const state of ["reminded", "notified"] as const)
      expect(replyRecipientState(receipt(state), "2100-01-01T00:00:00Z", Date.parse(at), "agent")).toBe("Overdue");
  });
  it("preserves Seen and Replied across an older read-state response", () => {
    expect(mergeReadState([receipt("replied", at)], [receipt(null)])).toEqual([receipt("replied", at)]);
    expect(mergeReadState([receipt("notified", at)], [receipt(null)])).toEqual([receipt("notified", at)]);
    expect(mergeReadState([receipt(null, at)], [receipt("reminded")])).toEqual([receipt("reminded", at)]);
  });
  it("shows only the specified Teamup refusal, without echoing arbitrary server text", () => {
    const error = (code: string, message: string) => new HTTPError(409, {error: {code, message}});
    expect(failureText(error("teamup_mail", "anything"))).toBe("Messages from Teamup can't be answered.");
    expect(failureText(error("other", "unreviewed text"))).not.toContain("unreviewed text");
  });
});
