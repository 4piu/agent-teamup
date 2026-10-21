import {renderToStaticMarkup} from "react-dom/server";
import {describe, expect, it} from "vitest";
import type {ConversationController, ConversationState, Entry, LogTurn, NativeTurn} from "./conversation";
import type {RoomController} from "./state";
import {ConversationBody} from "./transcript-ui";
import type {Member, WorkerBindingSummary} from "./types";

const T0 = "2026-10-18T10:00:00Z", T1 = "2026-10-18T10:01:00Z";
const text = (value: string, truncated = false) => ({text: value, truncated, bytes: value.length});
const member = {id: "mem_worker", display_name: "Worker One", kind: "agent"} as Member;
const log = (id: string, extra: Partial<LogTurn> = {}): LogTurn => ({turn_id: id, trigger: "direct", author_member_id: "mem_self", state: "ended", control_events: [], text_bytes: 5, created_at: T0, ...extra});
const state = (entries: Entry[], extra: Partial<ConversationState> = {}): ConversationState => ({status: "ready", entries, history: {available: true}, nextCursor: null, loadingOlder: false,
  composer: {sending: false}, actions: {}, full: {}, roomActions: {}, ...extra});
const render = (value: ConversationState, binding: Partial<WorkerBindingSummary> = {turn_state: "idle"}, canSteer = false) => renderToStaticMarkup(
  <ConversationBody conversation={{bindingID: "bnd_1"} as ConversationController} state={value} member={member} binding={binding as WorkerBindingSummary} selfID="mem_self"
    nameOf={() => undefined} canSend canSteer={canSteer} controller={{} as RoomController} onShowMessage={() => undefined} />);
const joined = (items: NativeTurn["items"], extra: Partial<Entry> = {}): Entry => ({source: "joined", trigger: "direct", turns: [log("trn_a")], disposition: "completed", at: T1,
  native: {key: "n1", inputs: [], items, running: false, started_at: T0, ended_at: T1}, ...extra});

describe("the transcript markup", () => {
  it("is a named log, not live, with each bubble a list item carrying its speaker and time", () => {
    const markup = render(state([joined([{id: "p", kind: "prompt", display_text: text("Please verify")}, {id: "r", kind: "assistant", text: text("All good")}])]));
    expect(markup).toContain('role="log"');
    expect(markup).toContain('aria-label="Conversation with Worker One"');
    expect(markup).toContain('aria-live="off"');
    expect(markup).toContain('tabindex="0"');
    expect(markup).toMatch(/<li class="t-row" data-side="sender"[^>]*>.*<span class="visually-hidden">You, [^<]*: <\/span>/);
    expect(markup).toMatch(/<li class="t-row" data-side="worker"[^>]*>.*<span class="visually-hidden">Worker One, [^<]*: <\/span>/);
    expect(markup).toContain(">Ended<");
    expect(markup).not.toMatch(/room actions\s+unknown/);
  });
  it("renders assistant Markdown through the sanitized renderer, so an HTML string is inert", () => {
    const markup = render(state([joined([{id: "r", kind: "assistant", text: text("**bold** <script>alert(1)</script> <img src=x onerror=alert(1)>")}])]));
    expect(markup).toContain("<strong>bold</strong>");
    expect(markup).not.toContain("<script>");
    expect(markup).not.toContain("<img src=x");
    expect(markup).toContain("&lt;script&gt;");
  });
  it("shows sender text as plain text and never the raw prompt", () => {
    const markup = render(state([joined([{id: "p", kind: "prompt", text: text("[Teamup direct message chat_1 from You]\nraw"), display_text: text("<b>hi</b> **no**")}])]));
    expect(markup).toContain("&lt;b&gt;hi&lt;/b&gt; **no**");
    expect(markup).not.toContain("Teamup direct message");
  });
  it("groups tool calls as a disclosure that starts closed", () => {
    const markup = render(state([joined([{id: "t1", kind: "tool", tool: {name: "bash", status: "completed", exit_code: 0}}, {id: "t2", kind: "tool", tool: {name: "grep", status: "completed"}}])]));
    expect(markup).toMatch(/<button[^>]*aria-expanded="false"[^>]*>2 tool calls<\/button>/);
    expect(markup).not.toContain("t-tool-list");
    expect(markup).toContain('data-variant="ghost"');
  });
  it("shows a single tool call as a compact row with its result status", () => {
    const markup = render(state([joined([{id: "t1", kind: "tool", tool: {name: "bash", status: "completed", exit_code: 0, arguments: text("go test ./...")}}])]));
    expect(markup).toContain("<strong>bash</strong>");
    expect(markup).toContain("go test ./...");
    expect(markup).toContain("exit 0");
  });
  it("puts History unavailable at the top of the transcript", () => {
    const markup = render(state([joined([])], {history: {available: false, unavailable: {code: "x", summary: "the worker is stopped"}}}));
    expect(markup.indexOf("History unavailable: the worker is stopped")).toBeGreaterThan(markup.indexOf('role="log"'));
    expect(markup.indexOf("History unavailable")).toBeLessThan(markup.indexOf("Ended"));
  });
});

describe("what is shown above the composer", () => {
  const running = joined([{id: "t1", kind: "tool", live: true, tool: {name: "bash", status: "running", arguments: text("sleep 30")}}], {native: {key: "n1", inputs: [], items: [{id: "t1", kind: "tool", live: true, tool: {name: "bash", status: "running", arguments: text("sleep 30")}}], running: true, started_at: T0}});
  it("shows the worker working with its live tool, and no divider while running", () => {
    const markup = render(state([running]), {turn_state: "working"});
    expect(markup).toContain("Worker One is working… bash: sleep 30");
    expect(markup).not.toContain("t-end");
  });
  it("shows nothing about working or processes for an idle worker with a zero summary", () => {
    const summary = {processes: 0, unclassified: 0, helpers: 3, scanned_at: T0, scan_age_seconds: 5, stale_after_seconds: 60};
    const markup = render(state([joined([])]), {turn_state: "idle", process_summary: summary});
    expect(markup).not.toContain("is working");
    expect(markup).not.toContain("still running");
  });
  it("shows a collapsed process line for a non-zero summary, and reads no scan until it is opened", () => {
    const summary = {processes: 2, unclassified: 1, helpers: 0, scanned_at: T0, scan_age_seconds: 130, stale_after_seconds: 60};
    const markup = render(state([joined([])]), {turn_state: "idle", process_summary: summary});
    expect(markup).toMatch(/aria-expanded="false"[^>]*>3 processes still running · checked 2 min ago<\/button>/);
    expect(markup).not.toContain("Processes</h3>");
  });
});

describe("the composer and the Queued strip", () => {
  const waiting = (id: string, words: string, extra: Partial<LogTurn> = {}): Entry => ({source: "log_only", trigger: "direct", native: null, notes: [], at: T1,
    turns: [log(id, {state: "pending", display_text: text(words), ...extra})]});
  it("labels the button Send when idle and Queue when the worker is working", () => {
    expect(render(state([]), {turn_state: "idle"})).toContain(">Send</button>");
    expect(render(state([]), {turn_state: "working"})).toContain(">Queue</button>");
  });
  it("is read-only and aria-disabled, never disabled, while a message is being admitted", () => {
    const busy = render(state([], {composer: {sending: true}}));
    const area = busy.match(/<textarea[^>]*>/)![0];
    expect(area).toContain("readOnly");
    expect(area).toContain('aria-disabled="true"');
    expect(area).not.toMatch(/\sdisabled=/);
    const idle = render(state([])).match(/<textarea[^>]*>/)![0];
    expect(idle).not.toContain("readOnly");
    expect(idle).not.toContain("aria-disabled");
  });
  it("lists waiting messages in a labelled strip with accessible action names, and says once that they run after the turn", () => {
    const markup = render(state([waiting("b", "second message to send now please"), waiting("a", "first message")]));
    expect(markup).toContain("<h3");
    expect(markup.match(/Messages run after the current turn\./g)).toHaveLength(1);
    expect(markup).toContain('aria-label="Cancel message: first message"');
    expect(markup).toContain('aria-label="Cancel message: second message to send now…"');
    expect(markup.indexOf("first message")).toBeLessThan(markup.indexOf("second message"));
    expect(markup).not.toContain("Waiting for the current turn");
    expect(markup).toContain('class="ui-list-row queued-item"');
    expect(markup).toContain('class="ui-badge"');
    expect(markup).toContain('data-variant="outline"');
    // Every Button look is one a Button accepts; the retired bare variant is not among them.
    const variants = [...markup.matchAll(/data-variant="([^"]*)"/g)].map((match) => match[1]);
    expect(variants.length).toBeGreaterThan(0);
    expect(variants.every((variant) => ["default", "secondary", "outline", "ghost", "destructive", "link"].includes(variant))).toBe(true);
  });
  it("offers Send again and Discard for an uncertain message and none of Cancel", () => {
    const markup = render(state([waiting("u", "maybe sent", {state: "submitted", delivery: "uncertain"})]));
    expect(markup).toContain("Might not have been delivered");
    expect(markup).toContain('aria-label="Send again: maybe sent"');
    expect(markup).toContain('aria-label="Discard message: maybe sent"');
    expect(markup).not.toContain("Cancel message");
  });
  it("shows no Steer unless the capability and the operation are both there", () => {
    expect(render(state([waiting("a", "queued")]), {turn_state: "working"})).not.toContain("Steer");
  });
  it("offers Steer on the FIFO head only, and drops the run-after-the-turn hint where it applies", () => {
    const markup = render(state([waiting("b", "second message"), waiting("a", "first message")]), {turn_state: "working"}, true);
    expect(markup.match(/>Steer<\/button>/g)).toHaveLength(1);
    expect(markup).toContain('aria-label="Steer: first message"');
    expect(markup).not.toContain("Steer: second message");
    expect(markup.indexOf("Steer: first message")).toBeLessThan(markup.indexOf("Cancel message: second message"));
    expect(markup).not.toContain("Messages run after the current turn.");
  });
  it("offers no Steer while the head is being delivered", () => {
    const markup = render(state([waiting("b", "second message"), waiting("a", "first message", {delivery: "attempting"})]), {turn_state: "working"}, true);
    expect(markup).not.toContain(">Steer<");
    expect(markup).toContain(">Delivering</span>");
    expect(markup).not.toContain("Delivering…");
  });
  it("steers the first waiting message even when an uncertain or harness-queued one is ahead of it", () => {
    for (const ahead of [{state: "submitted" as const, delivery: "uncertain"}, {state: "submitted" as const, delivery: "admitted"}]) {
      const markup = render(state([waiting("b", "second message"), waiting("a", "first message"), waiting("u", "older message", ahead)]), {turn_state: "working"}, true);
      expect(markup.match(/>Steer<\/button>/g)).toHaveLength(1);
      expect(markup).toContain('aria-label="Steer: first message"');
    }
  });
});
