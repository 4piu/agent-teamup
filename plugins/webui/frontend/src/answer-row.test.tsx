// @vitest-environment jsdom
// AT-487 A-4 (QA-1, QA-2): a message carrying `question_batch_answer` draws the answered block in place of its body;
// one without it draws its Markdown. Nothing else decides which.
import {act} from "react";
import {createRoot, type Root} from "react-dom/client";
import {afterEach, beforeEach, expect, it, vi} from "vitest";
import {MessageRow} from "./message-row";
import {batch} from "./question-fixtures";
import {message, settle} from "./paths-fixture";

let root: Root, host: HTMLDivElement;
beforeEach(() => {
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  vi.stubGlobal("IntersectionObserver", class { observe() {} disconnect() {} });
  host = document.createElement("div"); document.body.append(host); root = createRoot(host);
});
afterEach(async () => { await act(async () => root.unmount()); host.remove(); vi.restoreAllMocks(); vi.unstubAllGlobals(); });
const show = async (item: ReturnType<typeof message>) => act(async () => {
  root.render(<MessageRow continued={false} message={item as never} senderName="Sam" recipientNames="Me" receipts={null} composeLocked={false} onReply={() => undefined} />);
  await settle();
});
const answered = batch({state: "answered"});
const answer = {
  source_message_id: "msg_ask", questions: answered.questions, closed_by_member_id: "mem_human",
  answers: [{question_id: "q1", choice_ids: ["b"], text: ""}, {question_id: "q2", choice_ids: ["x", "z"], text: ""}, {question_id: "q3", choice_ids: [], text: "Ship it **now**"}]};

it("A-4: a message with question_batch_answer draws the answered block, not its body", async () => {
  await show({...message(1), content: {format: "text/markdown", text: "Answers to your questions: **plain**"}, question_batch_answer: answer} as never);
  const block = host.querySelector(".message-answer");
  expect(block).toBeTruthy();
  expect([...block!.querySelectorAll(".question-list > li > .question-prompt")].map(item => item.textContent)).toEqual(["Which default?", "Which platforms?", "Anything else?"]);
  const chosen = (index: number) => [...block!.querySelectorAll(".question-list > li")[index].querySelectorAll("li[data-chosen='true'] .question-label")].map(item => item.textContent);
  expect(chosen(0)).toEqual(["off"]);
  expect(chosen(1)).toEqual(["Linux", "macOS"]);
  expect(block!.querySelectorAll("li[data-chosen='false']")).toHaveLength(2); // last_state and the second Linux
  expect(block!.querySelector(".question-answer-text")?.textContent).toContain("Ship it **now**");
  expect(host.querySelector(".message-content.markdown")).toBeNull();
  expect(host.textContent).not.toContain("Answers to your questions");
  expect(host.textContent).not.toContain("Open the reply");
  expect(host.textContent).not.toContain("Answered by you");
});

it("A-4: a message without it, or with null, draws its Markdown", async () => {
  for (const extra of [{}, {question_batch_answer: null}]) {
    await show({...message(2), content: {format: "text/markdown", text: "Hello **there**"}, ...extra} as never);
    expect(host.querySelector(".message-answer")).toBeNull();
    expect(host.querySelector(".message-content.markdown strong")?.textContent).toBe("there");
  }
});

it("A-4: the generated reply text alone does not make an answer: with the field null it draws Markdown (QA-1)", async () => {
  await show({...message(3), content: {format: "text/markdown", text: "Answers to your questions:\n\n1. Which default?\n   - off"}, question_batch_answer: null} as never);
  expect(host.querySelector(".message-answer")).toBeNull();
  expect(host.querySelector(".message-content.markdown")).toBeTruthy();
  expect(host.textContent).toContain("Answers to your questions:");
});
