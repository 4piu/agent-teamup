// @vitest-environment jsdom
import {renderToStaticMarkup} from "react-dom/server";
import {act} from "react";
import {createRoot} from "react-dom/client";
import {afterEach, describe, expect, it, vi} from "vitest";
import {ReadReceipts} from "./app";
import {replyRecipientState, scheduleReplyDeadline} from "./reply-deadline";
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
    {member_id: "late", state: "acknowledged", acknowledged_at: "2026-10-24T08:40:00Z", reply_state: "notified", replied_at: null},
    {member_id: "done", state: "acknowledged", acknowledged_at: "2026-10-24T08:41:00Z", reply_state: "replied", replied_at: "2026-10-24T08:50:00Z"},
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
    const markup = renderToStaticMarkup(<ReadReceipts message={message} memberByID={names} now={Date.parse(now)} />);
    expect(markup).toContain('aria-label="Seen by 2; show who"');
    expect(replyRecipientState(message.read_state![0], message.reply_by, Date.parse(now), "agent")).toBe("Overdue");
    expect(replyRecipientState(message.read_state![1], message.reply_by, Date.parse(now), "agent")).toBe("Replied");
  });

  it("shows deadline state only for agent recipients in a mixed audience", () => {
    const mixed = {...message, recipient_member_ids: ["person", "late"], read_state: [
      {member_id: "person", state: "unread", reply_state: "notified", replied_at: null},
      {member_id: "late", state: "unread", reply_state: "notified", replied_at: null},
    ]} satisfies Message;
    const members = new Map([
      ["person", {display_name: "Human recipient", kind: "human"}],
      ["late", {display_name: "Agent recipient", kind: "agent"}],
    ]) as never;
    const markup = renderToStaticMarkup(<ReadReceipts message={mixed} memberByID={members} showReceipts={false} now={Date.parse(now)} />);
    expect(markup).not.toContain("Human recipient");
    expect(markup).toContain('aria-label="Seen by Agent recipient; show who"');
    expect(markup).not.toContain('aria-label="Seen by 2; show who"');
  });

  it("excludes unread not-yet-due and self-addressed deadline rows", () => {
    const future = {...message, sender_member_id: "sender", reply_by: "2026-10-24T13:00:00Z", read_state: [
      {member_id: "unread", state: "unread", reply_state: null, replied_at: null},
      {member_id: "sender", state: "unread", reply_state: null, replied_at: null},
    ]} satisfies Message;
    const members = new Map([["unread", {kind: "agent", display_name: "Unread"}], ["sender", {kind: "agent", display_name: "Sender"}]]) as never;
    expect(renderToStaticMarkup(<ReadReceipts message={future} memberByID={members} now={Date.parse(now)} />)).toBe("");
    const past = {...future, reply_by: "2026-10-24T09:00:00Z"};
    const markup = renderToStaticMarkup(<ReadReceipts message={past} memberByID={members} now={Date.parse(now)} />);
    expect(markup).toContain('aria-label="Seen by Unread; show who"');
    expect(markup).not.toContain("sender");
    expect(replyRecipientState(past.read_state[0], past.reply_by, Date.parse(now), "agent", past.sender_member_id)).toBe("Overdue");
    expect(replyRecipientState(past.read_state[1], past.reply_by, Date.parse(now), "agent", past.sender_member_id)).toBeUndefined();
  });

  it("re-renders once at reply_by without another snapshot", async () => {
    vi.useFakeTimers();
    vi.setSystemTime("2026-10-24T08:59:59Z");
    const timed = {...message, reply_by: "2026-10-24T09:00:00Z", read_state: [{member_id: "late", state: "unread", reply_state: null, replied_at: null}]} satisfies Message;
    let state = replyRecipientState(timed.read_state[0], timed.reply_by, Date.now(), "agent");
    const cancel = scheduleReplyDeadline(timed.reply_by, () => { state = replyRecipientState(timed.read_state[0], timed.reply_by, Date.now(), "agent"); });
    expect(state).toBeUndefined();
    await vi.advanceTimersByTimeAsync(999);
    expect(state).toBeUndefined();
    await vi.advanceTimersByTimeAsync(1);
    expect(state).toBe("Overdue");
    cancel();
    expect(vi.getTimerCount()).toBe(0);
  });

  it("cancels the pending deadline without refreshing", async () => {
    vi.useFakeTimers();
    vi.setSystemTime("2026-10-24T08:59:59Z");
    const refresh = vi.fn();
    const cancel = scheduleReplyDeadline("2026-10-24T09:00:00Z", refresh);
    expect(vi.getTimerCount()).toBe(1);
    cancel();
    await vi.advanceTimersByTimeAsync(2_000);
    expect(refresh).not.toHaveBeenCalled();
    expect(vi.getTimerCount()).toBe(0);
  });

  it("wires ReadReceipts to the deadline refresh effect", async () => {
    vi.useFakeTimers();
    vi.setSystemTime("2026-10-24T08:59:59Z");
    actEnvironment.IS_REACT_ACT_ENVIRONMENT = true;
    const timed = {...message, reply_by: "2026-10-24T09:00:00Z", read_state: [{member_id: "late", state: "unread", reply_state: null, replied_at: null}]} satisfies Message;
    const host = document.createElement("div");
    document.body.append(host);
    const root = createRoot(host);
    await act(async () => root.render(<ReadReceipts message={timed} memberByID={new Map([["late", {kind: "agent", display_name: "Late recipient"}]]) as never} />));
    expect(host.querySelector(".receipt-trigger")).toBeNull();
    await act(async () => vi.advanceTimersByTimeAsync(1_000));
    expect(host.querySelector(".receipt-trigger")).not.toBeNull();
    await act(async () => root.unmount());
    expect(vi.getTimerCount()).toBe(0);
  });

  it("restores the shared React act environment after the DOM case", () => {
    expect(actEnvironment.IS_REACT_ACT_ENVIRONMENT).toBe(priorActEnvironment);
  });
});
