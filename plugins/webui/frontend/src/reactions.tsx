import {useEffect, useRef, useState} from "react";
import {EmojiPickerBody} from "./emoji-picker";
import {IconButton} from "./icons";
import {HTTPError, type RoomController} from "./state";
import {Button, Dialog, Popover, PopoverClose} from "./ui";
import type {Message, ReactionSummary, ReactionSummaryListPage, Reactor, ReactorPage} from "./types";


export function reactionLabel(item: ReactionSummary): string {
  const action = item.reacted_by_caller ? "remove your reaction" : "add your reaction";
  return `${item.emoji}, ${item.count} ${item.count === 1 ? "reaction" : "reactions"}; ${action}`;
}

type PendingReaction = {emoji: string; add: boolean; key: string};

export function ReactionError({failure, archived, pending, retry, dismiss}: {failure: PendingReaction & {message: string}; archived: boolean; pending: boolean;
  retry: () => void; dismiss: () => void}) {
  return <p className="reaction-error" role="alert"><span title={failure.message}>Couldn&apos;t {failure.add ? "add" : "remove"} {failure.emoji}.</span>
    <Button variant="ghost" type="button" disabled={archived || pending} onClick={retry}>Retry</Button>
    <Button variant="ghost" type="button" onClick={dismiss}>Dismiss</Button></p>;
}

export function hasReactionRow(message: Message, failed = false): boolean {
  return (message.reactions?.items.length ?? 0) > 0 || (message.reactions?.more_emoji ?? 0) > 0 || failed;
}

export function useMessageReactions(message: Message, controller: RoomController | undefined, archived: boolean) {
  // The picker is anchored to the button that opened it (Add reaction, or "+N more") and mounted only while open.
  const [picker, setPicker] = useState<HTMLElement>();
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
  // Focus goes back to what opened the picker, or to Add reaction if that button is gone (a "+N more" that disappeared).
  const closePicker = () => {
    const from = picker;
    setPicker(undefined);
    requestAnimationFrame(() => (from?.isConnected ? from : opener.current)?.focus());
  };
  const choose = (emoji: string, add: boolean) => void mutate({emoji, add, key: crypto.randomUUID()});
  const row = hasReactionRow(message, Boolean(failed)) ? <div className="message-reactions" aria-label="Reactions">
      {items.map((item) => <span className="reaction-chip-wrap" key={item.emoji}>
        <Button variant="outline" type="button" className="reaction-chip" data-own={item.reacted_by_caller} aria-label={reactionLabel(item)} aria-pressed={item.reacted_by_caller}
          disabled={archived || Boolean(pending)} onClick={() => choose(item.emoji, !item.reacted_by_caller)}>
          <span aria-hidden="true">{item.emoji}</span> <span>{item.count}</span>
        </Button>
        <IconButton className="reaction-detail-button" icon="more" label={`See who reacted ${item.emoji}`} onClick={() => setDetail(item)} />
      </span>)}
      {(message.reactions?.more_emoji ?? 0) > 0 && <Button variant="ghost" type="button" className="reaction-more" onClick={(event) => setPicker(event.currentTarget)}>
        +{message.reactions!.more_emoji} more</Button>}
      {failed && <ReactionError failure={failed} archived={archived} pending={Boolean(pending)} retry={() => void mutate(failed)} dismiss={() => setFailed(undefined)} />}
    </div>
    : null;
  const dialogs = controller && <>
    {picker && <ReactionPicker message={message} controller={controller} archived={archived} pending={Boolean(pending)} anchor={picker}
      choose={choose} close={closePicker} showDetail={(item) => {setPicker(undefined); setDetail(item);}} />}
    {detail && <ReactionDetail messageID={message.id} summary={detail} controller={controller} close={() => setDetail(undefined)} />}
  </>;
  return {
    addButton: controller && !archived ? <IconButton buttonRef={opener} className="actions-toggle" icon="plus" label="Add reaction"
      disabled={Boolean(pending)} onClick={(event) => setPicker(event.currentTarget)} /> : null,
    /** Opens the picker anchored to `anchor` (the touch overflow menu has no Add reaction button of its own). */
    pending: Boolean(pending),
    openPicker: controller && !archived ? (anchor: HTMLElement) => setPicker(anchor) : undefined,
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

function ReactionPicker({message, controller, archived, pending, anchor, choose, close, showDetail}: {message: Message; controller: RoomController; archived: boolean;
  pending: boolean; anchor: HTMLElement; choose: (emoji: string, add: boolean) => void; close: () => void; showDetail: (item: ReactionSummary) => void}) {
  const [summaries, setSummaries] = useState(message.reactions?.items ?? []);
  const [summaryCursor, setSummaryCursor] = useState(message.reactions?.next_cursor ?? undefined);
  const [summarySequence, setSummarySequence] = useState(message.reactions?.sequence ?? 0);
  const [summaryBusy, setSummaryBusy] = useState(false);
  const [summaryError, setSummaryError] = useState<string>();
  const search = useRef<HTMLInputElement>(null);
  const existing = new Map(summaries.map((item) => [item.emoji, item]));
  useEffect(() => {
    if ((message.reactions?.sequence ?? 0) <= summarySequence) return;
    setSummarySequence(message.reactions!.sequence); setSummaries(message.reactions!.items); setSummaryCursor(message.reactions!.next_cursor ?? undefined);
  }, [message.reactions?.sequence]);
  return <Popover label="Reactions" open anchor={anchor} side="bottom" align="end" className="reaction-popover" initialFocus={search} onOpenChange={(open) => { if (!open) close(); }}>
    <PopoverClose render={<IconButton icon="close" label="Close" className="reaction-popover-close" />} />
    {summaries.length > 0 && <section><h3>On this message</h3><div className="reaction-dialog-current">
      {summaries.map((item) => <Button variant="ghost" type="button" key={item.emoji} onClick={() => showDetail(item)}>{item.emoji} {item.count}</Button>)}
    </div>{summaryCursor && <Button variant="ghost" type="button" disabled={summaryBusy} onClick={() => void (async () => {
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
    })()}>{summaryBusy ? "Loading…" : "More reactions"}</Button>}
    {summaryError && <p role="alert">Couldn&apos;t load more reactions.</p>}</section>}
    {archived ? <p>This channel is archived. Reactions are read-only.</p>
      : <EmojiPickerBody searchRef={search} disabled={pending} own={(emoji) => existing.get(emoji)?.reacted_by_caller ?? false} choose={(emoji, own) => {choose(emoji, !own); close();}} />}
  </Popover>;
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
  return <Dialog open title={`${summary.emoji} reactions`} onClose={close} actions="none" className="reaction-dialog">
    <div aria-live="polite" aria-busy={busy}>{members.length > 0 && <ul className="reactor-list">{members.map((member) => <li key={member.member_id}>
      <strong>{member.display_name}</strong>{member.membership !== "active" && <span> ({member.membership})</span>}</li>)}</ul>}
      {loaded && members.length === 0 && <p>No reactions.</p>}
      {busy && <p role="status">Loading reactions…</p>}
      {error && <p role="alert">Couldn&apos;t load reactions. <Button variant="ghost" type="button" onClick={() => void load(false)}>Try again</Button></p>}
      {cursor && !error && <Button variant="ghost" type="button" disabled={busy} onClick={() => void load(true)}>{busy ? "Loading…" : "More reactors"}</Button>}
    </div>
    <div className="dialog-actions"><Button variant="outline" type="button" onClick={close}>Close</Button></div>
  </Dialog>;
}
