import {useState, type RefObject} from "react";
import {ChangeAutocompactForm, ChangeModelForm} from "./member-menu";
import type {CardAction} from "./member-runtime";
import type {Member} from "./types";
import type {RoomController} from "./state";
import {Dialog} from "./ui";
import {WorkerConversationPanel} from "./worker-conversation-panel";
import {Presence} from "./presence";
import {useMessageFromCard} from "./message-from-card";
import {useT} from "./i18n";

/** Owned by the anchor, so closing a card never unmounts the dialog it opens. */
export function useCardAction(member: Member, controller: RoomController, anchor: RefObject<HTMLElement | null>, hide: () => void, beforeReturn?: () => void) {
  const t = useT();
  const [action,setAction] = useState<Exclude<CardAction, "message">>();
  const messaging = useMessageFromCard();
  const close = () => {beforeReturn?.();setAction(undefined);};
  const choose = (next: CardAction) => {hide(); if (next === "message") messaging?.message(member); else setAction(next);};
  const dialog = <Presence>{action === "commands" || action === "conversation"
    ? <WorkerConversationPanel member={member} controller={controller} returnTo={anchor} onClose={close} initialTab={action}/>
    : action ? <Dialog returnTo={anchor} title={action === "model" ? t("member.changeModelTitle", {name: member.display_name}) : t("member.changeAutocompactTitle", {name: member.display_name})} onClose={close} actions="none">
      {action === "model" ? <ChangeModelForm member={member} controller={controller} onDone={close}/> : <ChangeAutocompactForm member={member} controller={controller} onDone={close}/>}
    </Dialog> : null}</Presence>;
  return {choose,dialog,active: Boolean(action)};
}
