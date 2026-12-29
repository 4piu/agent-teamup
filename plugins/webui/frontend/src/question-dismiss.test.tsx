// @vitest-environment jsdom
import {act} from "react";
import {createRoot, type Root} from "react-dom/client";
import {afterEach, beforeEach, expect, it, vi} from "vitest";
import {BrowserResources} from "./browser-resources";
import {QuestionStore} from "./question-batch";
import {batch, MemoryStorage} from "./question-fixtures";
import {QuestionForm, type QuestionController} from "./question-form";
import {QuestionsView} from "./questions-view";
import {HTTPError, TransportResponseLostError} from "./transport";
import type {Message, QuestionBatchResult, RoomSnapshot} from "./types";

const item = (sequence: number): Message => ({
  id: `msg_${sequence}`, accepted_sequence: sequence, sender_member_id: "mem_peer", channel_id: "chn_global",
  recipient_member_ids: ["mem_human"], content: {format: "text/plain", text: "Please decide"}, priority: "normal",
  created_at: "2026-01-01T00:00:00Z", question_batch: batch({sequence}),
});
const resultFor = (messageID: string): QuestionBatchResult => ({message_id: messageID, state: "dismissed", sequence: 90});
const snapshot = {project: {project_id: "prj_test"}, caller: {role: "operator", member_id: "mem_human"},
  channels: [{id: "chn_global", name: "global", status: "active"}], members: []} as unknown as RoomSnapshot;
const baseline = {
  submitQuestionBatch: vi.fn(), withdrawQuestionBatch: vi.fn(), refreshQuestionMessage: vi.fn(async () => undefined),
};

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
  vi.clearAllMocks();
});

const storeFor = () => new QuestionStore(() => storage, "prj_test", "mem_human");
const control = (text: string) => [...document.querySelectorAll("button")].find((button) => button.textContent === text && !button.closest("[inert]"));
const click = async (element: HTMLElement | undefined | null) => {
  expect(element).toBeTruthy();
  await act(async () => element!.click());
};

it("cancel keeps the draft, and after a lost answer only the same dismissal can be retried after reload", async () => {
  let message = item(1);
  const dismissQuestionBatch = vi.fn()
    .mockRejectedValueOnce(new TransportResponseLostError())
    .mockResolvedValueOnce(resultFor(message.id));
  const controller: QuestionController = {...baseline, dismissQuestionBatch, recordQuestionResult: (_id, result) => {
    message = {...message, question_batch: batch({state: result.state, sequence: result.sequence, closed_by_member_id: "mem_human"})};
  }};
  let store = storeFor();
  store.setDraft(message.id, {q3: {choice_ids: [], text: "Keep until confirmed"}});
  const render = (key: string, viewerID = "mem_human") => act(async () => root.render(<QuestionForm key={key} message={message} viewerID={viewerID}
    channelArchived={false} names={id => id === "mem_peer" ? "Remote Boss" : "Uma"} controller={controller} store={store}
    variant="detail" openMessage={() => {}} />));
  await render("original");
  await click(control("Dismiss questions"));
  expect(document.body.textContent).toContain("They close without an answer, and Remote Boss isn't told.");
  await click(control("Cancel"));
  expect(dismissQuestionBatch).not.toHaveBeenCalled();
  expect(store.draft(message.id).q3.text).toBe("Keep until confirmed");

  await click(control("Dismiss questions"));
  await click(control("Dismiss"));
  expect(host.textContent).toContain("Dismiss outcome unknown.");
  expect(control("Submit answers")).toBeUndefined();
  expect(store.draft(message.id).q3.text).toBe("Keep until confirmed");

  store = storeFor();
  await render("reloaded");
  await click(control("Retry dismiss"));
  expect(dismissQuestionBatch).toHaveBeenCalledTimes(2);
  expect(dismissQuestionBatch.mock.calls[0]).toEqual([message.id, expect.any(String)]);
  expect(dismissQuestionBatch.mock.calls[1]).toEqual(dismissQuestionBatch.mock.calls[0]);
  expect(store.holds(message.id)).toBe(false);
  await render("reloaded");
  expect(host.querySelector('[data-state="dismissed"]')?.textContent).toBe("dismissed");
  expect(host.textContent).toContain("Dismissed by you.");
  await render("asker", "mem_peer");
  expect(host.textContent).toContain("Dismissed by Uma.");
});

it("a submit refused because the set was dismissed shows the dismissed-specific warning", async () => {
  const message = item(1);
  const store = storeFor();
  store.setDraft(message.id, {q1: {choice_ids: ["a"], text: ""}, q2: {choice_ids: ["z"], text: ""}, q3: {choice_ids: [], text: "done"}});
  const closed = new HTTPError(409, {error: {code: "question_batch_closed", details: {state: "dismissed", sequence: 90}}});
  const controller: QuestionController = {...baseline, dismissQuestionBatch: vi.fn(), recordQuestionResult: vi.fn(), submitQuestionBatch: vi.fn().mockRejectedValue(closed)};
  await act(async () => root.render(<QuestionForm message={message} viewerID="mem_human" names={id => id} channelArchived={false}
    controller={controller} store={store} variant="detail" openMessage={() => {}} />));
  await click(control("Submit answers"));
  expect(host.querySelector('[role="alert"]')?.textContent).toContain("Your answers were not saved: these questions were already dismissed.");
});

it.each(["answered", "withdrawn", "dismissed"] as const)(
  "a dismissal refusal stays visible when the read-back collapses the inline card as %s", async state => {
    const message = item(1);
    const store = storeFor();
    const closed = new HTTPError(409, {error: {code: "question_batch_closed", details: {state, sequence: 90}}});
    const controller: QuestionController = {...baseline, dismissQuestionBatch: vi.fn().mockRejectedValue(closed), recordQuestionResult: vi.fn()};
    const render = (current: Message) => act(async () => root.render(<QuestionForm message={current} viewerID="mem_human"
      names={id => id} channelArchived={false} controller={controller} store={store} variant="inline" openMessage={() => {}} />));
    await render(message);
    await click(control("Dismiss questions"));
    await click(control("Dismiss"));
    expect(store.pendingClose(message.id, "dismiss")).toBeUndefined();
    await render({...message, question_batch: batch({state, sequence: 90, closed_by_member_id: "mem_human"})});
    const notice = host.querySelector('[role="alert"]');
    expect(notice?.textContent).toContain(`These questions were already ${state}.`);
    expect(notice?.closest("[hidden]")).toBeNull();
  });

it("a terminal read clears the persisted dismissal without replay", async () => {
  const message = item(1);
  const store = storeFor();
  store.addPendingClose(message.id, "dismiss");
  const controller: QuestionController = {...baseline, dismissQuestionBatch: vi.fn(), recordQuestionResult: vi.fn()};
  await act(async () => root.render(<QuestionForm message={{...message,
    question_batch: batch({state: "dismissed", sequence: 90, closed_by_member_id: "mem_human"})}}
    viewerID="mem_human" names={id => id} channelArchived={false} controller={controller} store={storeFor()}
    variant="detail" openMessage={() => {}} />));
  expect(host.textContent).toContain("Dismissed by you.");
  expect(control("Retry dismiss")).toBeUndefined();
  expect(storeFor().pendingClose(message.id, "dismiss")).toBeUndefined();
  expect(controller.dismissQuestionBatch).not.toHaveBeenCalled();
});

it.each([
  [[1, 2, 3], 2, 3],
  [[1, 2, 3], 3, 2],
  [[1], 1, null],
] as const)("returning from a dismissed detail in %j moves focus after closing %s", async (sequences, selected, next) => {
  const items = sequences.map(item);
  let closed: string | undefined;
  const controller = {
    ...baseline, async dismissQuestionBatch(messageID: string) { return resultFor(messageID); },
    async refreshQuestionCount() {}, retainMessageWindow() {}, releaseMessageWindow() {}, questionGone: () => false,
    async questionBatches() { return {items, total: items.length, has_more: false, next_after_sequence: items.at(-1)?.accepted_sequence}; },
    currentQuestion: (message: Message) => message.id !== closed ? message : {...message, question_batch: batch({state: "dismissed", sequence: 90})},
    recordQuestionResult: (id: string) => { closed = id; },
  };
  const row = (sequence: number) => host.querySelector<HTMLElement>(`[data-question-id="msg_${sequence}"] .question-row-header`);
  await act(async () => root.render(<BrowserResources base="/test/" tabID={"a".repeat(32)} loadID={"b".repeat(32)}>
    <QuestionsView snapshot={snapshot} revision={0} controller={controller} store={storeFor()} memberByID={new Map()}
      open={async () => true} openMessage={() => {}} />
  </BrowserResources>));
  await click(row(selected));
  await click(control("Dismiss questions"));
  await click(control("Dismiss"));
  expect(row(selected)).toBeNull();
  if (next === null) {
    expect(host.textContent).toContain("No questions waiting for you.");
    const status = host.querySelector(".question-status");
    expect(status?.textContent).toBe("Questions from mem_peer dismissed.");
    expect(document.activeElement).toBe(status);
  } else {
    expect(document.activeElement).toBe(row(next));
  }
});
