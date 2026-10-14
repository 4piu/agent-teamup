import {useEffect, useRef, useState} from "react";
import type {RoomController} from "./state";
import type {RuntimeView} from "./runtime";
import {PagingError, ScrollMore} from "./scroll-more";
import {TransportResponseLostError} from "./transport";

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
export function AdoptList({controller, runtime, harnessID, appLabel, selected, onSelect, names}: {
  controller: RoomController; runtime: RuntimeView | undefined; harnessID: string; appLabel: string;
  selected: string | undefined; onSelect: (id: string) => void; names: Map<string, string>;
}) {
  // One list per app: the caller keys this component by app, so no request,
  // cursor or reply is shared between apps (review of fa4153bb).
  const [commandIDs, setCommandIDs] = useState<string[]>([]);
  const [request, setRequest] = useState<{cursor?: string; attempt: number}>({attempt: 0});
  const [submitError, setSubmitError] = useState<string>();
  const [retrying, setRetrying] = useState(false);
  const sent = useRef<string | undefined>(undefined);
  // The cursor of this list's own request whose response was lost, if any.
  const lost = useRef<string | null>(null);

  const commands = commandIDs.map((id) => runtime?.commands.find((command) => command.command_id === id));
  const last = commands[commands.length - 1];
  const pages = commands.map((command) => command?.state === "succeeded" ? readPage(command.result) : undefined);
  const rows = pages.flatMap((page) => page?.conversations ?? []);
  const lastPage = pages[pages.length - 1];
  const terminal = (state?: string) => state === "succeeded" || state === "failed" || state === "outcome_unknown" || state === "cancelled";
  const pending = last !== undefined && !terminal(last.state);
  // A lost response leaves this exact request uncertain in the runtime; only
  // its exact retry can settle it (review: Retry must not just reload).
  const uncertain = runtime?.uncertainCommand?.operationID === "worker.enroll-candidates";
  const failure = last && terminal(last.state) && last.state !== "succeeded" ? (last.terminal_summary ?? "the app did not answer")
    : uncertain ? (runtime?.uncertainCommand?.message ?? "the answer was lost") : submitError;
  const nextCursor = lastPage?.next_cursor ?? undefined;
  const done = lastPage !== undefined && lastPage.next_cursor === null;
  const idle = Boolean(runtime && !runtime.admissionBusy && !runtime.listRefreshing && !runtime.uncertainCommand);

  // Send the requested page once the runtime is idle; each request key is
  // sent once, and a refusal waits for Retry.
  useEffect(() => {
    const key = `${request.cursor ?? ""}:${request.attempt}`;
    if (sent.current === key || !idle || pending || failure) return;
    if (request.cursor === undefined && commandIDs.length > 0) return;
    sent.current = key;
    void controller.runtime.submitManager("worker.enroll-candidates", {harness_id: harnessID, ...(request.cursor ? {cursor: request.cursor} : {})})
      .then((command) => setCommandIDs((current) => [...current, command.command_id]))
      .catch((cause) => {
        if (cause instanceof TransportResponseLostError) lost.current = request.cursor ?? "";
        else setSubmitError(cause instanceof Error ? cause.message : "the request failed");
      });
  }, [controller, harnessID, request, idle, pending, failure, commandIDs.length]);

  // R1 of the design: nothing shown yet and more pages exist, so keep reading.
  useEffect(() => {
    if (rows.length === 0 && nextCursor && !pending && !failure && request.cursor !== nextCursor) setRequest({cursor: nextCursor, attempt: 0});
  }, [rows.length, nextCursor, pending, failure, request.cursor]);

  const retry = () => {
    if (retrying) return;
    if (uncertain) {
      // The exact request is retried with its own key and arguments. Its
      // page is taken only when it is this list's own lost request for this
      // app and cursor; another list's request is settled, not attached.
      const mine = lost.current;
      setRetrying(true);
      void controller.runtime.retryUncertainCommand()
        .then((command) => {
          const args = command.arguments as {harness_id?: unknown; cursor?: unknown} | undefined;
          lost.current = null;
          if (mine !== null && args?.harness_id === harnessID && (args.cursor ?? "") === mine) setCommandIDs((current) => [...current, command.command_id]);
          else setRequest((current) => ({...current, attempt: current.attempt + 1}));
        })
        .catch((cause) => { if (!(cause instanceof TransportResponseLostError)) setSubmitError(cause instanceof Error ? cause.message : "the request failed"); })
        .finally(() => setRetrying(false));
      return;
    }
    setSubmitError(undefined);
    if (last && last.state !== "succeeded") setCommandIDs((current) => current.slice(0, -1));
    setRequest((current) => ({...current, attempt: current.attempt + 1}));
  };
  return <div className="adopt-list">
    {rows.length > 0 && <div role="listbox" aria-label={`${appLabel} conversations`}>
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
    </div>}
    {failure ? <PagingError message={`Couldn't read ${appLabel} conversations.`} details={failure} retry={retry} />
      : done && rows.length === 0 ? <p className="adopt-empty">No conversations for this project in {appLabel}.</p>
      : !done && <ScrollMore cursor={nextCursor ?? (commandIDs.length === 0 ? 0 : undefined)} enabled={!pending && rows.length > 0 && Boolean(nextCursor)}
        load={() => { if (nextCursor) setRequest({cursor: nextCursor, attempt: 0}); }} label={pending || commandIDs.length === 0 ? "Loading conversations…" : "More conversations"} />}
  </div>;
}
