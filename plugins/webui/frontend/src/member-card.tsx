import {useEffect, useId, useLayoutEffect, useMemo, useRef, useState, useSyncExternalStore} from "react";
import {useCardAction} from "./member-card-actions";
import {Avatar} from "./avatar";
import {avatarName, CardMachine} from "./member-card-state";
import {announceSwitch, cardSwitchEvent, pressIsOnOtherTrigger, pressVerdict} from "./card-press";
import {BoundMemberCard} from "./member-runtime";
import type {RoomController} from "./state";
import type {Member} from "./types";
import {Button, Popover, Sheet, useNarrow} from "./ui";
import {infoTipOpen} from "./ui/info-tip";
/** Focus moving into an info bubble opened from the card is still on the card. */
const inInfoBubble = (target: EventTarget | null) => target instanceof Element && target.closest(".ui-info-bubble") !== null;
import {Presence} from "./presence";
import {useT} from "./i18n";

/** The control Tab would reach after `from` if the card, which sits at the end of the page, were not in the way. */
function nextStop(from: HTMLElement): HTMLElement | undefined {
  const stops = Array.from(document.querySelectorAll<HTMLElement>("a[href], button:not(:disabled), input:not(:disabled), select:not(:disabled), textarea:not(:disabled), [tabindex]:not(span)"))
    .filter((element) => element.tabIndex >= 0 && !element.closest(".ui-positioner, [inert]") && element.getClientRects().length > 0);
  return stops[stops.indexOf(from) + 1];
}

const realTimers = {set: (run: () => void, ms: number) => window.setTimeout(run, ms), clear: (handle: unknown) => window.clearTimeout(handle as number)};

/**
 * A member's avatar with its presence dot, and the profile card behind it. The avatar is a button, so keyboard focus and a
 * tap open the card as hover does. On a wide screen the card is a popover anchored to the avatar (focus stays on the avatar,
 * so the next Tab stop is not hidden); below 640 px it is a bottom sheet that traps focus and closes on Esc, the backdrop or
 * a swipe down.
 */
/** A member sheet starts on its close button, so nothing in the header opens by itself when the sheet appears. */
const memberSheetFocus = (popup: HTMLElement | null) => popup?.querySelector<HTMLElement>(".member-card-close") ?? true;
export function MemberAvatar({member, controller}: {member: Member; controller: RoomController}) {
  const t = useT();
  const narrow = useNarrow();
  const [open, setOpen] = useState(false);
  const [anchor, setAnchor] = useState<HTMLButtonElement | null>(null);
  const pointer = useRef("mouse");
  const pressStarted = useRef(0);
  const suppressReturn = useRef(false);
  const returnTo = useRef<HTMLElement | null>(null);
  returnTo.current = anchor;
  const id = useId();
  const shown = useRef(false);
  // A card taken over by another member's, and a card that took over one, leave and arrive without a motion, so the card moves in place.
  const [yielded, setYielded] = useState(false);
  const [instant, setInstant] = useState(false);
  const instantNext = useRef(false);
  const machine = useMemo(() => new CardMachine(realTimers, (value) => { shown.current = value; setOpen(value); if (value) { setYielded(false); setInstant(instantNext.current); instantNext.current = false; } }), []);
  useEffect(() => () => machine.dispose(), [machine]);
  useEffect(() => {
    const yieldTo = (event: Event) => { if ((event as CustomEvent<string>).detail !== member.id) { setYielded(true); machine.outside(); } };
    window.addEventListener(cardSwitchEvent, yieldTo);
    return () => window.removeEventListener(cardSwitchEvent, yieldTo);
  }, [machine, member.id]);
  useEffect(() => {
    if (!open || narrow) return;
    // Escape closes the card first and goes no further, so an open members drawer stays.
    const key = (event: KeyboardEvent) => { if (event.key === "Escape" && !infoTipOpen()) { event.stopPropagation(); if (document.activeElement?.closest(".member-card")) anchor?.focus(); machine.escape(); } };
    window.addEventListener("keydown", key, true);
    return () => window.removeEventListener("keydown", key, true);
  }, [open, narrow, machine, anchor]);
  const action = useCardAction(member, controller, returnTo, () => {suppressReturn.current=true;machine.outside();setOpen(false);}, () => {suppressReturn.current=true;});
  useEffect(() => {
    const row=anchor?.closest(".person");
    const close=()=>{machine.outside();setOpen(false);};
    row?.addEventListener("member-card-close",close);
    return()=>row?.removeEventListener("member-card-close",close);
  }, [anchor,machine]);
  const showCard = open && !narrow;
  return <>
    <Button variant="ghost" size="icon" ref={setAnchor} className="member-avatar-button" data-card-trigger={member.id} aria-label={avatarName(member)} aria-haspopup={narrow ? "dialog" : "true"} aria-expanded={open}
      aria-describedby={showCard ? id : undefined}
      onPointerDown={(event) => { pointer.current = event.pointerType; pressStarted.current = performance.now(); }}
      onPointerEnter={(event) => { if (!narrow) machine.hoverEnter(event.pointerType); }} onPointerLeave={(event) => { if (!narrow) machine.hoverLeave(event.pointerType); }}
      onFocus={(event) => { if (action.active) return; if (suppressReturn.current) {suppressReturn.current=false;return;} if (!narrow) machine.focus(event.currentTarget.matches(":focus-visible")); }} onBlur={(event) => { if (!narrow && !(event.relatedTarget as Element | null)?.closest?.(".member-card")) machine.blur(); }}
      onKeyDown={(event) => {
        if (event.key === "ArrowDown" && !narrow && shown.current) {
          const first=document.getElementById(id)?.querySelector<HTMLElement>("button:not(:disabled), a[href], input:not(:disabled), [tabindex='0']");
          if(first){event.preventDefault();first.focus();}return;
        }
        // Tab from the avatar goes on to the row's next control; the card is a description, and its actions are in the menu.
        if (event.key !== "Tab" || event.shiftKey || narrow || !shown.current) return;
        const next = nextStop(event.currentTarget);
        if (next) { event.preventDefault(); next.focus(); }
      }}
      onClick={(event) => {
        const verdict = pressVerdict(event.nativeEvent, member.id);
        const fromRow = event.currentTarget.dataset.cardSwitch === "true";
        delete event.currentTarget.dataset.cardSwitch;
        if (verdict === "ignore") { pointer.current = "mouse"; return; }
        if (pointer.current === "touch" && performance.now() - pressStarted.current >= 500) return;
        if (verdict === "switch" || fromRow) { instantNext.current = true; announceSwitch(member.id); }
        if (narrow) setOpen(true); else machine.activate(pointer.current);
        pointer.current = "mouse";
      }}>
      <Avatar memberID={member.id} size={36} />
      <i className="presence-dot" data-online={member.presence === "online"} aria-hidden="true" />
    </Button>
    {action.dialog}
    {!yielded && <Presence reuse>{narrow
      ? open && <Sheet title={member.display_name} className="member-sheet" initialFocus={memberSheetFocus} onClose={() => setOpen(false)} returnTo={{current: anchor}}
          header={(titleID) => <div className="member-sheet-header"><BoundMemberCard onAction={action.choose} member={member} controller={controller} titleID={titleID} part="header" onClose={() => setOpen(false)} /></div>}>
          <BoundMemberCard onAction={action.choose} member={member} controller={controller} part="rest" onClose={() => setOpen(false)} />
        </Sheet>
      : showCard && <Popover anchor={anchor} open label={t("member.profileLabel", {name: member.display_name})} side="bottom" align="start" className={instant ? "member-card member-card-instant" : "member-card"} holdSide initialFocus={false} finalFocus={false}
          onPointerEnter={() => machine.cardEnter()} onPointerLeave={() => machine.cardLeave()}
          onOpenChange={(next, details) => { if (!next && !pressIsOnOtherTrigger(details?.event?.target, member.id)) machine.outside(); }}>
          <div id={id} className="member-card-content" data-member-id={member.id}
            onKeyDown={event=>{
              if(event.key!=="Tab"||event.defaultPrevented)return; // a key an info bubble in the card already handled is not the card's
              const controls=[...event.currentTarget.querySelectorAll<HTMLElement>("button:not(:disabled), a[href], input:not(:disabled), [tabindex='0']")];
              if(event.shiftKey && document.activeElement===controls[0]){event.preventDefault();anchor?.focus();}
              else if(!event.shiftKey && document.activeElement===controls.at(-1) && anchor){const next=nextStop(anchor);if(next){event.preventDefault();next.focus();machine.outside();}}
            }} onFocus={(event) => machine.cardFocusIn((event.target as Element).matches(":focus-visible"))} onBlur={(event) => { if (!event.currentTarget.contains(event.relatedTarget as Node | null) && !inInfoBubble(event.relatedTarget)) machine.cardFocusOut(event.relatedTarget === anchor); }}>
            <BoundMemberCard onAction={action.choose} member={member} controller={controller} />
          </div>
        </Popover>}</Presence>}
  </>;
}

/** The same card anchored to a non-avatar control, such as a mention chip. */
export function MemberCardPopover({member: suppliedMember, controller, anchor, open, onClose, instant = false}: {member: Member; controller: RoomController; anchor: React.RefObject<HTMLElement | null>; open: boolean; onClose: () => void; /** The card arrives with no motion: it took over from another member's open card. */ instant?: boolean}) {
  const t = useT();
  const narrow = useNarrow();
  const room = useSyncExternalStore(listener => controller.subscribe(listener), () => controller.current(), () => controller.current());
  const member = (room.live?.members ?? room.snapshot?.members)?.find(item => item.id === suppliedMember.id) ?? suppliedMember;
  const action = useCardAction(member, controller, anchor, onClose);
  const [yielded, setYielded] = useState(false);
  useEffect(() => {
    const yieldTo = (event: Event) => { if ((event as CustomEvent<string>).detail !== member.id) { setYielded(true); onClose(); } };
    window.addEventListener(cardSwitchEvent, yieldTo);
    return () => window.removeEventListener(cardSwitchEvent, yieldTo);
  }, [member.id, onClose]);
  useLayoutEffect(() => { if (open) setYielded(false); }, [open]);
  useEffect(() => {
    if (!open || narrow) return;
    const key = (event: KeyboardEvent) => { if (event.key === "Escape" && !infoTipOpen()) { event.stopPropagation(); onClose(); anchor.current?.focus(); } };
    window.addEventListener("keydown", key, true);
    return () => window.removeEventListener("keydown", key, true);
  }, [open, narrow, onClose, anchor]);
  return <>{action.dialog}{!yielded && <Presence reuse>{open && (narrow ? <Sheet title={member.display_name} className="member-sheet" initialFocus={memberSheetFocus} onClose={onClose} returnTo={anchor}
    header={(titleID) => <div className="member-sheet-header"><BoundMemberCard onAction={action.choose} member={member} controller={controller} titleID={titleID} part="header" onClose={onClose} /></div>}>
    <BoundMemberCard onAction={action.choose} member={member} controller={controller} part="rest" onClose={onClose} />
  </Sheet> : <Popover anchor={anchor.current} open label={t("member.profileLabel", {name: member.display_name})} side="bottom" align="start" className={instant ? "member-card member-card-instant" : "member-card"} finalFocus={anchor}
    onOpenChange={(next, details) => { if (!next && !pressIsOnOtherTrigger(details?.event?.target, member.id)) onClose(); }}>
    <div className="member-card-content" data-member-id={member.id}><BoundMemberCard onAction={action.choose} member={member} controller={controller} /></div>
  </Popover>)}</Presence>}</>;
}
