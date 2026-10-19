import {badgeOf, controlEventLabel, entryKey, noteLabel, roomActionText, type ConversationItem, type ConversationState, type Entry, type Excerpt, type LogTurn, type RoomActions} from "./conversation";
import type {WorkerBindingSummary} from "./types";

// The managed worker's conversation as a chat transcript (contract AT-83 §3, §4). Everything here is DOM-free: it turns the
// controller's newest-first entries into oldest-first rows, the Queued strip's items, the working/process lines and the
// composer's key rule, and the panel (transcript-ui.tsx) only draws them.

export function whenText(value: string): string {
  const date = new Date(value);
  if (Number.isNaN(date.valueOf())) return value;
  const time = new Intl.DateTimeFormat(undefined, {timeStyle: "short"}).format(date);
  return date.toDateString() === new Date().toDateString() ? time : `${new Intl.DateTimeFormat(undefined, {month: "short", day: "numeric"}).format(date)}, ${time}`;
}

export interface RowContext {
  selfID?: string;
  nameOf(memberID: string): string | undefined;
  workerName: string;
  formatTime(value: string): string;
  roomActions: ConversationState["roomActions"];
}

export type Row =
  /** A centred line with nothing to open: "History unavailable". */
  | {kind: "notice"; id: string; text: string; tone: "muted" | "warn"}
  /** A room-side turn start ("Woken by the room · 18:02"); it expands to the raw prompt when there is one. */
  | {kind: "event"; id: string; label: string; raw?: string; rawTruncated?: boolean}
  | {kind: "sender"; id: string; author: string; at?: string; text: Excerpt; unmatched: boolean; steered: boolean; self: boolean}
  | {kind: "assistant"; id: string; entry: Entry; item: ConversationItem; text: Excerpt; at?: string}
  /** Consecutive tool calls of one native turn; a group of several shows as "<n> tool calls". */
  | {kind: "tools"; id: string; entry: Entry; items: ConversationItem[]}
  | {kind: "note"; id: string; tone: "muted" | "warn"; text: string; at?: string}
  | {kind: "end"; id: string; entry: Entry; text: string; tone: "ok" | "warn" | "neutral"; events: string[]; notes: string[]; actions?: RoomActions};

/**
 * A turn record the Queued strip owns (§2 states 1 to 3). `state` alone is not enough: a submitted record belongs here only while
 * the manager still holds its text, which `delivery` says (attempting, admitted, uncertain). A submitted record with no delivery
 * is correlated and its text is gone, so it is not queued even when native history is unavailable.
 */
export const isQueuedTurn = (turn: LogTurn) => turn.state === "pending" || (turn.state === "submitted" && ["attempting", "admitted", "uncertain"].includes(turn.delivery ?? ""));
const isStripEntry = (entry: Entry) => entry.native === null && entry.turns.some(isQueuedTurn);

/**
 * The entries the transcript shows, oldest first. State stays newest first (conversation.ts); the view is its reverse. A record
 * the page also shows inside a native turn is never listed a second time (§2.3), whichever entry the refresh left it in.
 */
export function transcriptEntries(entries: Entry[]): Entry[] {
  const claimed = new Set(entries.filter((entry) => entry.native).flatMap((entry) => entry.turns.map((turn) => turn.turn_id)));
  return [...entries].reverse().filter((entry) => entry.native !== null || !entry.turns.some((turn) => claimed.has(turn.turn_id)));
}

export type QueuedState = "waiting" | "delivering" | "harness" | "uncertain";
export interface QueuedItem { turnID: string; state: QueuedState; text: Excerpt; author: string; at: string; line: string }
const stateLines: Record<QueuedState, string> = {waiting: "Waiting", delivering: "Delivering…", harness: "Queued in the harness", uncertain: "Might not have been delivered"};

/** The Queued strip, in queue order (the order the messages were sent). */
export function queuedItems(entries: Entry[], authorName: (memberID: string | undefined) => string): QueuedItem[] {
  const items: QueuedItem[] = [];
  for (const entry of transcriptEntries(entries)) {
    if (!isStripEntry(entry)) continue;
    for (const turn of entry.turns.filter(isQueuedTurn)) {
      const state: QueuedState = turn.delivery === "uncertain" ? "uncertain" : turn.delivery === "attempting" ? "delivering" : turn.state === "submitted" ? "harness" : "waiting";
      items.push({turnID: turn.turn_id, state, line: stateLines[state], author: authorName(turn.author_member_id), at: turn.created_at,
        text: turn.display_text ?? {text: "", truncated: false, bytes: turn.text_bytes}});
    }
  }
  return items;
}

/** The first words of a message, for the accessible name of its buttons. */
export function firstWords(text: string, count = 5): string {
  const words = text.trim().split(/\s+/).filter(Boolean);
  return words.slice(0, count).join(" ") + (words.length > count ? "…" : "");
}

/** What Cancel does with the cancelled text (§4.4): back into an empty composer, otherwise dropped with a notice. */
export function cancelRestore(draft: string, item: QueuedItem): {draft: string; notice?: string} {
  if (draft.trim() !== "") return {draft, notice: "Cancelled; your current draft was kept."};
  if (item.text.truncated || item.text.text === "") return {draft, notice: "Cancelled; the message was too long to put back."};
  return {draft: item.text.text};
}

const itemTime = (item: ConversationItem, entry: Entry) => item.at ?? entry.native?.started_at ?? entry.at;

/** The rows of a transcript, oldest first. */
export function buildRows(entries: Entry[], history: ConversationState["history"], context: RowContext): Row[] {
  const rows: Row[] = [];
  if (!history.available) rows.push({kind: "notice", id: "history", tone: "muted", text: `History unavailable: ${history.unavailable?.summary ?? "the harness history could not be read"}`});
  const author = (id: string | undefined) => id && id === context.selfID ? "You" : (id && context.nameOf(id)) || "Someone";
  for (const entry of transcriptEntries(entries)) {
    if (isStripEntry(entry)) continue;
    const key = entryKey(entry);
    const turn = entry.turns[0];
    if (!entry.native) {
      // A record only Teamup has: rejected and cancelled lines keep their time; a settled one has lost its text for good.
      if (turn?.state === "rejected") rows.push({kind: "note", id: key, tone: "warn", at: entry.at, text: `Message from ${author(turn.author_member_id)} was not delivered${turn.reject_reason ? ` (${turn.reject_reason.replace(/_/g, " ")})` : ""}`});
      else if (turn?.state === "cancelled_before_submit") rows.push({kind: "note", id: key, tone: "muted", at: entry.at, text: `Message from ${author(turn.author_member_id)} was cancelled before sending`});
      else {
        rows.push({kind: "note", id: key, tone: "muted", at: entry.at, text: `Message from ${author(turn?.author_member_id)}; its text is not kept once the worker has taken it`});
        rows.push(endRow(entry, key, context));
      }
      continue;
    }
    const native = entry.native;
    const prompts = native.items.filter((item) => item.kind === "prompt");
    const raw = prompts.map((item) => item.text?.text ?? "").filter(Boolean).join("\n\n");
    const at = whenSuffix(entry.at, context);
    if (entry.trigger === "wake") rows.push({kind: "event", id: `${key}:event`, label: `Woken by the room${at}`, raw: raw || undefined});
    else if (entry.trigger === "onboarding") rows.push({kind: "event", id: `${key}:event`, label: `Setup${at}`, raw: raw || undefined});
    else if (entry.trigger === "self") rows.push({kind: "event", id: `${key}:event`, label: `Started by ${context.workerName}${at}`, raw: raw || undefined});
    let promptIndex = 0;
    let tools: ConversationItem[] = [];
    const flush = () => { if (tools.length) { rows.push({kind: "tools", id: `${key}:tools:${tools[0].id}`, entry, items: tools}); tools = []; } };
    for (const item of native.items) {
      if (item.kind === "tool") { tools.push(item); continue; }
      flush();
      if (item.kind === "prompt") {
        if (["wake", "onboarding", "self"].includes(entry.trigger)) continue;
        const record = entry.turns[promptIndex] ?? entry.turns[0];
        promptIndex++;
        // Only the manager's header-stripped text is shown; a raw prompt would carry the transport header.
        const text = item.display_text ?? {text: "", truncated: false, bytes: item.text?.bytes ?? 0};
        rows.push({kind: "sender", id: `${key}:${item.id}`, author: author(record?.author_member_id), self: Boolean(record?.author_member_id && record.author_member_id === context.selfID),
          at: itemTime(item, entry), text, unmatched: Boolean(item.header_unmatched), steered: Boolean(record?.steered_into)});
      } else if (item.kind === "assistant") {
        if (item.text) rows.push({kind: "assistant", id: `${key}:${item.id}`, entry, item, text: item.text, at: itemTime(item, entry)});
      } else if (item.kind === "error") rows.push({kind: "note", id: `${key}:${item.id}`, tone: "warn", at: itemTime(item, entry), text: item.text?.text || "The turn reported an error."});
      else if (item.kind === "cancelled") rows.push({kind: "note", id: `${key}:${item.id}`, tone: "muted", at: itemTime(item, entry), text: "The turn was cancelled."});
      else if (item.kind === "empty_reply") rows.push({kind: "note", id: `${key}:${item.id}`, tone: "muted", at: itemTime(item, entry),
        text: item.derived ? "No reply was recorded for this turn." : "The harness recorded a reply with no text and no tool call."});
    }
    flush();
    if (badgeOf(entry).tone !== "live") rows.push(endRow(entry, key, context));
  }
  return rows;
}

const whenSuffix = (value: string, context: RowContext) => ` · ${context.formatTime(value)}`;

function endRow(entry: Entry, key: string, context: RowContext): Row {
  const badge = badgeOf(entry);
  const stored = context.roomActions[key];
  const actions = stored && stored !== "unknown" ? stored : undefined;
  // "No room action" only for a completed read that was empty; pending and failed reads are "unknown".
  const room = roomActionText(actions) ?? "room actions unknown";
  const label = badge.label === "Completed" ? "Ended" : badge.label;
  return {kind: "end", id: `${key}:end`, entry, text: `${label} · ${room}`, tone: badge.tone === "live" ? "neutral" : badge.tone,
    events: entry.turns.flatMap((turn) => turn.control_events).map((event) => controlEventLabel(event, context.formatTime)),
    notes: (entry.notes ?? []).map(noteLabel), actions};
}

// ---- Tool rows --------------------------------------------------------------------------------------------

export interface ToolSummary { icon: "ok" | "fail" | "run" | "neutral"; status: string; preview: string }
const failedStatuses = ["failed", "error", "errored", "declined", "denied"];
const runningStatuses = ["running", "in_progress", "pending", "started"];

/** The compact row of a tool call: its status, a one-line argument preview and the result status ("exit 0", "failed", "running…"). */
export function toolSummary(item: ConversationItem): ToolSummary {
  const tool = item.tool;
  const first = (tool?.arguments?.text ?? "").split("\n").find((line) => line.trim() !== "")?.trim() ?? "";
  const preview = first.length > 80 ? `${first.slice(0, 80)}…` : first;
  if (!tool) return {icon: "neutral", status: "", preview};
  const status = tool.status.toLowerCase();
  if (item.live || runningStatuses.includes(status)) return {icon: "run", status: "running…", preview};
  if (tool.exit_code !== undefined) return {icon: tool.exit_code === 0 ? "ok" : "fail", status: `exit ${tool.exit_code}`, preview};
  if (failedStatuses.includes(status)) return {icon: "fail", status: "failed", preview};
  return {icon: "ok", status: status === "completed" ? "done" : tool.status.replace(/_/g, " "), preview};
}

// ---- Now: working and processes ----------------------------------------------------------------------------

/** "<worker> is working…" while the latest native turn is running, with its live tool row when there is one. */
export function workingNow(entries: Entry[]): {live?: ConversationItem} | undefined {
  const latest = entries.find((entry) => entry.native);
  if (!latest?.native?.running) return undefined;
  const live = [...latest.native.items].reverse().find((item) => item.kind === "tool" && (item.live || (item.tool && runningStatuses.includes(item.tool.status.toLowerCase()))));
  return {live};
}

/** The count of processes still running from the binding's own summary; nothing for a zero. Expanding it reads no fresh scan. */
export function processCount(binding: WorkerBindingSummary | undefined): number {
  const summary = binding?.process_summary;
  return summary ? summary.processes + summary.unclassified : 0;
}

// ---- Composer ---------------------------------------------------------------------------------------------

export interface KeyLike { key: string; isComposing?: boolean; keyCode?: number; shiftKey: boolean; altKey: boolean; ctrlKey: boolean; metaKey: boolean; repeat: boolean }

/**
 * Whether this key press sends (§4.1). Never while an IME is composing (including keyCode 229), with any modifier or when the
 * key repeats; and never on a coarse-pointer device, where Enter adds a line and the Send button sends.
 */
export function enterSends(event: KeyLike, coarsePointer: boolean): boolean {
  if (event.key !== "Enter" || coarsePointer) return false;
  if (event.isComposing || event.keyCode === 229) return false;
  return !event.shiftKey && !event.altKey && !event.ctrlKey && !event.metaKey && !event.repeat;
}

/** The button follows the binding's authoritative turn state: Send when idle, Queue otherwise (the message waits its turn). */
export const sendLabel = (turnState: string | undefined) => turnState === "idle" ? "Send" : "Queue";

// ---- Announcing turn ends ----------------------------------------------------------------------------------

/** Says each turn end once. What was already over when the panel opened, and a turn still streaming, are not announced. */
export class TurnEndAnnouncer {
  private seen?: Set<string>;
  observe(rows: Row[]): string | undefined {
    const ends = rows.filter((row): row is Extract<Row, {kind: "end"}> => row.kind === "end");
    if (!this.seen) { this.seen = new Set(ends.map((row) => row.id)); return undefined; }
    const fresh = ends.filter((row) => !this.seen!.has(row.id));
    for (const row of fresh) this.seen.add(row.id);
    const last = fresh.at(-1);
    return last ? `Turn ${last.text.charAt(0).toLowerCase()}${last.text.slice(1)}` : undefined;
  }
}

// ---- Scrolling --------------------------------------------------------------------------------------------

/** What the view does when its rows change: open and follow at the bottom, keep the reader's row on a prepend, else stay. */
export function scrollPlan(before: {atBottom: boolean; first?: string; last?: string}, after: {first?: string; last?: string}): "bottom" | "anchor" | "keep" {
  if (before.first === undefined) return "bottom";
  if (after.first !== before.first && after.last === before.last) return "anchor";
  return before.atBottom ? "bottom" : "keep";
}
