import {createElement} from "react";
import {renderToStaticMarkup} from "react-dom/server";
import {describe, expect, it} from "vitest";
import {QuestionStore} from "./question-batch";
import {MemoryStorage} from "./question-fixtures";
import {focusSelectedHalf, mergeFirstQuestionPage, questionsSwitchName, QuestionsView, type QuestionsController} from "./questions-view";
import type {Member, Message, QuestionBatchPage, RoomSnapshot} from "./types";

const item = (sequence: number): Message => ({id: `msg_${sequence}`, accepted_sequence: sequence, sender_member_id: "mem_codex", channel_id: "chn_global", recipient_member_ids: ["mem_human"],
  content: {format: "text/plain", text: "q"}, priority: "normal", created_at: "2026-01-01T00:00:00Z", question_batch: null});
const page = (sequences: number[], hasMore: boolean, total = 99): QuestionBatchPage => ({items: sequences.map(item), next_after_sequence: sequences.at(-1) ?? 0, has_more: hasMore, total});

describe("reading the first page again", () => {
  const results = (sequences: number[], hasMore: boolean, next: number) => ({items: sequences.map(item), next, hasMore, total: 7});
  const many = (from: number, to: number) => Array.from({length: to - from + 1}, (_, index) => from + index);
  const seqs = (merged: {items: Message[]}) => merged.items.map(message => message.accepted_sequence);
  it("a list that never went past its first page is replaced by the fresh page", () => {
    const merged = mergeFirstQuestionPage(results(many(1, 50), true, 50), results(many(2, 51), true, 51));
    expect(seqs(merged)).toEqual(many(2, 51));
    expect(merged).toMatchObject({next: 51, hasMore: true, total: 7});
  });
  it("a row pushed past the page boundary by one new row stays, with the cursor the tail was read with", () => {
    const merged = mergeFirstQuestionPage(results(many(1, 100).reverse(), true, 1), results(many(52, 101).reverse(), true, 52));
    expect(seqs(merged)).toContain(51);
    expect(new Set(seqs(merged)).size).toBe(seqs(merged).length);
    expect(seqs(merged)).toEqual(many(1, 101).reverse());
    expect(merged.next).toBe(1);
  });
  it("past 300 rows the far end drops and the list continues after the last kept row; deeper rows stay", () => {
    const merged = mergeFirstQuestionPage(results(many(1, 300), true, 300), results([301, ...many(1, 49)], true, 49));
    expect(merged.items).toHaveLength(300);
    expect(seqs(merged)).toContain(250);
    expect(merged.items.at(-1)!.accepted_sequence).toBe(299);
    expect(merged.next).toBe(299);
    expect(merged.hasMore).toBe(true);
  });
});

describe("the Questions view, first paint", () => {
  const controller = {
    async questionBatches() { return page([], false); }, async refreshQuestionCount() {}, currentQuestion: (message: Message) => message, questionGone: () => false, retainMessageWindow:()=>undefined, releaseMessageWindow:()=>undefined,
    async submitQuestionBatch() { throw new Error("no"); }, async dismissQuestionBatch() { throw new Error("unused"); }, async withdrawQuestionBatch() { throw new Error("no"); }, recordQuestionResult() {}, async refreshQuestionMessage() { return undefined; }
  } as QuestionsController;
  const snapshot = {project: {project_id: "prj_test"}, caller: {role: "operator", member_id: "mem_human"}, channels: [{id: "chn_global", name: "global", status: "active"}], members: []} as unknown as RoomSnapshot;
  const markup = renderToStaticMarkup(createElement(QuestionsView, {snapshot, revision: undefined, controller, store: new QuestionStore(() => new MemoryStorage(), "prj_test", "mem_human"),
    memberByID: new Map<string, Member>(), open: async () => true, openMessage: () => {}}));

  it("offers exactly the two tabs, Needs your answer first and pressed", () => {
    expect(markup).toMatch(/aria-pressed="true"[^>]*>Needs your answer/);
    expect(markup).toMatch(/aria-pressed="false"[^>]*>Answered/);
    expect(markup).not.toMatch(/Withdrawn/);
  });

  it("says it is loading until the first page arrives", () => {
    expect(markup).toContain("Loading…");
    expect(markup).toContain('aria-label="Questions"');
  });

  it("keeps the controls and removes the description", () => {
    expect(markup).toContain('aria-label="Show"');
    expect(markup).not.toContain("Question batches waiting for you and the ones you answered.");
  });
});

describe("opening Questions on a phone", () => {
  it("focus goes to the switch's selected half, and waits while the switch has not rendered", () => {
    const calls: string[] = [];
    const selector: string[] = [];
    const half = {focus: () => calls.push("half")};
    expect(focusSelectedHalf({querySelector: () => null})).toBe(false);
    expect(focusSelectedHalf({querySelector: (q) => { selector.push(q); return half; }})).toBe(true);
    expect(calls).toEqual(["half"]);
    expect(selector[0]).toContain('[aria-pressed="true"]');
  });
  it("the switch group is named Questions on a phone, so the view is still announced", () => {
    expect(questionsSwitchName(true)).toBe("Questions");
    expect(questionsSwitchName(false)).toBe("Show");
  });
});
