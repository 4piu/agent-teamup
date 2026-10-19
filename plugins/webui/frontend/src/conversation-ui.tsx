import {createContext, useContext, useEffect, useMemo, useState, useSyncExternalStore} from "react";
import {conversationAccess, lastTurnFact, type Clock, type ConversationController, type ConversationState} from "./conversation";
import {IconButton} from "./icons";
import {Dialog} from "./ui";
import {useHeldRuntime} from "./member-menu";
import type {RoomController} from "./state";
import type {Member} from "./types";
import "./conversation.css";
import {ConversationBody} from "./transcript-ui";

/** Opens a managed worker's Conversation panel; absent where there is no panel to open (a test, a closed room). */
export const ConversationOpener = createContext<((member: Member) => void) | undefined>(undefined);

const realClock: Clock = {now: () => Date.now(), later: (run, ms) => window.setTimeout(run, ms), cancel: (handle) => window.clearTimeout(handle as number)};

/** The "Conversation" button on a managed member's profile card. */
export function ConversationButton({member, controller}: {member: Member; controller: RoomController}) {
  const open = useContext(ConversationOpener);
  const [available, setAvailable] = useState(() => Boolean(conversationAccess(controller.runtime.current(), member.id)));
  useEffect(() => controller.runtime.subscribe((runtime) => setAvailable(Boolean(conversationAccess(runtime, member.id)))), [controller, member.id]);
  if (!open || !available || member.kind !== "agent") return null;
  return <button type="button" className="conversation-button" onClick={() => open(member)}>Conversation</button>;
}

/** The activity line's last-turn fact for a managed worker (U2), refreshed when its binding changes. */
export function LastTurnLine({member, controller}: {member: Member; controller: RoomController}) {
  const [binding, setBinding] = useState(() => controller.runtime.current().bindings.find((value) => value.member_id === member.id));
  useEffect(() => controller.runtime.subscribe((runtime) => setBinding(runtime.bindings.find((value) => value.member_id === member.id))), [controller, member.id]);
  const access = useMemo(() => binding ? conversationAccess({...controller.runtime.current(), bindings: [binding]}, member.id) : undefined, [binding, controller, member.id]);
  useEffect(() => { if (access?.canTurns && binding) controller.lastTurns.observe(binding); }, [access?.canTurns, binding, controller]);
  useEffect(() => {
    if (!access?.canTurns || !binding) return;
    let first = true;
    return controller.subscribe(() => {
      if (first) { first = false; return; }
      controller.lastTurns.nudge(binding);
    });
  }, [access?.canTurns, binding, controller]);
  useSyncExternalStore(controller.lastTurns.subscribe, controller.lastTurns.snapshot, controller.lastTurns.snapshot);
  const [now, setNow] = useState(() => Date.now());
  useEffect(() => { const timer = window.setInterval(() => setNow(Date.now()), 30_000); return () => window.clearInterval(timer); }, []);
  const fact = binding && access?.canTurns && member.activity?.status !== "busy" ? lastTurnFact(controller.lastTurns.get(binding.binding_id), now) : undefined;
  if (!fact) return null;
  return <span className="last-turn-fact" data-warn={fact.warn || undefined}>{fact.text}</span>;
}

function useController(controller: RoomController, bindingID: string | undefined, memberID: string): {conversation?: ConversationController; state?: ConversationState} {
  const conversation = useMemo(() => bindingID ? controller.openConversation(bindingID, memberID, realClock) : undefined, [controller, bindingID, memberID]);
  const [state, setState] = useState<ConversationState>();
  useEffect(() => {
    if (!conversation) { setState(undefined); return; }
    setState(conversation.current());
    const unsubscribe = conversation.subscribe(setState);
    conversation.start();
    return () => { unsubscribe(); conversation.stop(); };
  }, [conversation]);
  return {conversation, state};
}

/**
 * A managed worker's conversation as a side panel (full screen on a phone): a chat transcript, oldest first, with the
 * worker's work and processes below it, the messages waiting their turn, and a composer for a direct message that goes to
 * the worker alone (transcript-ui.tsx).
 */
export function ConversationPanel({member, controller, selfID, nameOf, onClose, onShowMessage}: {member: Member; controller: RoomController; selfID?: string; nameOf: (memberID: string) => string | undefined; onClose: () => void;
  onShowMessage: (messageID: string, channelID?: string) => void}) {
  const runtime = useHeldRuntime(controller, true);
  const access = runtime ? conversationAccess(runtime, member.id) : undefined;
  const bindingID = access?.binding.binding_id;
  const {conversation, state} = useController(controller, bindingID, member.id);
  const binding = access?.binding;
  // A change of the worker's own state (it started, finished or paused) is a room event worth reading again for.
  useEffect(() => { conversation?.nudge(); }, [conversation, binding?.revision, binding?.turn_state, member.activity?.status]);
  useEffect(() => {
    if (!conversation) return;
    let first = true;
    return controller.subscribe(() => {
      if (first) { first = false; return; }
      conversation.nudge();
      if (binding && access?.canTurns) controller.lastTurns.nudge(binding);
    });
  }, [access?.canTurns, binding, controller, conversation]);
  const unavailable = runtime?.loaded && runtime.provenanceKnown && !access
    ? "The session manager does not offer this worker's conversation to you, or it does not manage this worker." : undefined;
  return <Dialog actions="none" className="conversation-panel" title={`Conversation with ${member.display_name}`} onClose={onClose} headerActions={<IconButton icon="close" label="Close" onClick={onClose} autoFocus />}>
    {!runtime?.loaded && <p role="status" className="conversation-note">Loading…</p>}
    {unavailable && <p className="conversation-note" role="alert">{unavailable}</p>}
    {conversation && state && <ConversationBody conversation={conversation} state={state} member={member} binding={binding} selfID={selfID} nameOf={nameOf} canSend={access?.canSend ?? false} canSteer={access?.canSteer ?? false} controller={controller} onShowMessage={onShowMessage} />}
  </Dialog>;
}
