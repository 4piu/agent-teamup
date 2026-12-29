// @vitest-environment jsdom
import {act} from "react";
import {createRoot, type Root} from "react-dom/client";
import {afterEach, beforeEach, expect, it, vi} from "vitest";
import {BrowserResources} from "./browser-resources";
import {QuestionStore} from "./question-batch";
import {batch, MemoryStorage} from "./question-fixtures";
import {GrowingTextarea} from "./question-form";
import {QuestionsView} from "./questions-view";
import type {Message, QuestionBatchResult, RoomSnapshot} from "./types";

const item = (sequence: number): Message => ({
  id: `msg_${sequence}`, accepted_sequence: sequence, sender_member_id: "mem_peer", channel_id: "chn_global",
  recipient_member_ids: ["mem_human"], content: {format: "text/plain", text: `Message ${sequence}`}, priority: "normal",
  created_at: "2026-01-01T00:00:00Z", question_batch: batch({sequence}),
});
const snapshot = {project: {project_id: "prj_test"}, caller: {role: "operator", member_id: "mem_human"},
  channels: [{id: "chn_global", name: "global", status: "active"}], members: []} as unknown as RoomSnapshot;

let host: HTMLDivElement;
let root: Root;
let storage: MemoryStorage;
beforeEach(() => {
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  vi.stubGlobal("CSS", {escape: (id: string) => id});
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  storage = new MemoryStorage();
});
afterEach(async () => {
  await act(async () => root.unmount());
  host.remove();
  vi.unstubAllGlobals();
});

const header = (sequence: number) => host.querySelector<HTMLButtonElement>(`[data-question-id="msg_${sequence}"] .question-row-header`)!;
const click = async (element: HTMLElement | null | undefined) => { expect(element).toBeTruthy(); await act(async () => element!.click()); };
const button = (text: string) => [...host.querySelectorAll("button")].find((candidate) => candidate.textContent === text);

/** Renders the view over rows in `state`; `closed` ids read as terminal through currentQuestion, as the room's copy does. */
async function render(sequences: number[], options: {open?: () => Promise<boolean>; submit?: () => Promise<QuestionBatchResult>; mention?: boolean} = {}) {
  const items = sequences.map(item);
  const members = new Map<string, never>();
  const closed = new Map<string, Message["question_batch"]>();
  const submitQuestionBatch = vi.fn(options.submit ?? (async (): Promise<QuestionBatchResult> => ({message_id: "", state: "answered", sequence: 90})));
  const controller = {
    submitQuestionBatch, withdrawQuestionBatch: vi.fn(), dismissQuestionBatch: vi.fn(), refreshQuestionMessage: vi.fn(async () => undefined),
    async refreshQuestionCount() {}, retainMessageWindow() {}, releaseMessageWindow() {}, questionGone: () => false,
    async questionBatches() { return {items, total: items.length, has_more: false, next_after_sequence: items.at(-1)?.accepted_sequence}; },
    currentQuestion: (message: Message) => closed.has(message.id) ? {...message, question_batch: closed.get(message.id)} : message,
    recordQuestionResult: (id: string, result: QuestionBatchResult) => { closed.set(id, batch({state: result.state, sequence: result.sequence, closed_by_member_id: "mem_human"})); },
  };
  const store = new QuestionStore(() => storage, "prj_test", "mem_human");
  const view = (revision: number) => <BrowserResources base="/test/" tabID={"a".repeat(32)} loadID={"b".repeat(32)}>
    <QuestionsView snapshot={snapshot} revision={revision} controller={controller as never} store={store} memberByID={members}
      open={options.open ?? (async () => true)} openMessage={() => {}} />
  </BrowserResources>;
  await act(async () => root.render(view(0)));
  return {items, controller, closed, submitQuestionBatch, rerender: (revision: number) => act(async () => root.render(view(revision)))};
}

it("a closed row is one header button that names its panel and is collapsed", async () => {
  await render([1, 2]);
  const first = header(1);
  expect(first.getAttribute("aria-expanded")).toBe("false");
  expect(first.getAttribute("aria-controls")).toBeTruthy();
  expect(first.textContent).toContain("# global");
  expect(first.textContent).toContain("3 questions");
  expect(host.querySelector(".question-row-panel")).toBeNull();
  expect(first.querySelector(".icon[data-icon='chevron-right']")?.closest("[aria-hidden='true']")).toBeTruthy();
});

it("opening a row closes the open one, focus stays on the header, and Enter's click closes it again", async () => {
  await render([1, 2]);
  await click(header(1));
  expect(header(1).getAttribute("aria-expanded")).toBe("true");
  const panel = host.querySelector('[role="region"]')!;
  expect(panel.getAttribute("aria-labelledby")).toBe(header(1).id);
  expect(header(1).querySelector(".icon[data-icon='caret-down']")).toBeTruthy();
  header(2).focus();
  await click(header(2));
  expect(header(1).getAttribute("aria-expanded")).toBe("false");
  expect(header(2).getAttribute("aria-expanded")).toBe("true");
  expect(host.querySelectorAll(".question-row-panel")).toHaveLength(1);
  expect(document.activeElement).toBe(header(2));
  await click(header(2));
  expect(header(2).getAttribute("aria-expanded")).toBe("false");
  expect(host.querySelector(".question-row-panel")).toBeNull();
});

it("answers typed into a row are kept when it closes and when another opens", async () => {
  await render([1, 2]);
  await click(header(1));
  const box = () => host.querySelector<HTMLTextAreaElement>("textarea")!;
  await act(async () => {
    Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!.call(box(), "Half typed");
    box().dispatchEvent(new Event("input", {bubbles: true}));
  });
  await click(header(2));
  await click(header(1));
  expect(box().value).toBe("Half typed");
});

it("a submit from an open row removes it, confirms, and moves focus to the next header", async () => {
  const view = await render([1, 2, 3]);
  await click(header(2));
  await click(host.querySelector<HTMLInputElement>('input[name$="q0-choice"]'));
  await click(host.querySelector<HTMLInputElement>('input[name$="q1-choice"]'));
  const last = [...host.querySelectorAll("textarea")].at(-1)!;
  await act(async () => {
    Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!.call(last, "Done");
    last.dispatchEvent(new Event("input", {bubbles: true}));
  });
  await click(button("Submit answers"));
  expect(view.submitQuestionBatch).toHaveBeenCalledTimes(1);
  expect(host.querySelector('[data-question-id="msg_2"]')).toBeNull();
  expect(host.querySelector(".question-status")?.textContent).toBe("Answers sent to mem_peer.");
  expect(document.activeElement).toBe(header(3));
  await click(header(1));
  expect(host.querySelector(".question-status")).toBeNull();
});

it("a set closed elsewhere stays in its open row until the row closes", async () => {
  const view = await render([1, 2]);
  await click(header(1));
  view.closed.set("msg_1", batch({state: "withdrawn", sequence: 40, closed_by_member_id: "mem_peer"}));
  await view.rerender(1);
  expect(header(1).getAttribute("aria-expanded")).toBe("true");
  expect(host.querySelector(".question-row-panel")?.textContent).toContain("Withdrawn by mem_peer.");
  await click(header(1));
  expect(host.querySelector('[data-question-id="msg_1"]')).toBeNull();
});

it("the own-answer box starts at two lines, grows to twelve, then scrolls, and shrinks again", async () => {
  vi.spyOn(window, "getComputedStyle").mockReturnValue({lineHeight: "20px", fontSize: "14px", paddingTop: "4px", paddingBottom: "4px", borderTopWidth: "1px", borderBottomWidth: "1px", boxSizing: "border-box"} as CSSStyleDeclaration);
  let lines = 1;
  vi.spyOn(HTMLTextAreaElement.prototype, "scrollHeight", "get").mockImplementation(() => lines * 20 + 8);
  const show = (text: string) => act(async () => root.render(<GrowingTextarea value={text} onChange={() => {}} />));
  const box = () => host.querySelector("textarea")!;
  await show("");
  expect(box().style.height).toBe("50px");
  lines = 5; await show("a\nb\nc\nd\ne");
  expect(box().style.height).toBe("110px");
  expect(box().style.overflowY).toBe("hidden");
  lines = 20; await show("x".repeat(20));
  expect(box().style.height).toBe("250px");
  expect(box().style.overflowY).toBe("auto");
  lines = 1; await show("a");
  expect(box().style.height).toBe("50px");
});

const answerAll = async () => {
  await click(host.querySelector<HTMLInputElement>('input[name$="q0-choice"]'));
  await click(host.querySelector<HTMLInputElement>('input[name$="q1-choice"]'));
  const last = [...host.querySelectorAll("textarea")].at(-1)!;
  await act(async () => {
    Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!.call(last, "Done");
    last.dispatchEvent(new Event("input", {bubbles: true}));
  });
};

it("a submit answered after another row was opened leaves its own row and keeps the open one", async () => {
  let release!: (result: QuestionBatchResult) => void;
  const view = await render([1, 2], {submit: () => new Promise((resolve) => { release = resolve; })});
  await click(header(1));
  await answerAll();
  await click(button("Submit answers"));
  await click(header(2));
  header(2).focus();
  await act(async () => release({message_id: "msg_1", state: "answered", sequence: 90}));
  expect(view.submitQuestionBatch).toHaveBeenCalledTimes(1);
  expect(header(2).getAttribute("aria-expanded")).toBe("true");
  expect(host.querySelector('[data-question-id="msg_1"]')).toBeNull();
  expect(document.activeElement).toBe(header(2));
});

it("a missing message found after another row was opened removes its own row and keeps the open one", async () => {
  let release!: (found: boolean) => void;
  await render([1, 2], {open: () => new Promise<boolean>((resolve) => { release = resolve; })});
  await click(header(1));
  await click(button("Open the message"));
  await click(header(2));
  await act(async () => release(false));
  expect(header(2).getAttribute("aria-expanded")).toBe("true");
  expect(host.querySelector('[data-question-id="msg_1"]')).toBeNull();
  expect(host.querySelector(".question-status")?.textContent).toBe("This message isn't available.");
});

it("an open row counts toward the 300-row cap", async () => {
  const sequences = Array.from({length: 300}, (_, index) => index + 1);
  const view = await render(sequences);
  await click(header(1));
  view.closed.set("msg_1", batch({state: "withdrawn", sequence: 40, closed_by_member_id: "mem_peer"}));
  view.items.shift();
  view.items.push(item(301));
  await view.rerender(1);
  expect(host.querySelectorAll(".question-row")).toHaveLength(300);
  expect(header(1).getAttribute("aria-expanded")).toBe("true");
});

it("a closed row's excerpt is the first question in quotes, also when the message has mentions", async () => {
  const view = await render([1]);
  expect(header(1).querySelector(".question-row-excerpt")?.textContent).toBe("“Which default?”");
  view.items[0].mentions = [{text: "@x", member_id: "mem_peer", start: 0, end: 2}] as never;
  await view.rerender(1);
  expect(header(1).querySelector(".question-row-excerpt")?.textContent).toBe("“Which default?”");
});

it("an answer that arrives after the person changed tab shows no notice on the other tab", async () => {
  let release!: (result: QuestionBatchResult) => void;
  await render([1, 2], {submit: () => new Promise((resolve) => { release = resolve; })});
  await click(header(1));
  await answerAll();
  await click(button("Submit answers"));
  await click(button("Answered"));
  await act(async () => release({message_id: "msg_1", state: "answered", sequence: 90}));
  expect(host.querySelector(".question-status")).toBeNull();
});

it("a missing message found after the person changed tab shows no notice on the other tab", async () => {
  let release!: (found: boolean) => void;
  await render([1, 2], {open: () => new Promise<boolean>((resolve) => { release = resolve; })});
  await click(header(1));
  await click(button("Open the message"));
  await click(button("Answered"));
  await act(async () => release(false));
  expect(host.querySelector(".question-status")).toBeNull();
});

it("a missing message found in an earlier visit still removes the row when it is open again", async () => {
  let release!: (found: boolean) => void;
  await render([1, 2], {open: () => new Promise<boolean>((resolve) => { release = resolve; })});
  await click(header(1));
  await click(button("Open the message"));
  await click(button("Answered"));
  await click(button("Needs your answer"));
  await click(header(1));
  await click(header(2));
  await click(header(1));
  await act(async () => release(false));
  expect(host.querySelector('[data-question-id="msg_1"]')).toBeNull();
  expect(host.querySelector(".question-status")).toBeNull();
});

it("typing past twelve lines at the end of the text keeps the last line and its padding in view", async () => {
  vi.spyOn(window, "getComputedStyle").mockReturnValue({lineHeight: "20px", fontSize: "14px", paddingTop: "4px", paddingBottom: "4px", borderTopWidth: "1px", borderBottomWidth: "1px", boxSizing: "border-box"} as CSSStyleDeclaration);
  vi.spyOn(HTMLTextAreaElement.prototype, "scrollHeight", "get").mockImplementation(() => 20 * 20 + 8);
  let top = 0;
  const text = "x\n".repeat(19) + "x";
  const show = () => act(async () => root.render(<GrowingTextarea value={text} onChange={() => {}} />));
  await show();
  const box = host.querySelector("textarea")!;
  Object.defineProperty(box, "scrollTop", {get: () => top, set: (value: number) => { top = value; }, configurable: true});
  box.focus();
  box.setSelectionRange(text.length, text.length);
  await act(async () => root.render(<GrowingTextarea value={text + "y"} onChange={() => {}} />));
  expect(top).toBe(20 * 20 + 8);
});
