import {describe, expect, it} from "vitest";
import {mergeReadState} from "./state";
import {recipientLabel} from "./reply-deadline";
import {failureText} from "./failure";
import {HTTPError} from "./transport";
import type {ReadState} from "./types";

const at = "2026-10-30T12:00:00Z";
const receipt = (reply_state: null | "reminded" | "notified" | "replied", seen_at: string | null = null) =>
  ({member_id: "recipient", owes_reply:true, seen_at, reply_state, replied_at: reply_state === "replied" ? at : null}) as ReadState;

describe("P5 receipt state", () => {
  it("uses the room's reply state despite an earlier or later browser deadline", () => {
    const agent = {dismissed: false, kind: "agent" as const, isSender: false, withdrawn: false};
    expect(recipientLabel(receipt(null), agent)).toEqual({main: "Sent"});
    for (const state of ["reminded", "notified"] as const) {
      expect(recipientLabel(receipt(state), agent)).toEqual({main: "Sent", badge: "Overdue"});
      expect(recipientLabel(receipt(state, at), agent)).toEqual({main: "Seen", badge: "Overdue"});
    }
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
