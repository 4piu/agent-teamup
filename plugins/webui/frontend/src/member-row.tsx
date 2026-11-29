import {MemberPresence} from "./member-presence";
import {useEffect, useMemo, useRef, useState, useSyncExternalStore} from "react";
import {MemberAvatar} from "./member-card";
import {MemberMenu} from "./member-menu";
import {hostOffline, rowStatus, workerBusy} from "./member-row-state";
import {newestPendingCommand, PendingLineText} from "./worker-ui";
import type {RoomController} from "./state";
import {type Reorder} from "./sidebar-order-ui";
import type {Member, RoomView} from "./types";
import {Badge, Time, useHoverNone} from "./ui";

/**
 * One member in the Members list: a plain row of one height, two lines. Line 1 is the name, the badge and the ⋯ menu; line 2 is
 * the presence, then the pending command or the fact, then its time (AT-335). The row itself is dragged to reorder.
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
  /** A click on the row itself, not on one of its controls, does what a click on the avatar does: it shows the member card. */
  const openCard = (event: React.MouseEvent<HTMLLIElement>) => {
    if ((event.target as Element).closest("button, a, [role=button], [role=menu], .member-actions")) return;
    rowRef.current?.querySelector<HTMLElement>(".member-avatar-button")?.click();
  };
  const line = pending ? <PendingLineText item={pending} busy={workerBusy(member)}/> : fact && !offline ? fact.text : undefined;
  const lineTime = !pending && fact && !offline ? fact.at : undefined;
  return <li ref={rowRef} className="person orderable" onClick={openCard} {...reorder.rowProps(member.id)} {...reorder.rowDragProps?.(member.id, !touch && !busy)}>
    <MemberAvatar member={member} controller={controller} />
    <div className="person-body">
      <div className="person-head">
        <strong className="person-name" title={member.display_name} data-detect-ignore>{member.display_name}</strong>
        {offline ? <span className="person-badge person-status"><Badge tone={badge.tone} data-historical>{badge.label}</Badge><Badge tone="neutral">{member.kind === "agent" && member.mail_paused ? "Host offline · mail paused" : "Host offline"}</Badge></span>
          : <Badge tone={badge.tone} dot={presenceOnly || badge.label === "Mail paused" || badge.label.startsWith("Working")} busy={badge.busy}
              className={`person-badge${presenceOnly ? " person-presence-dot" : ""}`} aria-hidden={presenceOnly || undefined}>
              {presenceOnly ? null : badge.label}
            </Badge>}
        <MemberMenu rowRef={rowRef} member={member} room={room} controller={controller} channelName={channelName} preload={preload} order={reorder.menuOrder(member.id, () => rowRef.current?.querySelector<HTMLElement>(".member-actions button"))} onMessage={onMessage} onRemove={onRemove} />
      </div>
      <small className="person-line" data-kind={line && !pending ? fact?.kind : undefined} data-warn={!pending && fact?.warn || undefined} data-stale={!pending && fact?.stale || undefined}>
        <MemberPresence member={member} plain/>
        {line && <><span className="person-fact-dot" aria-hidden="true"> · </span><span className="person-fact-text" title={typeof line === "string" ? line : undefined}>{line}</span></>}
        {lineTime && <><span className="person-fact-dot" aria-hidden="true"> · </span><Time className="person-fact-time" value={lineTime} /></>}
      </small>
    </div>
  </li>;
}
