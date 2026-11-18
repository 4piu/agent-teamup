import {useState, type RefObject} from "react";
import {MemberDetailsForm} from "./admin-ui";
import {ChangeAutocompactForm, ChangeModelForm} from "./member-menu";
import type {CardAction} from "./member-runtime";
import type {Member} from "./types";
import type {RoomController} from "./state";
import {Dialog} from "./ui";
import {WorkerConversationPanel} from "./worker-conversation-panel";

/** Owned by the anchor, so closing a card never unmounts the dialog it opens. */
export function useCardAction(member: Member, controller: RoomController, anchor: RefObject<HTMLElement | null>, hide: () => void, beforeReturn?: () => void) {
  const [action,setAction] = useState<CardAction>();
  const close = () => {beforeReturn?.();setAction(undefined);};
  const choose = (next: CardAction) => {hide();setAction(next);};
  const dialog = action === "commands" || action === "conversation"
    ? <WorkerConversationPanel member={member} controller={controller} returnTo={anchor} onClose={close} initialTab={action}/>
    : action ? <Dialog returnTo={anchor} title={action === "details" ? `Edit ${member.display_name}` : action === "model" ? `Change ${member.display_name}'s model` : `Change ${member.display_name}'s auto-compact limit`} onClose={close} actions="none">
      {action === "details" ? <MemberDetailsForm member={member} controller={controller} onDone={close}/> : action === "model" ? <ChangeModelForm member={member} controller={controller} onDone={close}/> : <ChangeAutocompactForm member={member} controller={controller} onDone={close}/>}
    </Dialog> : null;
  return {choose,dialog,active: Boolean(action)};
}
