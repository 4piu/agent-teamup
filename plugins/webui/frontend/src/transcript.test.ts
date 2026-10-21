import {describe, expect, it} from "vitest";
import {appendOlder, entryKey, type ConversationItem, type Entry, type LogTurn, type NativeTurn} from "./conversation";
import {buildRows, cancelRestore, enterSends, firstWords, processCount, queuedItems, scrollPlan, sendLabel, toolSummary, transcriptEntries, TurnEndAnnouncer, workingNow,
  type KeyLike, type QueuedItem, type Row, type RowContext} from "./transcript";
import type {WorkerBindingSummary} from "./types";

const T0 = "2026-10-18T10:00:00Z", T1 = "2026-10-18T10:01:00Z";
const turn = (id: string, extra: Partial<LogTurn> = {}): LogTurn => ({turn_id: id, trigger: "direct", author_member_id: "mem_self", state: "ended", disposition: "completed", control_events: [], text_bytes: 5, created_at: T0, ...extra});
const native = (key: string, items: ConversationItem[], extra: Partial<NativeTurn> = {}): NativeTurn => ({key, inputs: [], items, running: false, started_at: T0, ended_at: T1, ...extra});
const text = (value: string, truncated = false) => ({text: value, truncated, bytes: value.length});
const entry = (at: string, extra: Partial<Entry> = {}): Entry => ({source: "joined", trigger: "direct", turns: [turn("trn_a")], native: native("n1", []), disposition: "completed", at, ...extra});
const tool = (id: string, extra: Partial<NonNullable<ConversationItem["tool"]>> = {}): ConversationItem => ({id, kind: "tool", tool: {name: "bash", status: "completed", ...extra}});
const context = (extra: Partial<RowContext> = {}): RowContext => ({selfID: "mem_self", nameOf: (id) => ({mem_coord: "Coordinator"} as Record<string, string>)[id], workerName: "Worker", formatTime: (value) => `@${value.slice(11, 16)}`, roomActions: {}, ...extra});
const rowsOf = (entries: Entry[], extra: Partial<RowContext> = {}, history = {available: true} as {available: boolean; unavailable?: {code: string; summary: string}}) => buildRows(entries, history, context(extra));
const kinds = (rows: Row[]) => rows.map((row) => row.kind);

describe("the derived order", () => {
  it("reverses the newest-first state into oldest-first rows", () => {
    const entries = [entry("c", {native: native("n3", [])}), entry("b", {native: native("n2", [])}), entry("a", {native: native("n1", [])})];
    expect(transcriptEntries(entries).map(entryKey)).toEqual(["n:n1", "n:n2", "n:n3"]);
  });
  it("prepends the reverse of a newly loaded older page, keeping the loaded entries", () => {
    const loaded = [entry("c", {native: native("n3", [])}), entry("b", {native: native("n2", [])})];
    const older = [entry("a2", {native: native("n1b", [])}), entry("a1", {native: native("n1a", [])})];
    expect(transcriptEntries(appendOlder(loaded, older)).map(entryKey)).toEqual(["n:n1a", "n:n1b", "n:n2", "n:n3"]);
  });
  it("replaces an entry with a key already present, in place, never twice", () => {
    const loaded = [entry("c", {native: native("n3", [])}), entry("b", {native: native("n2", [], {running: true})})];
    const merged = appendOlder(loaded, [entry("b", {native: native("n2", [], {running: false})}), entry("a", {native: native("n1", [])})]);
    expect(merged.map(entryKey)).toEqual(["n:n3", "n:n2", "n:n1"]);
    expect(merged[1].native?.running).toBe(false);
  });
  it("lists a record once when a refresh left its strip entry beside the native turn that took it", () => {
    const strip = entry("a", {source: "log_only", native: null, turns: [turn("trn_x", {state: "submitted"})]});
    const joined = entry("b", {turns: [turn("trn_x")], native: native("n1", [{id: "p", kind: "prompt", display_text: text("hello")}])});
    const entries = [joined, strip];
    expect(transcriptEntries(entries)).toEqual([joined]);
    expect(queuedItems(entries, () => "You")).toEqual([]);
    expect(rowsOf(entries).filter((row) => row.kind === "sender")).toHaveLength(1);
  });
});

describe("the rows", () => {
  it("shows sender bubbles with display_text, never the transport header, and the worker's reply", () => {
    const rows = rowsOf([entry(T1, {turns: [turn("trn_a")], native: native("n1", [
      {id: "p", kind: "prompt", text: text("[Teamup direct message chat_1 from You]\nraw"), display_text: text("Please verify")},
      {id: "r", kind: "assistant", text: text("**Done**")}])})]);
    expect(rows.find((row) => row.kind === "sender")).toMatchObject({author: "You", self: true, text: {text: "Please verify"}, unmatched: false});
    expect(JSON.stringify(rows.filter((row) => row.kind === "sender"))).not.toContain("Teamup direct message");
    const bare = rowsOf([entry(T1, {native: native("n1", [{id: "p", kind: "prompt", text: text("[Teamup direct message chat_1 from You]\nraw")}])})]);
    expect(bare[0]).toMatchObject({kind: "sender", text: {text: ""}});
    expect(rows.find((row) => row.kind === "assistant")).toMatchObject({text: {text: "**Done**"}});
  });
  it("labels an unmatched header as delivered and names a coordinator author", () => {
    const rows = rowsOf([entry(T1, {turns: [turn("trn_a", {author_member_id: "mem_coord"})], native: native("n1", [{id: "p", kind: "prompt", text: text("raw"), display_text: text("raw"), header_unmatched: true}])})]);
    expect(rows[0]).toMatchObject({kind: "sender", author: "Coordinator", unmatched: true, self: false});
  });
  it("marks a steered submission inside its turn", () => {
    const rows = rowsOf([entry(T1, {turns: [turn("trn_a"), turn("trn_b", {steered_into: "n1"})], native: native("n1", [
      {id: "p1", kind: "prompt", display_text: text("first")}, {id: "p2", kind: "prompt", display_text: text("second")}])})]);
    expect(rows.filter((row) => row.kind === "sender").map((row) => row.kind === "sender" && row.steered)).toEqual([false, true]);
  });
  it("shows wake, setup and self-started turns as centred lines that open to the raw prompt", () => {
    const wake = entry("w", {trigger: "wake", native: native("n1", [{id: "p", kind: "prompt", text: text("Wake text")}]), at: T0});
    const setup = entry(T0, {trigger: "onboarding", native: native("n2", [{id: "p", kind: "prompt", text: text("Setup text")}])});
    const self = entry(T0, {trigger: "self", native: native("n3", [])});
    const rows = rowsOf([self, setup, wake]);
    expect(rows.filter((row) => row.kind === "event")).toEqual([
      {kind: "event", id: "n:n1:event", label: "Woken by the room · @10:00", raw: "Wake text"},
      {kind: "event", id: "n:n2:event", label: "Setup · @10:00", raw: "Setup text"},
      {kind: "event", id: "n:n3:event", label: "Started by Worker · @10:00", raw: undefined}]);
    expect(kinds(rows)).not.toContain("sender");
  });
  it("groups consecutive tool calls inside one native turn only", () => {
    const rows = rowsOf([
      entry(T0, {native: native("n1", [tool("t1"), tool("t2"), {id: "r", kind: "assistant", text: text("mid")}, tool("t3")])}),
      entry(T1, {native: native("n2", [tool("t4")])})].reverse());
    const groups = rows.filter((row): row is Extract<Row, {kind: "tools"}> => row.kind === "tools");
    expect(groups.map((row) => row.items.map((item) => item.id))).toEqual([["t1", "t2"], ["t3"], ["t4"]]);
  });
  it("shows errors, cancellations and empty replies as short lines", () => {
    const rows = rowsOf([entry(T1, {native: native("n1", [{id: "e", kind: "error", text: text("boom")}, {id: "c", kind: "cancelled"}, {id: "m", kind: "empty_reply", derived: true}])})]);
    expect(rows.filter((row) => row.kind === "note")).toMatchObject([{tone: "warn", text: "boom"}, {tone: "muted", text: "The turn was cancelled."}, {tone: "muted", text: "No reply was recorded for this turn."}]);
  });
  it("says how many earlier steps of a turn the manager left out, once, before its steps", () => {
    const omitted = (count: number | undefined) => {
      const kept = native("n1", [tool("t1"), {id: "r", kind: "assistant", text: text("done")}]);
      return rowsOf([entry(T1, {native: {...kept, omitted_items: count, started_at: T0}})]);
    };
    const rows = omitted(7);
    expect(rows.filter((row) => row.kind === "note")).toMatchObject([{tone: "muted", text: "7 earlier steps not shown"}]);
    expect(kinds(rows).slice(0, 2)).toEqual(["note", "tools"]);
    expect(omitted(1).filter((row) => row.kind === "note")).toMatchObject([{text: "1 earlier step not shown"}]);
    expect(omitted(0).filter((row) => row.kind === "note")).toEqual([]);
    expect(omitted(undefined).filter((row) => row.kind === "note")).toEqual([]);
  });
  it("keeps rejected and cancelled records as muted lines, and puts history-unavailable first", () => {
    const rows = rowsOf([
      entry("c", {source: "log_only", native: null, turns: [turn("trn_c", {state: "cancelled_before_submit", reject_reason: "cancelled_by_author"})]}),
      entry("b", {source: "log_only", native: null, turns: [turn("trn_b", {state: "rejected", reject_reason: "worker_busy"})]})], {}, {available: false, unavailable: {code: "x", summary: "the worker is stopped"}});
    expect(rows.map((row) => row.kind === "note" || row.kind === "notice" ? row.text : row.kind)).toEqual([
      "History unavailable: the worker is stopped", "Message from You was not delivered (worker busy)", "Message from You was cancelled before sending"]);
  });
});

describe("the turn end", () => {
  const ended = (actions: Record<string, unknown>) => rowsOf([entry(T1)], {roomActions: actions as RowContext["roomActions"]}).find((row) => row.kind === "end") as Extract<Row, {kind: "end"}>;
  it("reads the room actions only from a completed read", () => {
    expect(ended({"n:n1": {sent: [{messageID: "m", channelID: "c"}], acknowledged: [{messageID: "a"}, {messageID: "b"}, {messageID: "c"}]}}).text).toBe("Ended · sent 1, acknowledged 3");
    expect(ended({"n:n1": {sent: [], acknowledged: []}}).text).toBe("Ended · no room action");
  });
  it("says unknown while the read is pending and after it failed, never none", () => {
    expect(ended({}).text).toBe("Ended · room actions unknown");
    expect(ended({"n:n1": "unknown"}).text).toBe("Ended · room actions unknown");
  });
  it("follows the disposition, the raw unmapped value and control events, and has no divider while running", () => {
    const failed = rowsOf([entry(T1, {disposition: "failed", turns: [turn("trn_a", {disposition: "failed", control_events: [{kind: "stop_task", at: T1, result: "applied"}]})]})]).find((row) => row.kind === "end") as Extract<Row, {kind: "end"}>;
    expect(failed).toMatchObject({text: "Failed · room actions unknown", tone: "warn", events: ["Stop requested @10:01 (applied)"]});
    const unmapped = rowsOf([entry(T1, {disposition: "unmapped", native: native("n1", [], {native_terminal: "weird_stop"})})]).find((row) => row.kind === "end") as Extract<Row, {kind: "end"}>;
    expect(unmapped.text).toBe("weird_stop · room actions unknown");
    expect(kinds(rowsOf([entry(T1, {native: native("n1", [], {running: true})})]))).not.toContain("end");
  });
  it("announces each turn end once, and not those over when the panel opened", () => {
    const announcer = new TurnEndAnnouncer();
    const over = rowsOf([entry(T0, {native: native("n0", [])})]);
    expect(announcer.observe(over)).toBeUndefined();
    const running = rowsOf([entry(T1, {native: native("n1", [], {running: true})}), entry(T0, {native: native("n0", [])})]);
    expect(announcer.observe(running)).toBeUndefined();
    const finished = rowsOf([entry(T1, {native: native("n1", [])}), entry(T0, {native: native("n0", [])})]);
    expect(announcer.observe(finished)).toBe("Turn ended · room actions unknown");
    expect(announcer.observe(finished)).toBeUndefined();
  });
});

describe("tool rows", () => {
  it("summarises status, a one-line argument preview and the result", () => {
    expect(toolSummary(tool("t", {arguments: text("go test ./...\nsecond line"), exit_code: 0}))).toEqual({icon: "ok", status: "exit 0", preview: "go test ./..."});
    expect(toolSummary(tool("t", {exit_code: 2}))).toMatchObject({icon: "fail", status: "exit 2"});
    expect(toolSummary(tool("t", {status: "failed"}))).toMatchObject({icon: "fail", status: "failed"});
    expect(toolSummary(tool("t", {status: "running"}))).toMatchObject({icon: "run", status: "running…"});
    expect(toolSummary(tool("t", {arguments: text("x".repeat(200))})).preview).toHaveLength(81);
  });
});

describe("what is going on now", () => {
  it("shows working while the latest native turn is running, with its live tool", () => {
    const live = tool("t2", {status: "running"});
    expect(workingNow([entry(T1, {native: native("n2", [tool("t1"), live], {running: true})}), entry(T0)])).toEqual({live});
    expect(workingNow([entry(T1, {native: native("n2", [], {running: true})})])).toEqual({live: undefined});
    expect(workingNow([entry(T1), entry(T0, {native: native("n0", [], {running: true})})])).toBeUndefined();
    expect(workingNow([entry(T1, {source: "log_only", native: null, turns: [turn("trn_p", {state: "pending"})]})])).toBeUndefined();
  });
  it("counts processes only for a non-zero summary", () => {
    const binding = (processes: number, unclassified = 0) => ({process_summary: {processes, unclassified, helpers: 4, scanned_at: T0, scan_age_seconds: 1, stale_after_seconds: 60}}) as WorkerBindingSummary;
    expect(processCount(undefined)).toBe(0);
    expect(processCount({} as WorkerBindingSummary)).toBe(0);
    expect(processCount(binding(0, 0))).toBe(0);
    expect(processCount(binding(2, 1))).toBe(3);
  });
});

describe("Enter in the composer", () => {
  const key = (extra: Partial<KeyLike> = {}): KeyLike => ({key: "Enter", shiftKey: false, altKey: false, ctrlKey: false, metaKey: false, repeat: false, ...extra});
  it("sends on a plain Enter", () => expect(enterSends(key(), false)).toBe(true));
  it("does not send for other keys, Shift+Enter or any modifier", () => {
    expect(enterSends(key({key: "a"}), false)).toBe(false);
    for (const modifier of ["shiftKey", "altKey", "ctrlKey", "metaKey"] as const) expect(enterSends(key({[modifier]: true}), false)).toBe(false);
  });
  it("ignores Enter while composing, with keyCode 229 and on repeat", () => {
    expect(enterSends(key({isComposing: true}), false)).toBe(false);
    expect(enterSends(key({keyCode: 229}), false)).toBe(false);
    expect(enterSends(key({repeat: true}), false)).toBe(false);
  });
  it("inserts a newline on a coarse pointer, where only the button sends", () => expect(enterSends(key(), true)).toBe(false));
  it("labels the button from the authoritative turn state", () => {
    expect(sendLabel("idle")).toBe("Send");
    expect(sendLabel("working")).toBe("Queue");
    expect(sendLabel(undefined)).toBe("Queue");
  });
});

describe("the Queued strip", () => {
  const strip = (id: string, extra: Partial<LogTurn>, at = T0) => entry(at, {source: "log_only", native: null, turns: [turn(id, {state: "pending", display_text: text(`message ${id}`), created_at: at, ...extra})]});
  const items = (entries: Entry[]) => queuedItems(entries, (id) => id ?? "unknown");
  it("lists waiting, delivering, queued-in-the-harness and uncertain messages in queue order", () => {
    const list = items([strip("d", {state: "submitted", delivery: "uncertain"}, "2026-10-18T10:04:00Z"), strip("c", {state: "submitted", delivery: "admitted"}, "2026-10-18T10:03:00Z"), strip("b", {delivery: "attempting"}, "2026-10-18T10:02:00Z"), strip("a", {})]);
    expect(list.map((item) => [item.turnID, item.line])).toEqual([["a", "Waiting"], ["b", "Delivering…"], ["c", "Queued in the harness"], ["d", "Might not have been delivered"]]);
  });
  it("leaves out a correlated record whose text is gone, even when it appears log-only", () => {
    const gone = strip("g", {state: "submitted", display_text: undefined});
    expect(items([gone])).toEqual([]);
    expect(rowsOf([gone], {}, {available: false, unavailable: {code: "x", summary: "stopped"}}).map((row) => row.kind)).toEqual(["notice", "note", "end"]);
  });
  it("leaves out correlated, ended, rejected and cancelled records", () => {
    expect(items([strip("e", {state: "ended"}), strip("r", {state: "rejected"}), strip("x", {state: "cancelled_before_submit"}), entry(T1)])).toEqual([]);
  });
  it("names a message by its first words", () => {
    expect(firstWords("  one two three four five six seven ")).toBe("one two three four five…");
    expect(firstWords("short one")).toBe("short one");
  });
  const item = (value: string, truncated = false): QueuedItem => ({turnID: "t", state: "waiting", text: text(value, truncated), author: "You", at: T0, line: "Waiting"});
  it("puts a cancelled message back only into an empty composer", () => {
    expect(cancelRestore("", item("hello"))).toEqual({draft: "hello"});
    expect(cancelRestore("  ", item("hello"))).toEqual({draft: "hello"});
    expect(cancelRestore("my draft", item("hello"))).toEqual({draft: "my draft", notice: "Cancelled; your current draft was kept."});
    expect(cancelRestore("", item("hel", true))).toEqual({draft: "", notice: "Cancelled; the message was too long to put back."});
  });
});

describe("scrolling", () => {
  it("opens at the bottom and follows new rows only for a reader at the bottom", () => {
    expect(scrollPlan({atBottom: false}, {first: "a", last: "b"})).toBe("bottom");
    expect(scrollPlan({atBottom: true, first: "a", last: "b"}, {first: "a", last: "c"})).toBe("bottom");
    expect(scrollPlan({atBottom: false, first: "a", last: "b"}, {first: "a", last: "c"})).toBe("keep");
  });
  it("keeps the reader's row when older rows are prepended, even from the bottom", () => {
    expect(scrollPlan({atBottom: false, first: "b", last: "c"}, {first: "a", last: "c"})).toBe("anchor");
    expect(scrollPlan({atBottom: true, first: "b", last: "c"}, {first: "a", last: "c"})).toBe("anchor");
  });
});
