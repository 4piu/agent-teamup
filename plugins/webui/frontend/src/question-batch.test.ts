import {describe, expect, it} from "vitest";
import {answerPayload, choose, classifyQuestionFailure, cleanupClosed, clearSelection, firstMissing, isBlank, newerBatch, QuestionStore, retryPending,
  setText, submitAnswers, type AnswersPayload, type QuestionActions, type StorageLike} from "./question-batch";
import {HTTPError, TransportResponseLostError} from "./transport";
import {batch, MemoryStorage} from "./question-fixtures";
import type {Message, QuestionAnswer, QuestionBatch, QuestionBatchResult} from "./types";
import {words} from "./words";

// Two tabs share no clock counter: a gap keeps their creation order unambiguous.
const gap = () => new Promise((resolve) => setTimeout(resolve, 5));
const store = (storage: StorageLike | undefined) => new QuestionStore(() => storage, "prj_test", "mem_human");
const payload = (text: string): AnswersPayload => ({answers: [{question_id: "q1", choice_ids: ["a"], text: ""}, {question_id: "q2", choice_ids: ["x"], text: ""},
  {question_id: "q3", choice_ids: [], text}]});
const answered = (sequence = 20): QuestionBatchResult => ({message_id: "msg_q", state: "answered", sequence, reply_status: "sent", reply_message_id: "msg_reply"});
const closed = (state = "answered") => new HTTPError(409, {error: {code: "question_batch_closed", message: "closed", details: {state, sequence: 30}}});

/** A controller double that records each send and answers from a script. */
function actions(script: Array<QuestionBatchResult | Error | ((storage?: MemoryStorage) => QuestionBatchResult | Error)>, storage?: MemoryStorage) {
  const sends: Array<{key: string; payload: AnswersPayload; stored: boolean}> = [];
  const recorded: Array<{result: QuestionBatchResult; answers?: QuestionAnswer[]}> = [];
  const refreshed: string[] = [];
  const double: QuestionActions = {
    async submitQuestionBatch(messageID, key, body) {
      sends.push({key, payload: structuredClone(body), stored: [...(storage?.items.keys() ?? [])].some((item) => item.endsWith(`:${messageID}:${key}`))});
      let next = script.shift();
      if (typeof next === "function") next = next(storage);
      if (!next) throw new Error("unexpected submit");
      if (next instanceof Error) throw next;
      return next;
    },
    recordQuestionResult(_messageID, result, answers) { recorded.push({result, answers}); },
    async refreshQuestionMessage(messageID) { refreshed.push(messageID); return undefined as Message | undefined; }
  };
  return {double, sends, recorded, refreshed};
}

describe("answers", () => {
  it("single choice replaces, multi-select adds and removes, and Clear selection empties", () => {
    const [single, multi] = batch().questions;
    let draft = choose({}, single, "a", true);
    draft = choose(draft, single, "b", true);
    expect(draft.q1.choice_ids).toEqual(["b"]);
    draft = clearSelection(draft, single);
    expect(draft.q1).toEqual({choice_ids: [], text: ""});
    draft = choose(choose(choose(draft, multi, "z", true), multi, "x", true), multi, "z", false);
    expect(draft.q2.choice_ids).toEqual(["x"]);
  });

  it("text never clears a selection, and a selection never clears text", () => {
    const [single] = batch().questions;
    const draft = choose(setText({}, single, "because"), single, "a", true);
    expect(draft.q1).toEqual({choice_ids: ["a"], text: "because"});
    expect(setText(draft, single, "").q1.choice_ids).toEqual(["a"]);
  });

  it("every question needs a choice or non-blank text, judged with the server's whitespace", () => {
    const value = batch();
    expect(firstMissing(value, {})).toBe(0);
    expect(firstMissing(value, {q1: {choice_ids: ["a"], text: ""}, q2: {choice_ids: [], text: "both"}})).toBe(2);
    for (const space of [" \t\n", "\u0085", "\u00a0", "\u3000", "\u2028"]) {
      expect(isBlank(space), JSON.stringify(space)).toBe(true);
      expect(firstMissing(value, {q1: {choice_ids: ["a"], text: ""}, q2: {choice_ids: ["x"], text: ""}, q3: {choice_ids: [], text: space}})).toBe(2);
    }
    // A choice ID the question does not have is no answer.
    expect(firstMissing(value, {q1: {choice_ids: ["gone"], text: ""}})).toBe(0);
    expect(firstMissing(value, {q1: {choice_ids: [], text: "custom only"}, q2: {choice_ids: ["y"], text: ""}, q3: {choice_ids: [], text: "x"}})).toBeUndefined();
  });

  it("the payload keeps question and choice order, exact text, and duplicate labels apart by ID", () => {
    const text = "  Keep the CLI wording.\nSecond line — ✓ kept as typed.  ";
    const body = answerPayload(batch(), {q3: {choice_ids: [], text}, q2: {choice_ids: ["z", "y"], text: "\t "}, q1: {choice_ids: ["b", "a"], text: ""}});
    expect(body).toEqual({answers: [
      {question_id: "q1", choice_ids: ["a"], text: ""},
      {question_id: "q2", choice_ids: ["y", "z"], text: ""},
      {question_id: "q3", choice_ids: [], text}
    ]});
  });
});

describe("forward-only copies", () => {
  it("the higher sequence wins, an equal one takes the incoming copy, and no copy erases a batch", () => {
    const open = batch({sequence: 10}), done = batch({sequence: 20, state: "answered"});
    expect(newerBatch(done, open)).toBe(done);
    expect(newerBatch(open, done)).toBe(done);
    const again = batch({sequence: 20, state: "answered"});
    expect(newerBatch(done, again)).toBe(again);
    expect(newerBatch(done, null)).toBe(done);
    expect(newerBatch(done, undefined)).toBe(done);
    expect(newerBatch(undefined, null)).toBeNull();
  });
});

describe("failures", () => {
  it("are uncertain only when the response was lost", () => {
    expect(classifyQuestionFailure(new TransportResponseLostError())).toEqual({kind: "uncertain"});
    expect(classifyQuestionFailure(closed("withdrawn"))).toEqual({kind: "closed", state: "withdrawn", sequence: 30});
    expect(classifyQuestionFailure(new HTTPError(404, {error: {code: "not_found", message: "message not found"}}))).toEqual({kind: "gone"});
    for (const code of ["channel_archived", "channel_busy"]) expect(classifyQuestionFailure(new HTTPError(409, {error: {code, message: code}})).kind).toBe("refused");
    expect(classifyQuestionFailure(new HTTPError(400, {error: {code: "invalid_request", message: "answers are over 4096 bytes"}})))
      .toEqual({kind: "refused", message: words("failure.rejected")});
  });
});

describe("browser records for question drafts and submissions", () => {
  it("keeps one mutable draft and one immutable record per Submit, under separate storage keys", () => {
    const storage = new MemoryStorage();
    const tab = store(storage);
    tab.setDraft("msg_q", {q3: {choice_ids: [], text: "draft"}});
    const record = tab.addPending("msg_q", payload("frozen"));
    expect([...storage.items.keys()].sort()).toEqual([`qa-draft:prj_test:mem_human:msg_q`, `qa-pending:prj_test:mem_human:msg_q:${record.key}`]);
    expect(JSON.parse(storage.getItem(`qa-pending:prj_test:mem_human:msg_q:${record.key}`)!)).toEqual(record);
    expect(Object.keys(record).sort()).toEqual(["created_at", "key", "payload"]);
    // Records are scoped to project, answerer and message.
    expect(new QuestionStore(() => storage, "prj_other", "mem_human").pending("msg_q")).toEqual([]);
    expect(new QuestionStore(() => storage, "prj_test", "mem_other").draft("msg_q")).toEqual({});
    expect(tab.pending("msg_other")).toEqual([]);
  });

  it("an ordinary draft write in another tab never erases a frozen submission", () => {
    const storage = new MemoryStorage();
    const tabA = store(storage), tabB = store(storage);
    tabA.setDraft("msg_q", {q3: {choice_ids: [], text: "first"}});
    const loadedByB = tabB.draft("msg_q");
    const record = tabA.addPending("msg_q", payload("first"));
    tabB.setDraft("msg_q", {...loadedByB, q3: {choice_ids: [], text: "edited in B"}});
    const reloadedA = store(storage);
    expect(reloadedA.pending("msg_q")).toEqual([record]);
    expect(reloadedA.draft("msg_q").q3.text).toBe("edited in B");
  });

  it("writes the frozen record before its request leaves", async () => {
    const storage = new MemoryStorage();
    const {double, sends} = actions([new TransportResponseLostError()], storage);
    expect(await submitAnswers(store(storage), double, "msg_q", payload("x"))).toEqual({kind: "uncertain"});
    expect(sends[0].stored).toBe(true);
  });

  it("Retry exact resends each record as itself, oldest first, and never makes a new key", async () => {
    const storage = new MemoryStorage();
    const tab = store(storage);
    const {double, sends} = actions([new TransportResponseLostError(), new TransportResponseLostError(), new TransportResponseLostError(), answered()], storage);
    await submitAnswers(tab, double, "msg_q", payload("first"));
    const first = tab.pending("msg_q")[0];
    expect(await retryPending(tab, double, "msg_q")).toEqual({kind: "uncertain"});
    expect(sends.map((send) => send.key)).toEqual([first.key, first.key]);
    expect(sends[1].payload).toEqual(first.payload);
    // A second tab's deliberate Submit adds its own record; Retry exact
    // follows creation order and stops at the first definite outcome.
    await gap();
    const second = store(storage).addPending("msg_q", payload("second"));
    expect(await retryPending(tab, double, "msg_q")).toMatchObject({kind: "answered"});
    expect(sends.slice(2).map((send) => send.key)).toEqual([first.key, second.key]);
    expect(storage.items.size).toBe(0);
  });

  it("two deliberate submits: one commits, the other is closed, and both are cleaned up", async () => {
    const storage = new MemoryStorage();
    const tabA = store(storage), tabB = store(storage);
    const a = actions([answered()], storage), b = actions([closed()], storage);
    tabB.setDraft("msg_q", {q3: {choice_ids: [], text: "B's text"}});
    expect(await submitAnswers(tabA, a.double, "msg_q", payload("A"))).toMatchObject({kind: "answered"});
    expect(await submitAnswers(tabB, b.double, "msg_q", payload("B"))).toEqual({kind: "closed", state: "answered", sequence: 30});
    expect(a.sends[0].key).not.toBe(b.sends[0].key);
    expect(storage.items.size).toBe(0);
    expect(b.refreshed).toEqual(["msg_q"]);
  });

  it("a closed conflict removes the draft and every record at once", async () => {
    const storage = new MemoryStorage();
    const tab = store(storage);
    tab.setDraft("msg_q", {q3: {choice_ids: [], text: "typed"}});
    const {double} = actions([closed("withdrawn")], storage);
    expect(await submitAnswers(tab, double, "msg_q", payload("typed"))).toMatchObject({kind: "closed", state: "withdrawn"});
    expect(tab.draft("msg_q")).toEqual({});
    expect(tab.pending("msg_q")).toEqual([]);
  });

  it("a known non-commit removes only its own record and keeps the draft", async () => {
    const storage = new MemoryStorage();
    const tab = store(storage);
    tab.setDraft("msg_q", {q3: {choice_ids: [], text: "keep me"}});
    const {double} = actions([new TransportResponseLostError(), new HTTPError(409, {error: {code: "channel_archived", message: "the channel is archived"}})], storage);
    await submitAnswers(tab, double, "msg_q", payload("first"));
    const [first] = tab.pending("msg_q");
    await gap();
    const second = store(storage).addPending("msg_q", payload("second"));
    expect(await retryPending(tab, double, "msg_q")).toEqual({kind: "refused", message: words("room.error.channel_archived")});
    expect(tab.pending("msg_q")).toEqual([second]);
    expect(tab.pending("msg_q")).not.toContainEqual(first);
    expect(tab.draft("msg_q").q3.text).toBe("keep me");
  });

  it("a gone message removes its records", async () => {
    const storage = new MemoryStorage();
    const tab = store(storage);
    tab.setDraft("msg_q", {q3: {choice_ids: [], text: "typed"}});
    const {double} = actions([new HTTPError(404, {error: {code: "not_found", message: "message not found"}})], storage);
    expect(await submitAnswers(tab, double, "msg_q", payload("typed"))).toEqual({kind: "gone"});
    expect(storage.items.size).toBe(0);
  });

  it("success records the frozen answers and cleans up", async () => {
    const storage = new MemoryStorage();
    const tab = store(storage);
    const {double, recorded} = actions([answered(21)], storage);
    expect(await submitAnswers(tab, double, "msg_q", payload("done"))).toEqual({kind: "answered", result: answered(21)});
    expect(recorded).toEqual([{result: answered(21), answers: payload("done").answers}]);
    expect(storage.items.size).toBe(0);
  });

  it("a closed or gone server copy cleans up whatever this browser still holds", () => {
    const storage = new MemoryStorage();
    const tab = store(storage);
    tab.setDraft("msg_q", {q3: {choice_ids: [], text: "typed"}});
    tab.addPending("msg_q", payload("typed"));
    expect(cleanupClosed(tab, "msg_q", batch())).toBe(false);
    expect(storage.items.size).toBe(2);
    expect(cleanupClosed(tab, "msg_q", batch({state: "withdrawn", sequence: 30}))).toBe(true);
    expect(storage.items.size).toBe(0);
    expect(cleanupClosed(tab, "msg_q", batch({state: "withdrawn", sequence: 30}))).toBe(false);
  });

  it("when storage refuses writes, records stay in this page and the store says so", async () => {
    const storage = new MemoryStorage();
    storage.refuseWrites = true;
    const tab = store(storage);
    expect(tab.persistent).toBe(true);
    tab.setDraft("msg_q", {q3: {choice_ids: [], text: "in memory"}});
    expect(tab.persistent).toBe(false);
    expect(tab.draft("msg_q").q3.text).toBe("in memory");
    const {double} = actions([new TransportResponseLostError()], storage);
    expect(await submitAnswers(tab, double, "msg_q", payload("in memory"))).toEqual({kind: "uncertain"});
    expect(tab.pending("msg_q")).toHaveLength(1);
    expect(storage.items.size).toBe(0);
    // No storage at all behaves the same.
    const none = store(undefined);
    none.setDraft("msg_q", {q3: {choice_ids: [], text: "page only"}});
    expect(none.persistent).toBe(false);
    expect(none.draft("msg_q").q3.text).toBe("page only");
  });

  it("a failed removal stays removed in this page", () => {
    const storage = new MemoryStorage();
    const tab = store(storage);
    const record = tab.addPending("msg_q", payload("x"));
    storage.removeItem = () => { throw new Error("storage gone"); };
    tab.removePending("msg_q", record.key);
    expect(tab.pending("msg_q")).toEqual([]);
  });
});

describe("persisting and retrying a withdrawal with an uncertain outcome", () => {
  it("keeps one key under its own record, across a reload in another page", () => {
    const storage = new MemoryStorage();
    const record = store(storage).addPendingClose("msg_q", "withdraw");
    expect([...storage.items.keys()]).toEqual(["qa-withdraw:prj_test:mem_human:msg_q"]);
    const reloaded = store(storage);
    expect(reloaded.pendingClose("msg_q", "withdraw")).toEqual(record);
    expect(reloaded.holds("msg_q")).toBe(true);
    expect(reloaded.pendingClose("msg_other", "withdraw")).toBeUndefined();
    expect(new QuestionStore(() => storage, "prj_other", "mem_human").pendingClose("msg_q", "withdraw")).toBeUndefined();
  });

  it("is ended by a definite result or a terminal copy, and by nothing else", () => {
    const storage = new MemoryStorage();
    const tab = store(storage);
    tab.setDraft("msg_q", {q3: {choice_ids: [], text: "draft"}});
    tab.addPendingClose("msg_q", "withdraw");
    // A draft write never touches it.
    tab.setDraft("msg_q", {q3: {choice_ids: [], text: "edited"}});
    expect(tab.pendingClose("msg_q", "withdraw")).toBeDefined();
    expect(cleanupClosed(tab, "msg_q", batch())).toBe(false);
    expect(tab.pendingClose("msg_q", "withdraw")).toBeDefined();
    tab.clearClose("msg_q", "withdraw");
    expect(tab.pendingClose("msg_q", "withdraw")).toBeUndefined();
    expect(tab.draft("msg_q").q3.text).toBe("edited");
    tab.addPendingClose("msg_q", "withdraw");
    expect(cleanupClosed(tab, "msg_q", batch({state: "withdrawn", sequence: 30}))).toBe(true);
    expect(tab.pendingClose("msg_q", "withdraw")).toBeUndefined();
    expect(storage.items.size).toBe(0);
  });

  it("stays in this page, and says so, when storage refuses writes", () => {
    const storage = new MemoryStorage();
    storage.refuseWrites = true;
    const tab = store(storage);
    const record = tab.addPendingClose("msg_q", "withdraw");
    expect(tab.persistent).toBe(false);
    expect(tab.pendingClose("msg_q", "withdraw")).toEqual(record);
  });
});
