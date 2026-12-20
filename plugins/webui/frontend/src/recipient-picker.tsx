import {useDirectionChange} from "./use-direction-change";
import {useEffect, useLayoutEffect, useRef, useState, type RefObject} from "react";
import {Avatar} from "./avatar";
import type {Member} from "./types";
import {Button, Input, TruncatedText} from "./ui";
import {motionOn} from "./motion";
import {closeHold} from "./presence";
import {t, useT} from "./i18n";
export type PickerClose = "escape" | "selection" | "outside" | "tab" | "obsolete";
type Props = {open: boolean; channelID: string; channelName: string; locked: boolean;
 members: Member[]; recipients: string[]; audience: string[];
 trigger: RefObject<HTMLButtonElement | null>; composer: RefObject<HTMLElement | null>; heading: RefObject<HTMLHeadingElement | null>;
 onClose: () => void; onSelect: (ids: string[], everyone: boolean) => void; id: string};
export function recipientChoices(members: Member[], selected: string[], audience: string[], channel: string, query: string) {
 const selectedIDs = new Set(selected), filter = query.trim().toLowerCase();
 const audienceIDs = new Set(audience);
 const remaining = members.filter(member => !selectedIDs.has(member.id) && member.display_name.toLowerCase().includes(filter));
 const everyone = t("recipient.everyone", {channel, count: audience.length});
 // Everyone stands for two or more members; with one, that member is the choice.
 return {everyone: audience.length > 1 && audience.some(id => !selectedIDs.has(id)) && everyone.toLowerCase().includes(filter) ? everyone : undefined,
  inChannel: remaining.filter(member => audienceIDs.has(member.id)),
  notInChannel: remaining.filter(member => !audienceIDs.has(member.id))};
}
export function recipientAddition(id: string, members: Member[], recipients: string[], audience: string[]): string[] {
 const available = new Set(members.filter(member => !recipients.includes(member.id)).map(member => member.id));
 return id === "*" ? [...new Set(audience.filter(value => available.has(value)))] : available.has(id) ? [id] : [];
}
// Decision: a recipient-local top-layer dialog, with committed pills as the only
// selection state. Serves: searchable mail/chat addressing, keyboard continuity.
// Evidence: the old native '+' option and separate sizing missed the requested
// presentation. Alternative: Apply duplicates draft state. Cost: local placement
// and reason-aware focus; no routing, dependency or recipient-policy changes.
export function RecipientPicker(props: Props) {
 const t = useT();
 const [query, setQuery] = useState("");
 const popup = useRef<HTMLDivElement>(null), search = useRef<HTMLInputElement>(null);
 const committed = useRef(props), returnFocus = useRef(false), focusedChoice = useRef<string | null>(null);
 const previousChannel = useRef(props.channelID);
 // On the page while open and while its close motion runs: the same element, marked closing and inert, until the motion ends.
 const [shown, setShown] = useState(props.open);
 if (props.open && !shown) setShown(true);
 const closedSince = useRef(false);
 const closing = shown && !props.open;
 useLayoutEffect(() => {
  const element = popup.current;
  return () => {
   if (!element?.contains(document.activeElement)) return;
   queueMicrotask(() => {
    if (document.activeElement && document.activeElement !== document.body && document.activeElement.isConnected) return;
    const current = committed.current;
    const target = [current.trigger.current, current.composer.current, current.heading.current].find(node => node?.isConnected && !node.matches(":disabled, [aria-disabled='true']"));
    target?.focus({preventScroll: true});
   });
  };
 }, []);
 useLayoutEffect(() => {committed.current = props;});
 const close = (reason: PickerClose) => {
  const current = committed.current;
  const ownsFocus = Boolean(popup.current?.contains(document.activeElement));
  returnFocus.current = reason === "escape" || reason === "selection" || (reason === "obsolete" && ownsFocus);
  current.onClose();
 };
 useLayoutEffect(() => {
  if (!shown && query) setQuery("");
  // The search is the person's for one opening: a reopen, even during the last close, starts empty (the list keeps its search while it fades).
  if (!props.open) closedSince.current = true;
  else if (closedSince.current) {closedSince.current = false;if (query) setQuery("");}
  if (!props.open && returnFocus.current) {
   returnFocus.current = false;
   const current = committed.current;
   const target = [current.trigger.current, current.composer.current, current.heading.current].find(node => node?.isConnected && !node.matches(":disabled, [aria-disabled='true']"));
   target?.focus({preventScroll: true});
  }
 });
 useLayoutEffect(() => {
  const changed = previousChannel.current !== props.channelID;previousChannel.current = props.channelID;
  if (props.open && (changed || props.locked || !props.trigger.current?.isConnected)) close("obsolete");
 });
 useDirectionChange(() => { if (props.open) close("obsolete"); });
 const choices = recipientChoices(props.members, props.recipients, props.audience, props.channelName, query);
 const eligible = new Set([...choices.inChannel, ...choices.notInChannel].map(member => member.id));
 useLayoutEffect(() => {
  if (!props.open || !focusedChoice.current) return;
  if (focusedChoice.current === "*" ? !choices.everyone : !eligible.has(focusedChoice.current)) {
   focusedChoice.current = null;search.current?.focus({preventScroll: true});
  }
 });
 useLayoutEffect(() => {
  const element = popup.current;
  if (!props.open || !element) return;
  if (!element.matches(":popover-open")) element.showPopover();search.current?.focus({preventScroll: true});
  let frame = 0, last = "";
  const place = () => {
   const anchor = committed.current.trigger.current;
   if (!anchor?.isConnected) {close("obsolete");return;}
   const at = anchor.getBoundingClientRect(), viewport = window.visualViewport;
   const x = viewport?.offsetLeft ?? 0, y = viewport?.offsetTop ?? 0;
   const width = viewport?.width ?? window.innerWidth, height = viewport?.height ?? window.innerHeight;
   const edge = 8, gap = 4, panelWidth = Math.max(0, Math.min(320, width - edge * 2));
   const above = Math.max(0, at.top - gap - y - edge), below = Math.max(0, y + height - edge - at.bottom - gap);
   const topSide = above >= 240 || above >= below;
   const sideHeight = topSide ? above : below;
   const available = Math.min(height - edge * 2, sideHeight < 64 ? height - edge * 2 : sideHeight);
   const key = [at.top,at.left,at.right,at.bottom,x,y,width,height,element.scrollHeight].join(":");
   if (key !== last) {
    last = key;element.style.width = `${panelWidth}px`;element.style.maxHeight = `${Math.max(0, available)}px`;
    // Layout size, not the painted box: the opening animation scales the picker and would shrink this read.
    const size = {width: element.offsetWidth, height: element.offsetHeight};
    const start = getComputedStyle(anchor).direction === "rtl" ? at.right - size.width : at.left;
    element.style.left = `${Math.max(x + edge, Math.min(start, x + width - edge - size.width))}px`;
    element.style.top = `${Math.max(y + edge, Math.min(topSide ? at.top - gap - size.height : at.bottom + gap, y + height - edge - size.height))}px`;
   }
   frame = requestAnimationFrame(place);
  };
  place();
  const inside = (target: EventTarget | null) => target instanceof Node && (element.contains(target) || committed.current.trigger.current?.contains(target));
  const pointer = (event: PointerEvent) => {if (!inside(event.target)) close("outside");};
  const focus = () => {queueMicrotask(() => {if (committed.current.open && !inside(document.activeElement)) close("tab");});};
  const key = (event: KeyboardEvent) => {if (event.key === "Escape") {event.preventDefault();event.stopPropagation();close("escape");}};
  document.addEventListener("pointerdown", pointer, true);document.addEventListener("focusin", focus, true);element.addEventListener("keydown", key);
  return () => {cancelAnimationFrame(frame);document.removeEventListener("pointerdown",pointer,true);document.removeEventListener("focusin",focus,true);element.removeEventListener("keydown",key);};
 }, [props.open]);
 // Taken off the page when its close motion ends; a reopen meanwhile keeps it and the motion reverses from where it is.
 useEffect(() => {
  const element = popup.current;
  if (!closing || !element) return;
  const done = () => {if (element.matches(":popover-open")) element.hidePopover();setShown(false);};
  if (!motionOn()) {done();return;}
  const ended = (event: TransitionEvent) => {if (event.target === element && event.propertyName === "opacity") done();};
  element.addEventListener("transitionend", ended);
  const timer = window.setTimeout(done, closeHold());
  return () => {element.removeEventListener("transitionend", ended);window.clearTimeout(timer);};
 }, [closing]);
 const select = (id: string) => {
  const current = committed.current;
  if (current.locked || !current.open) return;
  const ids = recipientAddition(id, current.members, current.recipients, current.audience);
  if (!ids.length) return;
  returnFocus.current = true;current.onSelect(ids, id === "*");close("selection");
 };
 const group = (label: string, members: Member[]) => members.length > 0 && <div role="group" aria-label={label}><p>{label}</p>{members.map(member => <Button variant="ghost" type="button" key={member.id} data-recipient-id={member.id} title={member.display_name} onClick={() => select(member.id)}><Avatar memberID={member.id} size={20} /><TruncatedText className="recipient-name" text={member.display_name} /></Button>)}</div>;
 return <div id={props.id} ref={popup} popover="manual" role="dialog" aria-label={t("recipient.add")} className="recipient-picker" hidden={!shown} data-closing={closing ? "" : undefined} inert={closing || undefined}
  onFocusCapture={event => {
   const target = event.target as HTMLElement;focusedChoice.current = target.dataset.recipientId ?? null;
   const list = target.closest(".recipient-choices");
   if (list) {const at=target.getBoundingClientRect(), box=list.getBoundingClientRect();if(at.top<box.top)list.scrollTop-=box.top-at.top;else if(at.bottom>box.bottom)list.scrollTop+=at.bottom-box.bottom;}
  }}>
  <Input className="ui-input" ref={search} aria-label={t("recipient.find")} placeholder={t("recipient.find")} value={query} onChange={event => setQuery(event.target.value)}
   onKeyDown={event => {if(event.key === "Enter") {event.stopPropagation();if(!event.nativeEvent.isComposing)event.preventDefault();}}} />
  <div className="recipient-choices">{choices.everyone && <Button variant="ghost" type="button" data-recipient-id="*" title={choices.everyone} onClick={() => select("*")}>{choices.everyone}</Button>}
   {group(t("recipient.inChannel"),choices.inChannel)}{group(t("recipient.notInChannel"),choices.notInChannel)}
   {!choices.everyone && !choices.inChannel.length && !choices.notInChannel.length && <p role="status">{t("recipient.none")}</p>}
  </div>
 </div>;
}
