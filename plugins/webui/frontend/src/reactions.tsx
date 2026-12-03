import {useEffect, useRef, useState} from "react";
import {newRequestKey} from "./request-key";
import {EmojiPickerBody} from "./emoji-picker";
import {IconButton} from "./icons";
import {HTTPError, type RoomController} from "./state";
import {Badge, Button, Popover} from "./ui";
import type {Message, ReactionSummary, ReactionSummaryListPage} from "./types";
import {failureShown} from "./failure";
import {reactionTooltip} from "./reaction-tooltip";
import {Presence} from "./presence";
import {t, useT} from "./i18n";
import {say, type Text} from "./words";


export function reactionLabel(item: ReactionSummary): string {
  const action = item.reacted_by_caller ? t("reactions.removeYours") : t("reactions.addYours");
  return t("reactions.chip", {emoji: item.emoji, count: item.count, action});
}

type PendingReaction = {emoji: string; add: boolean; key: string};

export function ReactionError({failure, archived, pending, retry, dismiss}: {failure: PendingReaction & {message: Text}; archived: boolean; pending: boolean;
  retry: () => void; dismiss: () => void}) {
  const t = useT();
  return <p className="reaction-error" role="alert"><span title={say(failure.message)}>{failure.add ? t("reactions.addFailed", {emoji: failure.emoji}) : t("reactions.removeFailed", {emoji: failure.emoji})}</span>
    <Button variant="outline" size="sm" type="button" disabled={archived || pending} onClick={retry}>{t("reactions.retry")}</Button>
    <Button variant="outline" size="sm" type="button" onClick={dismiss}>{t("reactions.dismiss")}</Button></p>;
}

export function hasReactionRow(message: Message, failed = false): boolean {
  return (message.reactions?.items.length ?? 0) > 0 || (message.reactions?.more_emoji ?? 0) > 0 || failed;
}

/** Every reaction summary of a message, from its first page on; a page that no longer fits (409) restarts from the first. */
async function allSummaries(controller: RoomController, messageID: string): Promise<ReactionSummaryListPage> {
  for (let attempt = 0; ; attempt++) {
    try {
      const first = await controller.reactions(messageID) as ReactionSummaryListPage;
      const items = [...first.items];
      let cursor = first.next_cursor;
      while (cursor) {
        const page = await controller.reactions(messageID, undefined, cursor) as ReactionSummaryListPage;
        if (page.sequence !== first.sequence) throw new HTTPError(409);
        items.push(...page.items); cursor = page.next_cursor;
      }
      return {sequence: first.sequence, items, next_cursor: null};
    } catch (error) {
      if (!(error instanceof HTTPError && error.status === 409 && attempt < 3)) throw error;
    }
  }
}

export interface ReactionNames { selfID?: string; nameOf: (memberID: string) => string | undefined }

export function useMessageReactions(message: Message, controller: RoomController | undefined, archived: boolean, names?: ReactionNames) {
  const t = useT();
  // The picker is anchored to the button that opened it (Add reaction, or the touch menu's) and mounted only while open.
  const [picker, setPicker] = useState<HTMLElement>();
  // Each opening is a new picker body (empty search, current Recent) even when the popover is revived during its close motion.
  const [opening, setOpening] = useState(0);
  const showPicker = (anchor: HTMLElement) => { setOpening((count) => count + 1); setPicker(anchor); };
  const [pending, setPending] = useState<PendingReaction>();
  const [failed, setFailed] = useState<PendingReaction & {message: Text}>();
  // "+N more" loads the remaining summaries into the row; `expanded` then holds all of them.
  const [expanded, setExpanded] = useState<ReactionSummary[]>();
  const [moreBusy, setMoreBusy] = useState(false);
  const [moreError, setMoreError] = useState<Text>();
  const mutationBusy = useRef(false);
  const opener = useRef<HTMLButtonElement>(null);
  const items = expanded ?? message.reactions?.items ?? [];
  const moreEmoji = expanded ? 0 : message.reactions?.more_emoji ?? 0;
  const sequence = message.reactions?.sequence ?? 0;
  const loadMore = async () => {
    if (!controller || moreBusy) return;
    setMoreBusy(true); setMoreError(undefined);
    try { setExpanded((await allSummaries(controller, message.id)).items); }
    catch (error) { setMoreError(failureShown(error)); }
    finally { setMoreBusy(false); }
  };
  // A change to an expanded row's reactions loads the full list again.
  useEffect(() => {
    if (!expanded || !controller) return;
    let current = true;
    void allSummaries(controller, message.id).then((page) => { if (current) setExpanded(page.items); }, () => undefined);
    return () => { current = false; };
  }, [sequence]);
  const mutate = async (action: PendingReaction) => {
    if (mutationBusy.current) return;
    mutationBusy.current = true;
    setPending(action); setFailed(undefined);
    if (!controller) return;
    try { await controller.react(message.id, action.emoji, action.add, action.key); }
    catch (error) { setFailed({...action, message: failureShown(error)}); }
    finally { mutationBusy.current = false; setPending(undefined); }
  };
  // Focus goes back to what opened the picker, or to Add reaction if that button is gone.
  const closePicker = () => {
    const from = picker;
    setPicker(undefined);
    requestAnimationFrame(() => (from?.isConnected ? from : opener.current)?.focus());
  };
  const choose = (emoji: string, add: boolean) => void mutate({emoji, add, key: newRequestKey()});
  const row = hasReactionRow(message, Boolean(failed)) ? <div className="message-reactions" aria-label={t("reactions.label")}>
      {items.map((item) => <Button key={item.emoji} variant="ghost" type="button" className="reaction-chip" data-own={item.reacted_by_caller} aria-label={reactionLabel(item)} aria-pressed={item.reacted_by_caller}
        data-tooltip={reactionTooltip(item, names?.selfID, names?.nameOf ?? (() => undefined))} data-tooltip-press="true"
        disabled={Boolean(pending)} aria-disabled={archived || undefined} onClick={() => { if (!archived) choose(item.emoji, !item.reacted_by_caller); }}>
        <Badge count tone={item.reacted_by_caller ? "accent" : "neutral"}><span aria-hidden="true">{item.emoji}</span> <span>{item.count}</span></Badge>
      </Button>)}
      {moreEmoji > 0 && <Button variant="ghost" type="button" className="reaction-more" disabled={moreBusy} onClick={() => void loadMore()}>
        {moreBusy ? t("reactions.loading") : t("reactions.more", {count: moreEmoji})}</Button>}
      {moreError && <p className="reaction-error" role="alert">{t("reactions.moreFailed")}</p>}
      {failed && <ReactionError failure={failed} archived={archived} pending={Boolean(pending)} retry={() => void mutate(failed)} dismiss={() => setFailed(undefined)} />}
    </div>
    : null;
  const dialogs = <Presence reuse>{controller && picker && <ReactionPicker items={items} archived={archived} pending={Boolean(pending)} anchor={picker} opening={opening} choose={choose} close={closePicker} />}</Presence>;
  return {
    addButton: controller && !archived ? <IconButton buttonRef={opener} className="actions-toggle" icon="smileyPlus" label={t("reactions.add")}
      disabled={Boolean(pending)} onClick={(event) => showPicker(event.currentTarget)} /> : null,
    /** Opens the picker anchored to `anchor` (the touch overflow menu has no Add reaction button of its own). */
    pending: Boolean(pending),
    openPicker: controller && !archived ? showPicker : undefined,
    row,
    dialogs,
  };
}

export function MessageReactions({message, controller, archived, names}: {message: Message; controller: RoomController; archived: boolean; names?: ReactionNames}) {
  const ui = useMessageReactions(message, controller, archived, names);
  return <>
    {ui.addButton}
    {ui.row}
    {ui.dialogs}
  </>;
}

function ReactionPicker({items, archived, pending, anchor, opening, choose, close}: {items: readonly ReactionSummary[]; archived: boolean;
  pending: boolean; anchor: HTMLElement; opening: number; choose: (emoji: string, add: boolean) => void; close: () => void}) {
  const t = useT();
  const search = useRef<HTMLInputElement>(null);
  const existing = new Map(items.map((item) => [item.emoji, item]));
  return <Popover label={t("reactions.label")} open anchor={anchor} side="bottom" align="end" fallbackAxisSide="none" className="reaction-popover p-0" initialFocus={search} onOpenChange={(open) => { if (!open) close(); }}>
    {archived ? <p>{t("reactions.archived")}</p>
      : <EmojiPickerBody key={opening} searchRef={search} disabled={pending} own={(emoji) => existing.get(emoji)?.reacted_by_caller ?? false} choose={(emoji, own) => {choose(emoji, !own); close();}} />}
  </Popover>;
}
