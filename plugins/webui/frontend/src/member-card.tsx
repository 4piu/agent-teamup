import {useEffect, useId, useLayoutEffect, useMemo, useRef, useState} from "react";
import {createPortal} from "react-dom";
import {Avatar} from "./avatar";
import {Icon} from "./icons";
import {activityIcon, activityText, avatarName, CardMachine, placeCard, showsActivityLine} from "./member-card-state";
import {BoundMemberCardBody} from "./member-runtime";
import type {RoomController} from "./state";
import type {Member} from "./types";
import "./member-card.css";
import {Button} from "./ui";

const realTimers = {set: (run: () => void, ms: number) => window.setTimeout(run, ms), clear: (handle: unknown) => window.clearTimeout(handle as number)};

/**
 * A member's avatar with its presence dot, and the profile card behind it
 * (contract AT-46 §2.1, §2.3). The avatar is a button, so keyboard focus and a
 * tap open the card as hover does; the card is described to screen readers
 * through aria-describedby while open. It is drawn in a portal so the
 * members drawer's own transform cannot displace it.
 */
export function MemberAvatar({member, controller}: {member: Member; controller: RoomController}) {
  const [open, setOpen] = useState(false);
  const [position, setPosition] = useState<{left: number; top: number}>();
  const button = useRef<HTMLButtonElement>(null);
  const card = useRef<HTMLDivElement>(null);
  const pointer = useRef("mouse");
  const id = useId();
  const machine = useMemo(() => new CardMachine(realTimers, setOpen), []);
  useEffect(() => () => machine.dispose(), [machine]);

  useEffect(() => {
    if (!open) return;
    // Escape closes the card first and goes no further, so an open members drawer stays.
    const key = (event: KeyboardEvent) => { if (event.key === "Escape") { event.stopPropagation(); machine.escape(); } };
    const down = (event: PointerEvent) => {
      const target = event.target as Node;
      if (!button.current?.contains(target) && !card.current?.contains(target)) machine.outside();
    };
    window.addEventListener("keydown", key, true);
    document.addEventListener("pointerdown", down);
    return () => { window.removeEventListener("keydown", key, true); document.removeEventListener("pointerdown", down); };
  }, [open, machine]);

  // Placed after layout so the card's own size is known, and again when the viewport changes.
  useLayoutEffect(() => {
    if (!open) { setPosition(undefined); return; }
    const place = () => {
      if (!button.current || !card.current) return;
      // Below the whole row (or above it), so the card never covers the row's own name and activity line.
      const avatar = button.current.getBoundingClientRect();
      const row = button.current.closest("li")?.getBoundingClientRect() ?? avatar;
      setPosition(placeCard({left: avatar.left, right: avatar.right, top: row.top, bottom: row.bottom}, {width: card.current.offsetWidth, height: card.current.offsetHeight},
        {width: document.documentElement.clientWidth, height: document.documentElement.clientHeight}));
    };
    place();
    window.addEventListener("resize", place);
    return () => window.removeEventListener("resize", place);
  }, [open, member]);

  return <>
    <Button variant="bare" ref={button} type="button" className="member-avatar-button" aria-label={avatarName(member)} aria-haspopup="true" aria-expanded={open}
      aria-describedby={open ? id : undefined}
      onPointerDown={(event) => { pointer.current = event.pointerType; }}
      onPointerEnter={(event) => machine.hoverEnter(event.pointerType)} onPointerLeave={(event) => machine.hoverLeave(event.pointerType)}
      onFocus={(event) => machine.focus(event.currentTarget.matches(":focus-visible"))} onBlur={() => machine.blur()}
      onClick={() => { machine.activate(pointer.current); pointer.current = "mouse"; }}>
      <Avatar memberID={member.id} size={36} />
      <i className="presence-dot" data-online={member.presence === "online"} aria-hidden="true" />
    </Button>
    {open && createPortal(
      <div ref={card} id={id} className="member-card" role="group" data-placed={position ? "true" : "false"}
        style={position ?? {left: 0, top: 0}} onPointerEnter={() => machine.cardEnter()} onPointerLeave={() => machine.cardLeave()}>
        <div className="member-card-head"><Avatar memberID={member.id} size={36} />
          <div><strong>{member.display_name}</strong>{member.description && <p>{member.description}</p>}</div></div>
        <BoundMemberCardBody member={member} controller={controller} />
      </div>, document.body)}
  </>;
}

/** The established AT-46 card anchored to a non-avatar control, such as a mention chip. */
export function MemberCardPopover({member, controller, anchor, open, onClose}: {member: Member; controller: RoomController; anchor: React.RefObject<HTMLElement | null>; open: boolean; onClose: () => void}) {
  const card = useRef<HTMLDivElement>(null);
  const [position, setPosition] = useState<{left:number;top:number}>();
  useEffect(() => {
    if (!open) return;
    const key = (event: KeyboardEvent) => { if (event.key === "Escape") { event.stopPropagation(); onClose(); anchor.current?.focus(); } };
    const down = (event: PointerEvent) => { const target=event.target as Node;if(!anchor.current?.contains(target)&&!card.current?.contains(target))onClose(); };
    window.addEventListener("keydown",key,true);document.addEventListener("pointerdown",down);
    return()=>{window.removeEventListener("keydown",key,true);document.removeEventListener("pointerdown",down);};
  },[open,onClose,anchor]);
  useLayoutEffect(()=>{if(!open){setPosition(undefined);return;}const place=()=>{if(!anchor.current||!card.current)return;const box=anchor.current.getBoundingClientRect();setPosition(placeCard(box,{width:card.current.offsetWidth,height:card.current.offsetHeight},{width:document.documentElement.clientWidth,height:document.documentElement.clientHeight}));};place();window.addEventListener("resize",place);return()=>window.removeEventListener("resize",place);},[open,member,anchor]);
  if(!open)return null;
  return createPortal(<div ref={card} className="member-card" role="group" data-placed={position?"true":"false"} style={position??{left:0,top:0}}>
    <div className="member-card-head"><Avatar memberID={member.id} size={36}/><div><strong>{member.display_name}</strong>{member.description&&<p>{member.description}</p>}</div></div>
    <BoundMemberCardBody member={member} controller={controller}/>
  </div>,document.body);
}

/** The line under the name: an online agent's activity, as an icon and a word. */
export function ActivityLine({member}: {member: Member}) {
  if (!showsActivityLine(member)) return null;
  return <span className="activity-line" data-status={member.activity?.status ?? "unknown"} data-historical={member.activity?.historical || undefined}>
    <Icon name={activityIcon(member.activity)} />{activityText(member.activity)}</span>;
}
