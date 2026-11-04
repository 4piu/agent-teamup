// @vitest-environment jsdom
import {renderToStaticMarkup} from "react-dom/server";
import {act} from "react";
import {createRoot} from "react-dom/client";
import {afterEach, describe, expect, it, vi} from "vitest";
import {ReadReceipts} from "./app";
import {recipientLabel} from "./reply-deadline";
import {MessageRow} from "./message-row";
import type {Message} from "./types";

const now = "2026-10-24T12:00:00Z";
const actEnvironment = globalThis as typeof globalThis & {IS_REACT_ACT_ENVIRONMENT?: boolean};
const priorActEnvironment = actEnvironment.IS_REACT_ACT_ENVIRONMENT;
const message: Message = {
  id: "msg_deadline", accepted_sequence: 1, sender_member_id: "sender", channel_id: "channel",
  recipient_member_ids: ["late", "done"], content: {format: "text/plain", text: "Return the result"},
  priority: "normal", reply_to_message_id: null, created_at: "2026-10-24T08:30:00Z", reply_by: "2026-10-24T09:00:00Z",
  read_state: [
    {member_id: "late", owes_reply:true, reply_state: "notified", replied_at: null, seen_at: "2026-10-24T08:40:00Z"},
    {member_id: "done", owes_reply:true, reply_state: "replied", replied_at: "2026-10-24T08:50:00Z", seen_at: "2026-10-24T08:41:00Z"},
  ],
};

describe("reply deadline presentation", () => {
  afterEach(() => {
    vi.useRealTimers();
    document.body.replaceChildren();
    if (priorActEnvironment === undefined) delete actEnvironment.IS_REACT_ACT_ENVIRONMENT;
    else actEnvironment.IS_REACT_ACT_ENVIRONMENT = priorActEnvironment;
  });
  it("shows today's deadline on the message meta line", () => {
    const markup = renderToStaticMarkup(<MessageRow message={message} senderName="Owner" recipientNames="Late, Done" continued={false}
      time="08:30" fullTime="24 October" receipts={null} composeLocked={false} onReply={() => undefined} now={Date.parse(now)} timeZone="UTC" />);
    expect(markup).toContain("Reply by 09:00");
  });

  it("shows Replied and Overdue in recipient rows", () => {
    const names = new Map([
      ["late", {display_name: "Late recipient", kind: "agent"}], ["done", {display_name: "Done recipient", kind: "agent"}],
    ]) as never;
    const markup = renderToStaticMarkup(<ReadReceipts message={message} memberByID={names} />);
    // Both recipients have seen it (one replied); the late one is counted overdue, never as unseen.
    expect(markup).toContain('aria-label="Seen by 2 · 1 overdue; show who"');
    const agent = {dismissed: false, kind: "agent" as const, isSender: false, withdrawn: false};
    expect(recipientLabel(message.read_state![0], agent)).toEqual({main: "Seen", badge: "Overdue"});
    expect(recipientLabel(message.read_state![1], agent)).toEqual({main: "Replied"});
  });

  it("shows deadline state only for agent recipients in a mixed audience", () => {
    const mixed = {...message, recipient_member_ids: ["person", "late"], read_state: [
      {member_id: "person", owes_reply:true, reply_state: "notified", replied_at: null, seen_at: null},
      {member_id: "late", owes_reply:true, reply_state: "notified", replied_at: null, seen_at: null},
    ]} satisfies Message;
    const members = new Map([
      ["person", {display_name: "Human recipient", kind: "human"}],
      ["late", {display_name: "Agent recipient", kind: "agent"}],
    ]) as never;
    const markup = renderToStaticMarkup(<ReadReceipts message={mixed} memberByID={members} showReceipts={false} />);
    expect(markup).not.toContain("Human recipient");
    // The unseen agent is Sent and overdue; the person's reply_state never makes an Overdue badge.
    expect(markup).toContain('aria-label="Sent · 1 overdue; show who"');
  });

  it("shows Sent for unseen recipients until the room reports a deadline action", () => {
    const timed = {...message, read_state: [{member_id: "late", owes_reply: true, seen_at: null, reply_state: null, replied_at: null}]} satisfies Message;
    const members = new Map([["late", {kind: "agent", display_name: "Late recipient"}]]) as never;
    expect(renderToStaticMarkup(<ReadReceipts message={timed} memberByID={members} />)).toContain('aria-label="Sent; show who"');
    expect(recipientLabel(timed.read_state[0], {dismissed: false, kind: "agent", isSender: false, withdrawn: false})).toEqual({main: "Sent"});
  });

  it("never installs a deadline timer or changes state when local time crosses reply_by", async () => {
    vi.useFakeTimers();
    vi.setSystemTime("2026-10-24T08:59:59Z");
    actEnvironment.IS_REACT_ACT_ENVIRONMENT = true;
    const timed = {...message, recipient_member_ids: ["late"], read_state: [{member_id: "late", owes_reply: true, seen_at: null, reply_state: null, replied_at: null}]} satisfies Message;
    const host = document.createElement("div"); document.body.append(host);
    const root = createRoot(host);
    const members = new Map([["late", {kind: "agent", display_name: "Late recipient"}]]) as never;
    await act(async () => root.render(<ReadReceipts message={timed} memberByID={members} />));
    expect(host.querySelector(".receipt-trigger")?.textContent).toBe("Sent");
    expect(vi.getTimerCount()).toBe(0);
    await act(async () => vi.advanceTimersByTimeAsync(2_000));
    expect(host.querySelector(".receipt-trigger")?.textContent).toBe("Sent");
    await act(async () => root.render(<ReadReceipts message={{...timed, read_state: [{...timed.read_state[0], reply_state:"reminded"}]}} memberByID={members} />));
    expect(host.querySelector(".receipt-trigger")?.textContent).toBe("Sent · 1 overdue");
    await act(async () => root.unmount());
    expect(vi.getTimerCount()).toBe(0);
  });

  it("restores the shared React act environment after the DOM case", () => {
    expect(actEnvironment.IS_REACT_ACT_ENVIRONMENT).toBe(priorActEnvironment);
  });
});
