// @vitest-environment jsdom
// a failed open from Search, an attachments row, a reply quote or Teamup mail's `Open the message` says
// `Couldn't open the message.` next to the control used, with Retry that repeats the open; the control stays.
import {act} from "react";
import {createRoot, type Root} from "react-dom/client";
import {afterEach, beforeEach, expect, it, vi} from "vitest";
import {AttachmentList} from "./attachments";
import {BrowserResources} from "./browser-resources";
import {MessageRow, ReplyQuote} from "./message-row";
import {SearchPanel} from "./search";
import {QuestionForm} from "./question-form";
import {QuestionStore} from "./question-batch";
import {batch, MemoryStorage} from "./question-fixtures";
import {message, settle} from "./paths-fixture";

let root: Root, host: HTMLDivElement;
beforeEach(() => {
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  vi.stubGlobal("IntersectionObserver", class { observe() {} disconnect() {} });
  host = document.createElement("div"); document.body.append(host); root = createRoot(host);
});
afterEach(async () => { await act(async () => root.unmount()); host.remove(); vi.restoreAllMocks(); vi.unstubAllGlobals(); });
const show = async (node: React.ReactNode) => act(async () => { root.render(node); await settle(); });
const click = async (element: Element | null | undefined) => { expect(element).toBeTruthy(); await act(async () => { (element as HTMLElement).click(); await settle(); }); };
const text = "Couldn't open the message.";
const button = (label: RegExp | string) => [...host.querySelectorAll<HTMLElement>("button")].find(b => typeof label === "string" ? b.textContent === label || b.getAttribute("aria-label") === label : label.test(b.textContent ?? "") || label.test(b.getAttribute("aria-label") ?? ""));

it("a reply quote shows the failure and Retry beside its link, and Retry repeats the open", async () => {
  let fail = true; const open = vi.fn(async () => { if (fail) throw new Error("refused"); });
  await show(<ReplyQuote reply={{state: "known", senderName: "Sam", snippet: "hello", message: message(1)} as any} onShowOriginal={open} />);
  await click(host.querySelector(".reply-link"));
  expect(host.textContent).toContain(text);
  expect(host.querySelector(".reply-link")).toBeTruthy();
  fail = false; await click(button("Retry"));
  expect(open).toHaveBeenCalledTimes(2);
  expect(host.textContent).not.toContain(text);
});

it("Teamup mail's Open the message shows the failure and Retry beside the button", async () => {
  let fail = true; const open = vi.fn(async () => { if (fail) throw new Error("refused"); return true; });
  await show(<MessageRow continued={false} message={{...message(2), regarding_message_id: "msg_chn_a_1"} as any} senderName="Teamup" recipientNames="Me" receipts={null} composeLocked={false} onReply={() => undefined} onOpenRegarding={open} />);
  await click(button("Open the message"));
  expect(host.textContent).toContain(text);
  expect(button("Open the message")).toBeTruthy();
  fail = false; await click(button("Retry"));
  expect(open).toHaveBeenCalledTimes(2);
  expect(host.textContent).not.toContain(text);
});

it("an attachments row shows the failure and Retry, and Retry repeats the open", async () => {
  let fail = true; const showMessage = vi.fn(async () => { if (fail) throw new Error("refused"); return true; });
  const entry = {id: "att_1", file_name: "a.txt", media_type: "text/plain", size_bytes: 1, sha256: "a".repeat(64), removed: false, created_at: "2026-01-01T00:00:00Z", message_id: "msg_chn_b_1", channel_id: "chn_b", sender_member_id: "mem_me"};
  const listAttachments = async () => ({attachments: [entry], next_cursor: null, total_count: 1, total_bytes: 1});
  await show(<BrowserResources tabID={"a".repeat(32)} loadID={"b".repeat(32)} base={"/public/c/" + "a".repeat(43) + "/"}>
    <AttachmentList channelID="chn_a" room={{connection: "connected", attachmentRevision: 0, snapshot: {caller: {role: "operator"}, members: [], channels: []}} as any} controller={{listAttachments} as any} showMessage={showMessage} />
  </BrowserResources>);
  await click(button("Show message"));
  expect(host.textContent).toContain(text);
  fail = false; await click(button("Retry"));
  expect(showMessage).toHaveBeenCalledTimes(2);
  expect(host.textContent).not.toContain(text);
});

it("a Search result that fails to open reads in the status line with Retry, and the dropdown stays", async () => {
  let fail = true; const open = vi.fn(async () => { if (fail) throw new Error("refused"); return true; });
  const found = {...message(5, "chn_b"), search_excerpt: {text: "hello", ranges: []}};
  const controller = {searchMessages: async () => ({messages: [found], has_more: false, next_at_or_before_sequence: null})} as any;
  const input = {current: null} as any;
  await show(<SearchPanel room={{snapshot: {caller: {member_id: "mem_me"}, channels: [{id: "chn_b", name: "b", status: "active"}], members: []}} as any} controller={controller} memberByID={new Map()}
    close={() => undefined} expand={() => undefined} expanded={true} inputRef={input} open={open} onChannel={() => undefined} />);
  const field = host.querySelector<HTMLInputElement>("input[type=search], input[type=text], input:not([type=radio])")!;
  await act(async () => { Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(field, "hello"); field.dispatchEvent(new Event("input", {bubbles: true})); await settle(); });
  await act(async () => { field.dispatchEvent(new KeyboardEvent("keydown", {key: "Enter", bubbles: true})); await new Promise(r => setTimeout(r, 400)); await settle(); });
  await click(host.querySelector(".search-result .ui-list-primary"));
  expect(host.querySelector("[role=status]")!.textContent).toContain(text);
  expect(host.querySelector(".search-dropdown")).toBeTruthy();
  fail = false; await click(button("Retry"));
  expect(open).toHaveBeenCalledTimes(2);
  expect(host.querySelector("[role=status]")!.textContent).not.toContain(text);
});

it("an answered question's Open the reply shows the failure and Retry beneath it, and Retry repeats the open", async () => {
  let fail = true; const openMessage = vi.fn(async () => { if (fail) throw new Error("refused"); });
  const item = {id: "msg_q", accepted_sequence: 5, sender_member_id: "mem_codex", channel_id: "chn_global", recipient_member_ids: ["mem_human"], content: {format: "text/plain", text: "Please decide"},
    priority: "normal", created_at: "2026-01-01T00:00:00Z", question_batch: batch({state: "answered", sequence: 30, closed_by_member_id: "mem_human", closed_at: "2026-01-01T00:01:00Z", reply_status: "sent", reply_message_id: "msg_reply", answers: []})} as any;
  const controller = {async submitQuestionBatch() { throw new Error("no"); }, recordQuestionResult() {}, async refreshQuestionMessage() { return undefined; }, async dismissQuestionBatch() { throw new Error("unused"); }, async withdrawQuestionBatch() { throw new Error("no"); }};
  await show(<QuestionForm message={item} viewerID="mem_human" channelArchived={false} names={id => id} controller={controller} store={new QuestionStore(() => new MemoryStorage(), "prj_test", "mem_human")} variant="detail" openMessage={openMessage} />);
  await click(button("Open the reply"));
  expect(host.textContent).toContain(text);
  expect(button("Open the reply")).toBeTruthy();
  fail = false; await click(button("Retry"));
  expect(openMessage).toHaveBeenCalledTimes(2);
  expect(host.textContent).not.toContain(text);
});
