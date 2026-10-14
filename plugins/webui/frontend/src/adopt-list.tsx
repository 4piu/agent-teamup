import {useEffect, useRef, useState} from "react";
import type {RoomController} from "./state";
import type {RuntimeView} from "./runtime";
import {PagingError, ScrollMore} from "./scroll-more";

/** One row of worker.enroll-candidates: a conversation the app already has. */
export interface AdoptCandidate {
  native_conversation_id: string;
  title: string;
  updated_at: string;
  state: "adoptable" | "in_room" | "adding" | "removed";
  member_id: string | null;
}
interface CandidatePage { conversations: AdoptCandidate[]; next_cursor: string | null }

const notAdoptable: Record<Exclude<AdoptCandidate["state"], "adoptable">, string> = {
  in_room: "Already in the room",
  adding: "Being added now",
  removed: "Removed earlier from this room"
};

function rowTime(value: string): string {
  const date = new Date(value);
  if (Number.isNaN(date.valueOf())) return "";
  const today = new Date().toDateString() === date.toDateString();
  return new Intl.DateTimeFormat(undefined, today ? {timeStyle: "short"} : {dateStyle: "medium"}).format(date);
}

function readPage(result: unknown): CandidatePage | undefined {
  const value = result as Partial<CandidatePage> | null | undefined;
  if (!value || !Array.isArray(value.conversations)) return undefined;
  return {conversations: value.conversations, next_cursor: typeof value.next_cursor === "string" ? value.next_cursor : null};
}

/**
 * Adopt from a list (owner, 2026-10-14; design adopt-from-list r2): this
 * project's conversations in one app, one native page per request, continued
 * when the end scrolls into view. A page can be empty after filtering and
 * still have a next page, so the list keeps reading while nothing is shown
 * and a cursor remains (R1). Rows that cannot be adopted stay visible with
 * the reason. Prior art: Slack's "Browse channels" list.
 */
export function AdoptList({controller, runtime, harnessID, appLabel, selected, onSelect, names, onUnsupported}: {
  controller: RoomController; runtime: RuntimeView | undefined; harnessID: string; appLabel: string;
  selected: string | undefined; onSelect: (id: string) => void; names: Map<string, string>;
  /** The manager cannot list this app's conversations; adopt by ID instead. */
  onUnsupported: () => void;
}) {
  const [commandIDs, setCommandIDs] = useState<string[]>([]);
  const [request, setRequest] = useState<{cursor?: string; attempt: number}>({attempt: 0});
  const [submitError, setSubmitError] = useState<string>();
  const sent = useRef<string | undefined>(undefined);
  // A new app starts a new list.
  useEffect(() => { setCommandIDs([]); setRequest({attempt: 0}); setSubmitError(undefined); sent.current = undefined; }, [harnessID]);

  const commands = commandIDs.map((id) => runtime?.commands.find((command) => command.command_id === id));
  const last = commands[commands.length - 1];
  const pages = commands.map((command) => command?.state === "succeeded" ? readPage(command.result) : undefined);
  const rows = pages.flatMap((page) => page?.conversations ?? []);
  const lastPage = pages[pages.length - 1];
  const pending = last !== undefined && last.state !== "succeeded" && last.state !== "failed" && last.state !== "outcome_unknown" && last.state !== "cancelled";
  const failed = last && (last.state === "failed" || last.state === "outcome_unknown" || last.state === "cancelled") ? (last.terminal_summary ?? "the app did not answer") : submitError;
  const nextCursor = lastPage?.next_cursor ?? undefined;
  const done = lastPage !== undefined && lastPage.next_cursor === null;
  const idle = Boolean(runtime && !runtime.admissionBusy && !runtime.listRefreshing && !runtime.uncertainCommand);

  // Send the requested page once the runtime is idle; each request key is
  // sent once, and a refusal waits for Try again.
  useEffect(() => {
    const key = `${harnessID}:${request.cursor ?? ""}:${request.attempt}`;
    if (sent.current === key || !idle || pending || failed) return;
    if (request.cursor === undefined && commandIDs.length > 0) return;
    sent.current = key;
    void controller.runtime.submitManager("worker.enroll-candidates", {harness_id: harnessID, ...(request.cursor ? {cursor: request.cursor} : {})})
      .then((command) => setCommandIDs((current) => [...current, command.command_id]))
      .catch((cause) => setSubmitError(cause instanceof Error ? cause.message : "Could not read the conversations."));
  }, [controller, harnessID, request, idle, pending, failed, commandIDs.length]);

  const unsupported = last?.state === "failed" && last.terminal_code === "unsupported_operation";
  useEffect(() => { if (unsupported) onUnsupported(); }, [unsupported, onUnsupported]);

  // R1: nothing shown yet and more pages exist, so keep reading.
  useEffect(() => {
    if (rows.length === 0 && nextCursor && !pending && !failed && request.cursor !== nextCursor) setRequest({cursor: nextCursor, attempt: 0});
  }, [rows.length, nextCursor, pending, failed, request.cursor]);

  const retry = () => {
    setSubmitError(undefined);
    if (last && last.state !== "succeeded") setCommandIDs((current) => current.slice(0, -1));
    setRequest((current) => ({...current, attempt: current.attempt + 1}));
  };
  return <div className="adopt-list" role="listbox" aria-label={`${appLabel} conversations`}>
    {rows.map((row) => {
      const reason = row.state === "adoptable" ? undefined
        : row.state === "in_room" && row.member_id && names.get(row.member_id) ? `Already in the room as ${names.get(row.member_id)}` : notAdoptable[row.state];
      const label = row.title || `Untitled · ${row.native_conversation_id.slice(0, 8)}`;
      return <button key={row.native_conversation_id} type="button" role="option" className="adopt-row" aria-selected={selected === row.native_conversation_id}
        aria-disabled={Boolean(reason)} title={reason ?? label} onClick={() => { if (!reason) onSelect(row.native_conversation_id); }}>
        <span className="adopt-title" data-untitled={!row.title}>{label}</span>
        <span className="adopt-meta">{reason ? (row.state === "in_room" ? "In the room" : row.state === "adding" ? "Adding" : "Removed") : rowTime(row.updated_at)}</span>
      </button>;
    })}
    {failed ? <PagingError message={`Could not read the conversations: ${failed}`} details={failed} retry={retry} />
      : done && rows.length === 0 ? <p className="adopt-empty">No conversations for this project in {appLabel}.</p>
      : !done && <ScrollMore cursor={nextCursor ?? (commandIDs.length === 0 ? 0 : undefined)} enabled={!pending && rows.length > 0 && Boolean(nextCursor)}
        load={() => { if (nextCursor) setRequest({cursor: nextCursor, attempt: 0}); }} label={pending || commandIDs.length === 0 ? "Loading conversations…" : "More conversations"} />}
  </div>;
}
