import {renderToStaticMarkup} from "react-dom/server";
import {describe, expect, it} from "vitest";
import {ReadReceipts, ReceiptList} from "./app";
import {receiptSummary, recipientLabel} from "./reply-deadline";
import type {Message, Member} from "./types";

const at = "2026-10-13T20:00:00Z";
const message: Message = {id: "msg_receipts", accepted_sequence: 1, sender_member_id: "sender", channel_id: "channel",
  recipient_member_ids: ["reader", "viewer", "closed"], content: {format: "text/plain", text: "Hello"},
  priority: "normal", reply_to_message_id: null, created_at: at, read_state: [
    {member_id: "reader", owes_reply: true, seen_at: at, reply_state: null, replied_at: null},
    {member_id: "viewer", owes_reply: true, seen_at: at, reply_state: null, replied_at: null},
    {member_id: "closed", owes_reply: true, seen_at: null, reply_state: null, replied_at: null}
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
    expect(markup).toContain("closed: Removed");
    expect(JSON.stringify(message)).toBe(before);
  });
  it("omits an empty receipts footer when there are no failures", () => {
    expect(render({...message, recipient_member_ids: ["reader", "viewer"], read_state: message.read_state!.slice(0, 2)}, false)).toBe("");
    expect(render({...message, read_state: null}, false)).toBe("");
  });
});

const agent = (name: string, extra: Partial<Member> = {}) => ({display_name: name, membership: "active", kind: "agent", ...extra}) as Member;
const entry = (member_id: string, extra: Partial<NonNullable<Message["read_state"]>[number]> = {}) => ({member_id, owes_reply:true, seen_at: null, reply_state: null, replied_at: null, ...extra});

describe("per-recipient labels", () => {
  const who = {dismissed: false, kind: "agent" as const, isSender: false};
  it("follows the decision table for every row", () => {
    expect(recipientLabel(entry("a", {seen_at: at}), {...who, dismissed: true})).toEqual({main: "Removed"});
    expect(recipientLabel(entry("a", {reply_state: "reminded"}), {...who, dismissed: true})).toEqual({main: "Removed"});
    expect(recipientLabel(entry("a", {reply_state: "replied", replied_at: at, seen_at: at}), who)).toEqual({main: "Replied"});
    expect(recipientLabel(entry("a", {reply_state: "reminded", seen_at: at}), who)).toEqual({main: "Seen", badge: "Overdue"});
    expect(recipientLabel(entry("a", {reply_state: "notified"}), who)).toEqual({main: "Sent", badge: "Overdue"});
    expect(recipientLabel(entry("a", {seen_at: at}), who)).toEqual({main: "Seen"});
    expect(recipientLabel(entry("a"), who)).toEqual({main: "Sent"});
    expect(recipientLabel(undefined, who)).toEqual({main: "Sent"});
  });
  it("shows the question closure instead of Overdue, and Overdue only for agents", () => {
    expect(recipientLabel(entry("a", {reply_state: "reminded", seen_at: at}), {...who, questionClosed: "dismissed"})).toEqual({main: "Seen", badge: "Dismissed"});
    expect(recipientLabel(entry("a", {reply_state: "reminded"}), {...who, questionClosed: "withdrawn"})).toEqual({main: "Sent", badge: "Withdrawn"});
    expect(recipientLabel(entry("a", {seen_at: at}), {...who, questionClosed: "withdrawn"})).toEqual({main: "Seen", badge: "Withdrawn"});
    expect(recipientLabel(entry("a", {reply_state: "reminded"}), {...who, kind: "human"})).toEqual({main: "Sent"});
  });
  it("lists one row per recipient, in recipient order, each with its labels", () => {
    const names = new Map<string, Member>(["a", "b", "c", "d"].map(id => [id, agent(`Member ${id}`)]));
    const rows = [
      {id: "b", label: recipientLabel(entry("b", {seen_at: at, reply_state: "reminded"}), who), at},
      {id: "a", label: recipientLabel(entry("a", {reply_state: "replied", replied_at: at}), who), at},
      {id: "c", label: recipientLabel(entry("c", {reply_state: "notified"}), who)},
      {id: "d", label: recipientLabel(entry("d", {reply_state: "reminded"}), {...who, questionClosed: "withdrawn"})}];
    const markup = renderToStaticMarkup(<ReceiptList rows={rows} memberByID={names} />);
    const items = [...markup.matchAll(/<li>(.*?)<\/li>/g)].map(match => match[1].replace(/<time[^>]*>.*?<\/time>/g, "TIME").replace(/<[^>]*>/g, "|").replace(/\|+/g, "|").replace(/^\||\|$/g, ""));
    expect(items).toEqual(["Member b|Seen · TIME|Overdue", "Member a|Replied · TIME", "Member c|Sent|Overdue", "Member d|Sent|Withdrawn"]);
  });
});

describe("the list keeps removed recipients", () => {
  it("has a Removed row for a dismissed recipient and the warning line beside the button, but counts it as nobody who saw it", () => {
    const names = new Map<string, Member>([["a", agent("Ann")], ["gone", {display_name: "a removed member", membership: "dismissed"} as Member]]);
    const value: Message = {...message, recipient_member_ids: ["gone", "a"], read_state: [entry("gone", {seen_at: at}), entry("a", {seen_at: at})]};
    const markup = renderToStaticMarkup(<ReadReceipts message={value} memberByID={names} />);
    expect(markup).toContain('aria-label="Seen by Ann; show who"');
    expect(markup).toContain("a removed member: Removed");
    const rows = [{id: "gone", label: recipientLabel(value.read_state![0], {dismissed: true, isSender: false})}];
    expect(renderToStaticMarkup(<ReceiptList rows={rows} memberByID={names} />)).toContain("Removed");
  });
});

describe("the footer button", () => {
  const people = (n: number) => Array.from({length: n}, (_, i) => `p${i}`);
  const build = (seen: number, overdue = 0, total = 4): Message => {
    const ids = people(total + overdue);
    return {...message, recipient_member_ids: ids, read_state: ids.map((id, i) => entry(id, i < seen ? {seen_at: at} : i >= total ? {reply_state: "notified"} : {}))};
  };
  const members = new Map<string, Member>(people(8).map(id => [id, agent(`Name ${id}`)]));
  const text = (value: Message) => /aria-label="([^"]*); show who"/.exec(renderToStaticMarkup(<ReadReceipts message={value} memberByID={members} />))?.[1];
  it("reads Sent, Seen by <name>, Seen by <n>, then the overdue count", () => {
    expect(text(build(0))).toBe("Sent");
    expect(text(build(1))).toBe("Seen by Name p0");
    expect(text(build(3))).toBe("Seen by 3");
    expect(text(build(3, 1))).toBe("Seen by 3 · 1 overdue");
    expect(text(build(0, 2))).toBe("Sent · 2 overdue");
    expect(receiptSummary([{main: "Seen"}, {main: "Replied"}, {main: "Sent", badge: "Overdue"}], ["A", "B", "C"])).toBe("Seen by 2 · 1 overdue");
  });
  it("draws at most three pictures, only for people who have seen it", () => {
    const markup = renderToStaticMarkup(<ReadReceipts message={build(5, 0, 6)} memberByID={members} />);
    expect(markup.match(/avatar-stack[^>]*>(.*?)<\/span><span>/)?.[1].match(/<span/g)?.length ?? 0).toBeLessThanOrEqual(3 * 4);
    expect(renderToStaticMarkup(<ReadReceipts message={build(0)} memberByID={members} />)).toMatch(/avatar-stack"[^>]*><\/span>/);
  });
  it("appears for a message nobody has seen yet, and not when the room reports no read state", () => {
    expect(renderToStaticMarkup(<ReadReceipts message={build(0)} memberByID={members} />)).toContain("receipt-trigger");
    expect(renderToStaticMarkup(<ReadReceipts message={{...build(0), read_state: []}} memberByID={members} />)).toBe("");
  });
  it("waits while a recipient's lookup is pending, then shows the member ID only after a failed lookup", () => {
    const unknown: Message = {...message, recipient_member_ids: ["mem_gone"], read_state: [entry("mem_gone")]};
    const none = new Map<string, Member>();
    expect(renderToStaticMarkup(<ReadReceipts message={unknown} memberByID={none} lookupPending={() => true} />)).toBe("");
    const failed = renderToStaticMarkup(<ReadReceipts message={unknown} memberByID={none} lookupPending={() => false} />);
    expect(failed).toContain('aria-label="Sent; show who"');
    expect(renderToStaticMarkup(<ReadReceipts message={unknown} memberByID={new Map([["mem_gone", {display_name: "a removed member", membership: "dismissed"} as Member]])} lookupPending={() => false} />))
      .toContain("a removed member: Removed");
  });
  it("marks a withdrawn answerer from the question batch", () => {
    const asked = {...build(0, 0, 2), recipient_member_ids: ["p0", "p1"], question_batch: {answerer_member_id: "p0", state: "withdrawn"}} as unknown as Message;
    const markup = renderToStaticMarkup(<ReadReceipts message={{...asked, read_state: [entry("p0", {reply_state: "reminded"}), entry("p1")]}} memberByID={members} />);
    expect(markup).toContain('aria-label="Sent; show who"');
    expect(markup).not.toContain("overdue");
  });
});


describe("REPLYFROM owing rows", () => {
 it("does not mark a copied recipient Overdue", () => {
  const copied = {...entry("a", {reply_state:"reminded"}), owes_reply:false};
  const owing = {...copied, owes_reply:true};
  const who = {dismissed:false, kind:"agent" as const, isSender:false};
  expect(recipientLabel(copied, who)).toEqual({main:"Sent"});
  expect(recipientLabel(owing, who)).toEqual({main:"Sent",badge:"Overdue"});
 });
});
