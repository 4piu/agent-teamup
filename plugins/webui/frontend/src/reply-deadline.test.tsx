// @vitest-environment jsdom
import {renderToStaticMarkup} from "react-dom/server";
import {act} from "react";
import {createRoot} from "react-dom/client";
import {afterEach, describe, expect, it, vi} from "vitest";
import {ReadReceipts, replyNoticeText} from "./app";
import {replyRecipientState, scheduleReplyDeadline} from "./reply-deadline";
import {MessageRow} from "./message-row";
import type {Message, Notice} from "./types";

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
  });

  it("omits the unavailable reason separator when the reason is empty", () => {
    const body = {recipient_label: "Worker", reply_by: "2026-10-24T09:00:00Z", presence: "online", paused: false,
      read_state: "read", activity_status: "unavailable", activity_reason: ""};
    expect(replyNoticeText({kind: "reply_overdue", body} as unknown as Exclude<Notice, {kind: "delivery_closed"}>,
      {now: Date.parse(now), timeZone: "UTC"})).toContain("They're unavailable.");
  });

  it("puts unread ahead of idle and busy", () => {
    const body = {recipient_label: "Worker", reply_by: "2026-10-24T09:00:00Z", presence: "online", paused: false,
      read_state: "unread", activity_status: "idle", activity_reason: null};
    for (const activity_status of ["idle", "busy"] as const) expect(replyNoticeText({kind: "reply_overdue", body: {...body, activity_status}} as unknown as Exclude<Notice, {kind: "delivery_closed"}>,
      {now: Date.parse(now), timeZone: "UTC"})).toContain("They haven't read it.");
  });

  it("groups read busy and waiting as still working", () => {
    const body = {recipient_label: "Worker", reply_by: "2026-10-24T09:00:00Z", presence: "online", paused: false,
      read_state: "read", activity_status: "busy", activity_reason: null};
    for (const activity_status of ["busy", "waiting"] as const) expect(replyNoticeText({kind: "reply_overdue", body: {...body, activity_status}} as unknown as Exclude<Notice, {kind: "delivery_closed"}>,
      {now: Date.parse(now), timeZone: "UTC"})).toContain("They read it and are still working.");
  });

  it("excludes unread not-yet-due and self-addressed deadline rows", () => {
    const future = {...message, sender_member_id: "sender", reply_by: "2026-10-24T13:00:00Z", read_state: [
      {member_id: "unread", state: "unread", reply_state: null, replied_at: null},
      {member_id: "sender", state: "unread", reply_state: null, replied_at: null},
    ]} satisfies Message;
    expect(renderToStaticMarkup(<ReadReceipts message={future} memberByID={new Map()} now={Date.parse(now)} />)).toBe("");
    const past = {...future, reply_by: "2026-10-24T09:00:00Z"};
    const markup = renderToStaticMarkup(<ReadReceipts message={past} memberByID={new Map()} now={Date.parse(now)} />);
    expect(markup).toContain("unread");
    expect(markup).not.toContain("sender");
    expect(replyRecipientState(past.read_state[1], past.reply_by, Date.parse(now), past.sender_member_id)).toBeUndefined();
  });

  it("re-renders once at reply_by without another snapshot", async () => {
    vi.useFakeTimers();
    vi.setSystemTime("2026-10-24T08:59:59Z");
    const timed = {...message, reply_by: "2026-10-24T09:00:00Z", read_state: [{member_id: "late", state: "unread", reply_state: null, replied_at: null}]} satisfies Message;
    let state = replyRecipientState(timed.read_state[0], timed.reply_by, Date.now());
    const cancel = scheduleReplyDeadline(timed.reply_by, () => { state = replyRecipientState(timed.read_state[0], timed.reply_by, Date.now()); });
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
    await act(async () => root.render(<ReadReceipts message={timed} memberByID={new Map()} />));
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
