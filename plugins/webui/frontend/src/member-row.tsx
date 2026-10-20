import {useEffect, useMemo, useState, useSyncExternalStore} from "react";
import {conversationAccess} from "./conversation";
import {MemberAvatar} from "./member-card";
import {MemberMenu} from "./member-menu";
import {memberBadge, rowFact} from "./member-row-state";
import type {RoomController} from "./state";
import {DragHandle, type Reorder} from "./sidebar-order-ui";
import type {Member, RoomView} from "./types";
import {Badge, Time, useHoverNone} from "./ui";
import "./member-row.css";

/**
 * One member in the Members list (artboard 1): the avatar, the name, one status chip, and at most one fact line whose time
 * stays pinned while only its text shortens. The ⋯ menu and the drag handle appear on hover or focus on a pointer device;
 * on touch there is no handle and the ⋯ is always there, with Move up and Move down inside it.
 */
export function MemberRow({member, controller, room, channelName, preload, reorder, busy, onMessage}: {member: Member; controller: RoomController; room: RoomView;
  channelName?: string; preload: boolean; reorder: Reorder; busy: boolean; onMessage: (member: Member) => void}) {
  const [binding, setBinding] = useState(() => controller.runtime.current().bindings.find((value) => value.member_id === member.id));
  useEffect(() => controller.runtime.subscribe((runtime) => setBinding(runtime.bindings.find((value) => value.member_id === member.id))), [controller, member.id]);
  const access = useMemo(() => binding ? conversationAccess({...controller.runtime.current(), bindings: [binding]}, member.id) : undefined, [binding, controller, member.id]);
  // The newest turn is read when the worker's binding changes, and again when the room moves (a turn may end without the binding changing).
  useEffect(() => { if (access?.canTurns && binding) controller.lastTurns.observe(binding); }, [access?.canTurns, binding, controller]);
  useEffect(() => {
    if (!access?.canTurns || !binding) return;
    let first = true;
    return controller.subscribe(() => { if (first) { first = false; return; } controller.lastTurns.nudge(binding); });
  }, [access?.canTurns, binding, controller]);
  useSyncExternalStore(controller.lastTurns.subscribe, controller.lastTurns.snapshot, controller.lastTurns.snapshot);
  const [, tick] = useState(0);
  useEffect(() => { const timer = window.setInterval(() => tick((value) => value + 1), 30_000); return () => window.clearInterval(timer); }, []);
  const touch = useHoverNone();
  const badge = memberBadge(member, binding);
  const last = binding && access?.canTurns ? controller.lastTurns.get(binding.binding_id) : undefined;
  const fact = rowFact(member, binding, last, badge);
  return <li className="person orderable" {...reorder.rowProps(member.id)}>
    {!touch && <DragHandle label={member.display_name} busy={busy} {...reorder.handleProps(member.id)} />}
    <MemberAvatar member={member} controller={controller} />
    <div className="person-body">
      <div className="person-head">
        <strong className="person-name" title={member.display_name} data-detect-ignore>{member.display_name}</strong>
        <Badge tone={badge.tone} dot={badge.label === "Working"} className="person-badge">{badge.label}</Badge>
        <MemberMenu member={member} room={room} controller={controller} channelName={channelName} preload={preload} order={reorder.menuOrder(member.id)} onMessage={onMessage} />
      </div>
      {fact && <p className="person-fact" data-kind={fact.kind} data-warn={fact.warn || undefined} data-stale={fact.stale || undefined}>
        <span className="person-fact-text" title={fact.text}>{fact.text}</span>
        {fact.at && <><span className="person-fact-dot" aria-hidden="true">·</span><Time className="person-fact-time" value={fact.at} /></>}
      </p>}
    </div>
  </li>;
}
