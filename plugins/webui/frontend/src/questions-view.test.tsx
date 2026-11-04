import {createElement} from "react";
import {renderToStaticMarkup} from "react-dom/server";
import {describe, expect, it} from "vitest";
import {QuestionStore} from "./question-batch";
import {MemoryStorage} from "./question-fixtures";
import {QuestionsView, readQueueRange, type QuestionsController} from "./questions-view";
import type {Member, Message, QuestionBatchPage, RoomSnapshot} from "./types";

const item = (sequence: number): Message => ({id: `msg_${sequence}`, accepted_sequence: sequence, sender_member_id: "mem_codex", channel_id: "chn_global", recipient_member_ids: ["mem_human"],
  content: {format: "text/plain", text: "q"}, priority: "normal", created_at: "2026-01-01T00:00:00Z", question_batch: null});
const page = (sequences: number[], hasMore: boolean, total = 99): QuestionBatchPage => ({items: sequences.map(item), next_after_sequence: sequences.at(-1) ?? 0, has_more: hasMore, total});

describe("reading a queue from its start", () => {
  it("one page when nothing was loaded before", async () => {
    const reads: number[] = [];
    const result = await readQueueRange(async (after) => { reads.push(after); return page([3, 4], true); }, undefined);
    expect(reads).toEqual([0]);
    expect(result).toMatchObject({next: 4, hasMore: true, total: 99});
    expect(result.items.map((message) => message.accepted_sequence)).toEqual([3, 4]);
  });

  it("keeps the range the reader had loaded, page by page from the previous cursor", async () => {
    const pages = new Map([[0, page([1, 2], true)], [2, page([3, 4], true)], [4, page([5, 6], false)]]);
    const reads: number[] = [];
    const result = await readQueueRange(async (after) => { reads.push(after); return pages.get(after)!; }, 4);
    expect(reads).toEqual([0, 2]);
    expect(result.items.map((message) => message.accepted_sequence)).toEqual([1, 2, 3, 4]);
    expect(result).toMatchObject({next: 4, hasMore: true});
  });

  it("stops when the queue ends before the loaded range", async () => {
    const result = await readQueueRange(async () => page([1], false), 50);
    expect(result).toMatchObject({hasMore: false, next: 1});
  });

  it("refuses a page that does not move forward", async () => {
    await expect(readQueueRange(async (after) => after === 0 ? page([5], true) : page([5], true), 9)).rejects.toThrow("invalid question cursor");
  });
});

describe("the Questions view, first paint", () => {
  const controller = {
    async questionBatches() { return page([], false); }, async refreshQuestionCount() {}, currentQuestion: (message: Message) => message, questionGone: () => false, retainMessageWindow:()=>undefined, releaseMessageWindow:()=>undefined,
    async submitQuestionBatch() { throw new Error("no"); }, async withdrawQuestionBatch() { throw new Error("no"); }, recordQuestionResult() {}, async refreshQuestionMessage() { return undefined; }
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
});
