import {useT} from "./i18n";
import {memo, useEffect, useMemo, useRef, useState, useSyncExternalStore} from "react";
import {MemberAvatar} from "./member-card";
import {pressVerdict} from "./card-press";
import {MemberMenu} from "./member-menu";
import {hostOffline, isRowBodyClick, rowStatus, workerBusy} from "./member-row-state";
import {newestPendingCommand, PendingLineText} from "./worker-ui";
import type {RoomController} from "./state";
import {type Reorder} from "./sidebar-order-ui";
import type {Member, RoomView} from "./types";
import {Badge, Time, useHoverNone} from "./ui";

/**
 * One member in the Members list: a plain row of one height, two lines. Line 1 is the name, the badge and the ⋯ menu; line 2 is
 * only what the presence dot cannot say: the pending command or the fact, "Last seen", then its time. The row itself is dragged to reorder.
 */
type MemberRowProps = {member: Member; controller: RoomController; room: RoomView;
  channelName?: string; preload: boolean; reorder: Reorder; busy: boolean; onMessage: (member: Member) => void; onRemove: (member: Member, opener: HTMLElement | null) => void};

/**
 * A row renders again only when its member, the room's snapshot (all its menu reads of the room), its channel, the list's order or the
 * drag state change; a live update to another member renders none of the other rows. The two actions
 * are stable functions by contract, and `reorder` is compared by its `key`, so a keystroke in the composer renders none of the rows.
 */
export const MemberRow = memo(function MemberRow({member, controller, room, channelName, preload, reorder, busy, onMessage, onRemove}: MemberRowProps) {
  const t = useT();
  const workers = useSyncExternalStore(controller.workers.subscribe, controller.workers.current, controller.workers.current);
  const touch = useHoverNone();
  const rowRef = useRef<HTMLLIElement>(null);
  const offline = workers.hostsLoaded && hostOffline(member, workers.hosts);
  // A command still queued for an unreachable agent manager is not shown: the row says only that the manager is offline.
  const pending = offline ? undefined : newestPendingCommand(workers.openCommands, member.id);
  const {badge, fact} = rowStatus(member, pending?.command);
  const presenceOnly = badge.kind === "online" || badge.kind === "offline";
  const busyActivity = member.kind === "agent" && (badge.kind === "busy" || badge.showsBusy);
  /** A click on the row itself, not on one of its controls, does what a click on the avatar does: it shows the member card. */
  const openCard = (event: React.MouseEvent<HTMLLIElement>) => {
    // A click inside a card or sheet the row opened (drawn in a portal) bubbles here through React; it is not a click on the row.
    if (!isRowBodyClick(event.currentTarget, event.target)) return;
    // A click that only dismissed a menu does nothing more, and one on the row whose card is open leaves it closed (the press closed it).
    const verdict = pressVerdict(event.nativeEvent, member.id);
    if (verdict === "ignore") return;
    const avatar = rowRef.current?.querySelector<HTMLElement>(".member-avatar-button");
    if (verdict === "switch" && avatar) avatar.dataset.cardSwitch = "true";
    avatar?.click();
  };
  const line = pending ? <PendingLineText item={pending} busy={workerBusy(member)}/> : fact && !offline ? fact.text : undefined;
  const lineTime = !pending && fact && !offline ? fact.at : undefined;
  const online = member.presence === "online";
  const lastSeen = !online ? member.last_online_at ?? undefined : undefined;
  const badges = offline ? <Badge tone="neutral" className="person-offline-badge">{t("member.managerOffline")}</Badge>
    : presenceOnly ? null
    : <Badge tone={badge.tone} dot={busyActivity ? "activity" : undefined} className="person-badge" data-agent-activity={member.kind === "agent" || undefined} data-fixed={badge.kind === "busy" || badge.kind === "idle" || undefined}><span>{badge.label}</span></Badge>;
  const hasLine = Boolean(badges || line || lastSeen || lineTime);
  const parts: React.ReactNode[] = [];
  if (line) parts.push(<span key="fact" className="person-fact-text" title={typeof line === "string" ? line : undefined}>{line}</span>);
  if (lastSeen) parts.push(<span key="seen" className={offline ? "person-fact-text" : "person-fact-time"}>{t("member.lastSeen")} <Time value={lastSeen} /></span>);
  if (lineTime) parts.push(<Time key="time" className="person-fact-time" value={lineTime} />);
  return <li ref={rowRef} className="person orderable" data-card-trigger={member.id} data-manager-offline={offline || undefined} onClick={openCard} {...reorder.rowProps(member.id)} {...reorder.rowDragProps?.(member.id, !touch && !busy)}>
    <MemberAvatar member={member} controller={controller} />
    <div className="person-body">
      <div className="person-head">
        <strong className="person-name" title={member.display_name}><bdi dir="auto" data-detect-ignore>{member.display_name}</bdi></strong>
        <span className="person-dot" data-presence={online ? "online" : "offline"} role="img" aria-label={online ? t("member.online") : t("member.offline")} />
        <MemberMenu rowRef={rowRef} member={member} room={room} controller={controller} channelName={channelName} preload={preload} order={reorder.menuOrder(member.id, () => rowRef.current?.querySelector<HTMLElement>(".member-actions button"))} onMessage={onMessage} onRemove={onRemove} />
      </div>
      {hasLine && <small className="person-line" data-kind={line && !pending ? fact?.kind : undefined} data-warn={!pending && fact?.warn || undefined} data-stale={!pending && fact?.stale || undefined}>
        {badges}
        {parts.map((part, index) => <span key={index} className="person-part">{(index > 0 || badges) && <span className="person-fact-dot" aria-hidden="true"> · </span>}{part}</span>)}
      </small>}
    </div>
  </li>;
}, (before, after) => before.member === after.member && before.controller === after.controller && before.room.snapshot === after.room.snapshot
  && before.channelName === after.channelName && before.preload === after.preload && before.busy === after.busy && before.reorder.key === after.reorder.key);
