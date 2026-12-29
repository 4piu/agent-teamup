import {createElement} from "react";
import {renderToStaticMarkup} from "react-dom/server";
import {describe, expect, it} from "vitest";
import {QuestionStore, type StorageLike} from "./question-batch";
import {QuestionForm, type QuestionController} from "./question-form";
import {batch, MemoryStorage} from "./question-fixtures";
import type {Message, QuestionBatch} from "./types";

const names = (id: string) => ({mem_human: "Boss", mem_codex: "Codex"} as Record<string, string>)[id] ?? id;
const message = (patch: Partial<QuestionBatch> = {}, sender = "mem_codex"): Message => ({id: "msg_q", accepted_sequence: 5, sender_member_id: sender, channel_id: "chn_global",
  recipient_member_ids: ["mem_human"], content: {format: "text/plain", text: "Please decide"}, priority: "normal", created_at: "2026-01-01T00:00:00Z", question_batch: batch(patch)});
const controller: QuestionController = {
  async submitQuestionBatch() { throw new Error("not called in markup"); }, recordQuestionResult() {}, async refreshQuestionMessage() { return undefined; },
  async dismissQuestionBatch() { throw new Error("unused"); }, async withdrawQuestionBatch() { throw new Error("not called in markup"); }
};
function markup(item: Message, options: {viewer?: string; variant?: "inline" | "detail"; archived?: boolean; storage?: StorageLike | undefined; seed?: (store: QuestionStore) => void} = {}) {
  const store = new QuestionStore(() => options.storage, "prj_test", options.viewer ?? "mem_human");
  options.seed?.(store);
  return renderToStaticMarkup(createElement(QuestionForm, {message: item, viewerID: options.viewer ?? "mem_human", channelArchived: options.archived ?? false, names, controller, store,
    variant: options.variant ?? "inline", openMessage: () => {}}));
}

describe("the answerer's form", () => {
  const form = markup(message(), {storage: new MemoryStorage()});

  it("is one form with radios for single choice, checkboxes only for multi-select, and text for every question", () => {
    expect(form.match(/type="radio"/g)).toHaveLength(2);
    expect(form.match(/type="checkbox"/g)).toHaveLength(3);
    expect(form.match(/<textarea/g)).toHaveLength(3);
    expect(form).toContain('aria-label="Answer to question 3"');
    expect(form).toContain('aria-label="Your own answer to question 1"');
  });

  it("labels a recommended choice and starts every choice unselected, with no synthetic Other", () => {
    expect(form).toContain(">Recommended<");
    expect(form).not.toMatch(/\bchecked\b/);
    expect(form).not.toMatch(/Other/);
  });

  it("only a button submits: there is no submit control, so Enter in a field cannot", () => {
    expect(form).not.toMatch(/type="submit"/);
    expect(form).toMatch(/<button[^>]*type="button"[^>]*>Submit answers<\/button>/);
  });

  it("offers the answerer an outline dismissal after Submit in chat and detail, including archived channels", () => {
    for (const variant of ["inline", "detail"] as const) {
      const html = markup(message(), {variant, archived: true});
      expect(html).toMatch(/Submit answers<.*<button[^>]*data-variant="outline"[^>]*>Dismiss questions<\/button>/);
    }
    expect(markup(message(), {viewer: "mem_codex"})).not.toContain("Dismiss questions");
    expect(markup(message(), {viewer: "mem_third"})).not.toContain("Dismiss questions");
  });

  it("offers Clear selection only for a single choice that has one", () => {
    expect(form).not.toContain("Clear selection");
    const chosen = markup(message(), {storage: new MemoryStorage(), seed: (store) => store.setDraft("msg_q", {q1: {choice_ids: ["a"], text: ""}, q2: {choice_ids: ["x"], text: ""}})});
    expect(chosen.match(/Clear selection/g)).toHaveLength(1);
    expect(chosen).toMatch(/type="radio"[^>]*checked/);
  });

  it("draws Clear selection as the small outline button, not as a link", () => {
    const chosen = markup(message(), {storage: new MemoryStorage(), seed: (store) => store.setDraft("msg_q", {q1: {choice_ids: ["a"], text: ""}, q2: {choice_ids: ["x"], text: ""}})});
    const button = chosen.match(/<button[^>]*>Clear selection<\/button>/)![0];
    expect(button).toContain("question-clear");
    expect(button).not.toContain("question-link");
  });

  it("shows the browser-kept draft in the shared fields", () => {
    const drafted = markup(message(), {storage: new MemoryStorage(), seed: (store) => store.setDraft("msg_q", {q3: {choice_ids: [], text: "Keep the CLI wording."}})});
    expect(drafted).toContain("Keep the CLI wording.");
  });

  it("greys Submit with the reason in an archived channel", () => {
    const archived = markup(message(), {storage: new MemoryStorage(), archived: true});
    expect(archived).toMatch(/title="This channel is archived\."/);
    expect(archived).toMatch(/<button[^>]*disabled=""[^>]*>Submit answers<\/button>/);
  });

  it("says when this browser cannot keep the answers across a reload", () => {
    const drafted = markup(message(), {storage: undefined, seed: (store) => store.setDraft("msg_q", {q3: {choice_ids: [], text: "typed"}})});
    expect(drafted).toContain("can&#x27;t keep these answers after a reload");
  });
});

describe("a frozen submission", () => {
  const frozen = (count: number) => markup(message(), {storage: new MemoryStorage(), seed: (store) => {
    for (let index = 0; index < count; index++) store.addPending("msg_q", {answers: [{question_id: "q1", choice_ids: ["a"], text: `answer ${index + 1}`}, {question_id: "q2", choice_ids: ["x"], text: ""}, {question_id: "q3", choice_ids: [], text: `oldest ${index + 1}`}]});
  }});

  it("replaces the form with the frozen answers, an unknown-outcome line and Retry exact", () => {
    const one = frozen(1);
    expect(one).toContain("Submission outcome unknown.");
    expect(one).toContain("Retry exact submission");
    expect(one).toContain("oldest 1");
    expect(one).not.toContain("Submit answers");
    expect(one).not.toContain("Dismiss questions");
    expect(one).not.toContain("<textarea");
  });

  it("shows the oldest submission's answers and how many are unknown when several are frozen", () => {
    const two = frozen(2);
    expect(two).toContain("2 submissions with unknown outcome.");
    expect(two).toContain("oldest 1");
    expect(two).not.toContain("oldest 2");
  });

  it("is not offered to anyone but the answerer of an open batch", () => {
    const closed = markup(message({state: "answered", sequence: 30, closed_by_member_id: "mem_human", closed_at: "2026-01-01T00:01:00Z", reply_status: "sent", reply_message_id: "msg_reply",
      answers: [{question_id: "q1", choice_ids: ["a"], text: ""}, {question_id: "q2", choice_ids: ["x", "z"], text: ""}, {question_id: "q3", choice_ids: [], text: "done"}]}), {storage: new MemoryStorage(), variant: "detail"});
    expect(closed).not.toContain("Retry exact submission");
    expect(closed).not.toContain("Submit answers");
  });
});

describe("everyone else and closed batches", () => {
  it("inline, a non-answerer gets one compact collapsed row naming the answerer and state", () => {
    const row = markup(message({answerer_member_id: "mem_codex"}), {storage: new MemoryStorage(), viewer: "mem_human"});
    expect(row).toContain("3 questions for Codex");
    expect(row).toContain(">waiting<");
    expect(row).toMatch(/aria-expanded="false"/);
    expect(row).toMatch(/<div id="[^"]*-body" hidden=""/);
    expect(row).not.toContain("Submit answers");
  });

  it("a closed batch is compact inline even for its answerer, and reads its answers", () => {
    const closed = markup(message({state: "answered", sequence: 30, closed_by_member_id: "mem_human", closed_at: "2026-01-01T00:01:00Z", reply_status: "sent", reply_message_id: "msg_reply",
      answers: [{question_id: "q1", choice_ids: ["a"], text: ""}, {question_id: "q2", choice_ids: [], text: "none"}, {question_id: "q3", choice_ids: [], text: "line one\nline two"}]}), {storage: new MemoryStorage()});
    expect(closed).toContain(">answered<");
    expect(closed).toContain("Answered by you.");
    expect(closed).toContain("Open the reply");
    expect(closed).toContain("line one\nline two");
  });

  it("an answered batch links its reply, and a withdrawn one says who withdrew it", () => {
    const answered = markup(message({state: "answered", sequence: 30, closed_by_member_id: "mem_human", closed_at: "2026-01-01T00:01:00Z", reply_status: "sent", reply_message_id: "msg_reply", answers: []}), {storage: new MemoryStorage(), variant: "detail"});
    expect(answered).toContain("Answered by you.");
    expect(answered).toContain("Open the reply");
    const withdrawn = markup(message({state: "withdrawn", sequence: 30, closed_by_member_id: "mem_codex", closed_at: "2026-01-01T00:01:00Z"}), {storage: new MemoryStorage(), variant: "detail"});
    expect(withdrawn).toContain("Withdrawn by Codex.");
  });

  it("only the asker of an open batch is offered Withdraw", () => {
    const asker = markup(message({answerer_member_id: "mem_codex"}, "mem_human"), {storage: new MemoryStorage(), variant: "detail"});
    expect(asker).toContain("Withdraw questions");
    const other = markup(message({answerer_member_id: "mem_codex"}), {storage: new MemoryStorage(), variant: "detail"});
    expect(other).not.toContain("Withdraw questions");
    const answerer = markup(message(), {storage: new MemoryStorage(), variant: "detail"});
    expect(answerer).not.toContain("Withdraw questions");
  });

  it("a reload offers only an exact retry of an uncertain Withdraw, never a fresh Withdraw", () => {
    const asker = (seed?: (store: QuestionStore) => void) => markup(message({answerer_member_id: "mem_codex"}, "mem_human"), {storage: new MemoryStorage(), variant: "detail", viewer: "mem_human", seed});
    const fresh = asker();
    expect(fresh).toContain("Withdraw questions");
    expect(fresh).not.toContain("Retry withdraw");
    const reloaded = asker((store) => { store.addPendingClose("msg_q", "withdraw"); });
    expect(reloaded).toContain("Withdraw outcome unknown.");
    expect(reloaded).toContain("Retry withdraw");
    expect(reloaded).not.toContain("Withdraw questions");
  });

  it("renders nothing for a message without a batch", () => {
    const plain = {...message(), question_batch: null};
    expect(markup(plain, {storage: new MemoryStorage()})).toBe("");
  });

  it("shows hostile text only as text", () => {
    const hostile = markup(message({questions: [{id: "q1", prompt: "<img src=x onerror=alert(1)>", multi_select: false, choices: [{id: "a", label: "<script>alert(1)</script>", recommended: false}]}]}), {storage: new MemoryStorage()});
    expect(hostile).not.toContain("<img");
    expect(hostile).not.toContain("<script");
    expect(hostile).toContain("&lt;img");
  });
});
