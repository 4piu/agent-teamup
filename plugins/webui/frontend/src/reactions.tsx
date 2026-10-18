import {useEffect, useMemo, useRef, useState} from "react";
import {ActionDialog} from "./dialog";
import {standardEmoji} from "./emoji-data";
import {IconButton} from "./icons";
import {HTTPError, type RoomController} from "./state";
import type {Message, ReactionSummary, ReactionSummaryListPage, Reactor, ReactorPage} from "./types";

const pinned = ["👍", "✅", "👀", "❤️", "😂", "🎉"] as const;
const pageSize = 120;

export function reactionLabel(item: ReactionSummary): string {
  const action = item.reacted_by_caller ? "remove your reaction" : "add your reaction";
  return `${item.emoji}, ${item.count} ${item.count === 1 ? "reaction" : "reactions"}; ${action}`;
}

type PendingReaction = {emoji: string; add: boolean; key: string};

export function ReactionError({failure, archived, pending, retry, dismiss}: {failure: PendingReaction & {message: string}; archived: boolean; pending: boolean;
  retry: () => void; dismiss: () => void}) {
  return <p className="reaction-error" role="alert"><span title={failure.message}>Couldn&apos;t {failure.add ? "add" : "remove"} {failure.emoji}.</span>
    <button type="button" disabled={archived || pending} onClick={retry}>Retry</button>
    <button type="button" onClick={dismiss}>Dismiss</button></p>;
}

export function hasReactionRow(message: Message, failed = false): boolean {
  return (message.reactions?.items.length ?? 0) > 0 || (message.reactions?.more_emoji ?? 0) > 0 || failed;
}

export function useMessageReactions(message: Message, controller: RoomController | undefined, archived: boolean) {
  const [picker, setPicker] = useState(false);
  const [detail, setDetail] = useState<ReactionSummary>();
  const [pending, setPending] = useState<PendingReaction>();
  const [failed, setFailed] = useState<PendingReaction & {message: string}>();
  const mutationBusy = useRef(false);
  const opener = useRef<HTMLButtonElement>(null);
  const items = message.reactions?.items ?? [];
  const mutate = async (action: PendingReaction) => {
    if (mutationBusy.current) return;
    mutationBusy.current = true;
    setPending(action); setFailed(undefined);
    if (!controller) return;
    try { await controller.react(message.id, action.emoji, action.add, action.key); }
    catch (error) { setFailed({...action, message: error instanceof Error ? error.message : "The reaction request failed."}); }
    finally { mutationBusy.current = false; setPending(undefined); }
  };
  const choose = (emoji: string, add: boolean) => void mutate({emoji, add, key: crypto.randomUUID()});
  const row = hasReactionRow(message, Boolean(failed)) ? <div className="message-reactions" aria-label="Reactions">
      {items.map((item) => <span className="reaction-chip-wrap" key={item.emoji}>
        <button type="button" className="reaction-chip" data-own={item.reacted_by_caller} aria-label={reactionLabel(item)} aria-pressed={item.reacted_by_caller}
          disabled={archived || Boolean(pending)} onClick={() => choose(item.emoji, !item.reacted_by_caller)}>
          <span aria-hidden="true">{item.emoji}</span> <span>{item.count}</span>
        </button>
        <button type="button" className="reaction-detail-button" aria-label={`See who reacted ${item.emoji}`} onClick={() => setDetail(item)}>Who</button>
      </span>)}
      {(message.reactions?.more_emoji ?? 0) > 0 && <button type="button" className="reaction-more" onClick={() => setPicker(true)}>
        +{message.reactions!.more_emoji} more</button>}
      {failed && <ReactionError failure={failed} archived={archived} pending={Boolean(pending)} retry={() => void mutate(failed)} dismiss={() => setFailed(undefined)} />}
    </div>
    : null;
  const dialogs = controller && <>
    {picker && <ReactionPicker message={message} controller={controller} archived={archived} pending={Boolean(pending)}
      choose={choose} close={() => setPicker(false)} showDetail={(item) => {setPicker(false); setDetail(item);}} returnTo={opener} />}
    {detail && <ReactionDetail messageID={message.id} summary={detail} controller={controller} close={() => setDetail(undefined)} />}
  </>;
  return {
    addButton: controller && !archived ? <IconButton buttonRef={opener} className="actions-toggle" icon="plus" label="Add reaction"
      disabled={Boolean(pending)} onClick={() => setPicker(true)} /> : null,
    row,
    dialogs,
  };
}

export function MessageReactions({message, controller, archived}: {message: Message; controller: RoomController; archived: boolean}) {
  const ui = useMessageReactions(message, controller, archived);
  return <>
    {ui.addButton}
    {ui.row}
    {ui.dialogs}
  </>;
}

function ReactionPicker({message, controller, archived, pending, choose, close, showDetail, returnTo}: {message: Message; controller: RoomController; archived: boolean;
  pending: boolean; choose: (emoji: string, add: boolean) => void; close: () => void; showDetail: (item: ReactionSummary) => void; returnTo: React.RefObject<HTMLElement | null>}) {
  const [query, setQuery] = useState("");
  const [limit, setLimit] = useState(pageSize);
  const [summaries, setSummaries] = useState(message.reactions?.items ?? []);
  const [summaryCursor, setSummaryCursor] = useState(message.reactions?.next_cursor ?? undefined);
  const [summarySequence, setSummarySequence] = useState(message.reactions?.sequence ?? 0);
  const [summaryBusy, setSummaryBusy] = useState(false);
  const [summaryError, setSummaryError] = useState<string>();
  const existing = new Map(summaries.map((item) => [item.emoji, item]));
  useEffect(() => {
    if ((message.reactions?.sequence ?? 0) <= summarySequence) return;
    setSummarySequence(message.reactions!.sequence); setSummaries(message.reactions!.items); setSummaryCursor(message.reactions!.next_cursor ?? undefined);
  }, [message.reactions?.sequence]);
  const choices = useMemo(() => {
    const q = query.trim().toLocaleLowerCase();
    const matches = standardEmoji.filter(([emoji, name]) => !q || emoji.includes(q) || name.toLocaleLowerCase().includes(q));
    const ordered = [...pinned.map((emoji) => matches.find((item) => item[0] === emoji)).filter((item): item is [string, string] => Boolean(item)),
      ...matches.filter(([emoji]) => !(pinned as readonly string[]).includes(emoji))];
    return ordered;
  }, [query]);
  return <ActionDialog title="Reactions" onClose={close} bare returnTo={returnTo} className="reaction-dialog">
    {summaries.length > 0 && <section><h3>On this message</h3><div className="reaction-dialog-current">
      {summaries.map((item) => <button type="button" key={item.emoji} onClick={() => showDetail(item)}>{item.emoji} {item.count}</button>)}
    </div>{summaryCursor && <button type="button" disabled={summaryBusy} onClick={() => void (async () => {
      setSummaryBusy(true); setSummaryError(undefined);
      try { const page = await controller.reactions(message.id, undefined, summaryCursor) as ReactionSummaryListPage;
        if (page.sequence !== summarySequence) { const fresh = await controller.reactions(message.id) as ReactionSummaryListPage;
          setSummarySequence(fresh.sequence); setSummaries(fresh.items); setSummaryCursor(fresh.next_cursor ?? undefined); }
        else { setSummaries([...summaries, ...page.items]); setSummaryCursor(page.next_cursor ?? undefined); } }
      catch (cause) {
        if (cause instanceof HTTPError && cause.status === 409) {
          try { const page = await controller.reactions(message.id) as ReactionSummaryListPage; setSummarySequence(page.sequence); setSummaries(page.items); setSummaryCursor(page.next_cursor ?? undefined); }
          catch (restart) { setSummaryError(restart instanceof Error ? restart.message : "Could not refresh reactions."); }
        } else setSummaryError(cause instanceof Error ? cause.message : "Could not load more reactions.");
      } finally { setSummaryBusy(false); }
    })()}>{summaryBusy ? "Loading…" : "More reactions"}</button>}
    {summaryError && <p role="alert">Couldn&apos;t load more reactions.</p>}</section>}
    {!archived && <><label>Find an emoji<input value={query} onChange={(event) => {setQuery(event.target.value); setLimit(pageSize);}} autoFocus /></label>
      <ul className="emoji-grid" aria-label="Standard emoji">
        {choices.slice(0, limit).map(([emoji, name]) => { const item = existing.get(emoji); const own = item?.reacted_by_caller ?? false; return <li key={emoji}><button type="button"
          aria-label={`${name}; ${own ? "remove your reaction" : "add reaction"}`} aria-pressed={own} disabled={pending}
          onClick={() => {choose(emoji, !own); close();}}><span aria-hidden="true">{emoji}</span></button></li>; })}
      </ul>
      {limit < choices.length && <button type="button" onClick={() => setLimit(limit + pageSize)}>Show more emoji</button>}</>}
    {archived && <p>This channel is archived. Reactions are read-only.</p>}
    <div className="dialog-actions"><button type="button" onClick={close}>Close</button></div>
  </ActionDialog>;
}

function ReactionDetail({messageID, summary, controller, close}: {messageID: string; summary: ReactionSummary; controller: RoomController; close: () => void}) {
  const [members, setMembers] = useState<Reactor[]>([]);
  const [cursor, setCursor] = useState<string | undefined>();
  const [loaded, setLoaded] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  const started = useRef(false);
  const sequence = useRef<number | undefined>(undefined);
  const load = async (more = false) => {
    setBusy(true); setError(undefined);
    try {
      const page = await controller.reactions(messageID, summary.emoji, more ? cursor : undefined) as ReactorPage;
      if (more && sequence.current !== page.sequence) { setMembers([]); setCursor(undefined); setLoaded(false); sequence.current = undefined; return void load(false); }
      sequence.current = page.sequence;
      setMembers(more ? [...members, ...page.items] : page.items); setCursor(page.next_cursor ?? undefined); setLoaded(true);
    } catch (cause) {
      if (cause instanceof HTTPError && cause.status === 409 && more) { setMembers([]); setCursor(undefined); setLoaded(false); return void load(false); }
      setError(cause instanceof Error ? cause.message : "Could not load reactors.");
    } finally { setBusy(false); }
  };
  useEffect(() => { if (!started.current) { started.current = true; void load(); } }, [messageID, summary.emoji]);
  return <ActionDialog title={`${summary.emoji} reactions`} onClose={close} bare className="reaction-dialog">
    <div aria-live="polite" aria-busy={busy}>{members.length > 0 && <ul className="reactor-list">{members.map((member) => <li key={member.member_id}>
      <strong>{member.display_name}</strong>{member.membership !== "active" && <span> ({member.membership})</span>}</li>)}</ul>}
      {loaded && members.length === 0 && <p>No reactions.</p>}
      {busy && <p role="status">Loading reactions…</p>}
      {error && <p role="alert">Couldn&apos;t load reactions. <button type="button" onClick={() => void load(false)}>Try again</button></p>}
      {cursor && !error && <button type="button" disabled={busy} onClick={() => void load(true)}>{busy ? "Loading…" : "More reactors"}</button>}
    </div>
    <div className="dialog-actions"><button type="button" onClick={close}>Close</button></div>
  </ActionDialog>;
}
