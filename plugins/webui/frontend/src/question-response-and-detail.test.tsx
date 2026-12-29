// @vitest-environment jsdom
// a Questions refresh that starts while a next page is in flight, and the next page, complete in either order
// without losing the fresh first page or leaving the list busy.
import {act} from "react";
import {createRoot} from "react-dom/client";
import {expect, it} from "vitest";
import {QuestionStore} from "./question-batch";
import {MemoryStorage} from "./question-fixtures";
import {QuestionsView, type QuestionsController} from "./questions-view";
import {BrowserResources} from "./browser-resources";
import {settle} from "./paths-fixture";
import type {Member, Message, QuestionBatchPage, RoomSnapshot} from "./types";

const item = (sequence: number): Message => ({id: `msg_${sequence}`, accepted_sequence: sequence, sender_member_id: "mem_codex", channel_id: "chn_global", recipient_member_ids: ["mem_human"],
  content: {format: "text/plain", text: `q${sequence}`}, priority: "normal", created_at: "2026-01-01T00:00:00Z", question_batch: {state: "open", questions: [], answerer_member_id: "mem_human"} as unknown as Message["question_batch"]});
const page = (from: number, to: number, hasMore: boolean, total: number): QuestionBatchPage => ({items: Array.from({length: to - from + 1}, (_, i) => item(from + i)), next_after_sequence: to, has_more: hasMore, total});

for (const first of ["refresh", "page"] as const) it(`a refresh over an in-flight next page: the ${first} completes first`, async () => {
  (globalThis as any).IS_REACT_ACT_ENVIRONMENT = true;
  let observe: ((x: any) => void) | undefined;
  (globalThis as any).IntersectionObserver = class { constructor(cb: any) { observe = cb; } observe() {} disconnect() {} };
  const pending: Array<{after: number; resolve: (value: QuestionBatchPage) => void}> = [];
  const controller = {
    questionBatches: (input: {after?: number}) => new Promise<QuestionBatchPage>(resolve => pending.push({after: input.after ?? 0, resolve})),
    async refreshQuestionCount() {}, currentQuestion: (message: Message) => message, questionGone: () => false, retainMessageWindow: () => undefined, releaseMessageWindow: () => undefined,
    async submitQuestionBatch() { throw new Error("no"); }, async dismissQuestionBatch() { throw new Error("unused"); }, async withdrawQuestionBatch() { throw new Error("no"); }, recordQuestionResult() {}, async refreshQuestionMessage() { return undefined; }
  } as unknown as QuestionsController;
  const snapshot = {project: {project_id: "prj_test"}, caller: {role: "operator", member_id: "mem_human"}, channels: [{id: "chn_global", name: "global", status: "active"}], members: []} as unknown as RoomSnapshot;
  const store = new QuestionStore(() => new MemoryStorage(), "prj_test", "mem_human");
  const el = document.createElement("div"); document.body.append(el); const root = createRoot(el);
  const render = (revision: number) => act(async () => {
    root.render(<BrowserResources tabID={"a".repeat(32)} loadID={"b".repeat(32)} base={"/public/c/" + "a".repeat(43) + "/"}>
      <QuestionsView snapshot={snapshot} revision={revision} controller={controller} store={store} memberByID={new Map<string, Member>()} open={async () => true} openMessage={() => {}} />
    </BrowserResources>); await settle();
  });
  const answer = (after: number, value: QuestionBatchPage) => act(async () => { pending.find(call => call.after === after)!.resolve(value); await settle(); });
  try {
    await render(0); await answer(0, page(1, 50, true, 60));
    await act(async () => { observe!([{isIntersecting: true}]); await settle(); });
    await render(1);
    const refresh = () => act(async () => { pending.filter(call => call.after === 0).at(-1)!.resolve(page(2, 51, true, 61)); await settle(); });
    const next = () => answer(50, page(51, 60, false, 60));
    if (first === "refresh") { await refresh(); await next(); } else { await next(); await refresh(); }
    expect(el.textContent).toContain("q51");
    expect(el.textContent).toContain("q2");
    expect(el.querySelector("section")!.getAttribute("aria-busy")).toBe("false");
  } finally { await act(async () => root.unmount()); el.remove(); }
});
