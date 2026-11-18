import {MemberPresence} from "./member-presence";
import {useEffect, useMemo, useRef, useState, useSyncExternalStore} from "react";
import {MemberAvatar} from "./member-card";
import {MemberMenu} from "./member-menu";
import {hostOffline, rowStatus} from "./member-row-state";
import {newestPendingCommand, PendingWorkerStatus} from "./worker-ui";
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
export function MemberRow({member, controller, room, channelName, preload, reorder, busy, onMessage, onRemove}: {member: Member; controller: RoomController; room: RoomView;
  channelName?: string; preload: boolean; reorder: Reorder; busy: boolean; onMessage: (member: Member) => void; onRemove: (member: Member, opener: HTMLElement | null) => void}) {
  const workers = useSyncExternalStore(controller.workers.subscribe, controller.workers.current, controller.workers.current);
  const touch = useHoverNone();
  const rowRef = useRef<HTMLLIElement>(null);
  const pending = newestPendingCommand(workers.openCommands, member.id);
  const {badge, fact} = rowStatus(member, pending?.command);
  const offline = workers.hostsLoaded && hostOffline(member, workers.hosts);
  const presenceOnly = badge.label === "Online" || badge.label === "Offline";
  return <li ref={rowRef} className="person orderable" {...reorder.rowProps(member.id)}>
    {!touch && <DragHandle label={member.display_name} busy={busy} {...reorder.handleProps(member.id)} />}
    <MemberAvatar member={member} controller={controller} />
    <div className="person-body">
      <div className="person-head">
        <strong className="person-name" title={member.display_name} data-detect-ignore>{member.display_name}</strong>
        {offline ? <span className="person-badge person-status"><Badge tone={badge.tone} data-historical>{badge.label}</Badge><Badge tone="neutral">{member.kind === "agent" && member.mail_paused ? "Host offline · mail paused" : "Host offline"}</Badge></span>
          : <Badge tone={badge.tone} dot={presenceOnly || badge.label === "Mail paused" || badge.label.startsWith("Working")} busy={badge.busy}
              className={`person-badge${presenceOnly ? " person-presence-dot" : ""}`} aria-hidden={presenceOnly || undefined}>
              {presenceOnly ? null : badge.label}
            </Badge>}
        <MemberMenu rowRef={rowRef} member={member} room={room} controller={controller} channelName={channelName} preload={preload} order={reorder.menuOrder(member.id)} onMessage={onMessage} onRemove={onRemove} />
      </div>
      <small><MemberPresence member={member}/></small>
      {pending && <PendingWorkerStatus item={pending} busy={member.worker?.state === "running" && member.worker.sub_state === "busy"}/>}
      {fact && !offline && <p className="person-fact" data-kind={fact.kind} data-warn={fact.warn || undefined} data-stale={fact.stale || undefined}>
        <span className="person-fact-text" title={fact.text}>{fact.text}</span>
        {fact.at && <><span className="person-fact-dot" aria-hidden="true">·</span><Time className="person-fact-time" value={fact.at} /></>}
      </p>}
    </div>
  </li>;
}
