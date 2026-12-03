import {useDirectionChange} from "./use-direction-change";
import {menuItemClass, menuPopupClass} from "@/components/ui/dropdown-menu";
import {Menu as BaseMenu} from "@base-ui/react/menu";
import {useCallback, useEffect, useRef, useState, type ReactNode} from "react";
import {registerFocusPopup} from "./focus-keeper";
import {useReturnFocusAtClose} from "./ui/focus-at-close";
import type {MenuOrder} from "./member-menu";
import {Icon, IconButton} from "./icons";
import {chooseMove, reorderItems, type Reorder} from "./sidebar-order-ui";
import type {MenuItem} from "./ui/menu";
import {useHoverNone} from "./ui/overflow-actions";
import {t, useT} from "./i18n";

export function channelMenuItems(administrator: boolean, unread: boolean, marking: boolean, order: MenuOrder): MenuItem[] {
  return [{id:"edit",label:administrator?t("channel.edit"):t("channel.details"),icon:administrator?"edit":"info"},
    ...(unread ? [{id:"read",label:t("channel.markRead"),icon:"check" as const,disabled:marking}] : []), ...reorderItems(order)];
}

/** One shared menu for the row button, right-click and a stationary 500 ms touch. */
export function ChannelRow({id, name, current, administrator, unread, marking, reorder, onEdit, onMarkRead, badge, dragHandle, children}: {
  id: string; name: string; current: boolean; administrator: boolean; unread: boolean; marking: boolean; reorder: Reorder;
  onEdit: (opener: HTMLElement | undefined)=>void; onMarkRead: ()=>void; badge?: ReactNode; dragHandle?: ReactNode; children: ReactNode;
}) {
  const t = useT();
  const touch = useHoverNone();
  const row = useRef<HTMLLIElement>(null);
  const [open,setOpen] = useState(false);
  const [point,setPoint] = useState<{x:number;y:number}>();
  const [explain,setExplain] = useState<string>();
  const press = useRef<{x:number;y:number;timer:ReturnType<typeof setTimeout>}>(undefined);
  const suppressClick = useRef(false);
  const cancelPress = () => {if (press.current) clearTimeout(press.current.timer);press.current=undefined;};
  useDirectionChange(() => { cancelPress(); setOpen(false); setPoint(undefined); });
  useEffect(()=>cancelPress,[]);
  const order = reorder.menuOrder(id);
  const items = channelMenuItems(administrator,unread,marking,order);
  const popup = useRef<HTMLDivElement>(null);
  const [trigger, setTrigger] = useState<HTMLElement | null>(null);
  const [keyboardOpen, setKeyboardOpen] = useState(false);
  const link = useCallback(() => row.current?.querySelector<HTMLElement>(".channel-button") ?? null, []);
  const focusTarget = useCallback(() => keyboardOpen ? trigger : link(), [keyboardOpen, link, trigger]);
  const setPopup = useCallback((element: HTMLDivElement | null) => {
    popup.current = element;
    if (element) registerFocusPopup(element, focusTarget());
  }, [focusTarget]);
  useReturnFocusAtClose(open, popup, link);
  const openFromRow = (x: number, y: number) => {
    setKeyboardOpen(false);
    setPoint({x, y});
    setOpen(true);
  };
  const choose = (action: string) => {
    if (action === "edit") onEdit(link() ?? undefined);
    else if (action === "read") onMarkRead();
    else setExplain(chooseMove(order,action));
    setOpen(false);
  };
  return <BaseMenu.Root open={open} modal={false} onOpenChange={(next, details) => {
    if (next) {
      // Base UI reports arrow-key opens as navigation and keyboard activation as a press with no pointer detail.
      setKeyboardOpen(details.reason === "list-navigation" || (details.reason === "trigger-press" && details.event.detail === 0));
    }
    setPoint(undefined);
    setOpen(next);
  }}>
    <li ref={row} className="orderable channel-row" data-current={current} data-menu-open={open || undefined} {...reorder.rowProps(id)}
      onContextMenu={event=>{event.preventDefault();if (press.current) suppressClick.current=true;cancelPress();openFromRow(event.clientX,event.clientY);}}
      onPointerDown={event=>{
        if (event.pointerType !== "touch" || (event.target as HTMLElement).closest(".channel-actions")) return;
        cancelPress();suppressClick.current=false;
        const {clientX:x,clientY:y}=event;
        press.current={x,y,timer:setTimeout(()=>{suppressClick.current=true;openFromRow(x,y);press.current=undefined;},500)};
      }}
      onPointerMove={event=>{if (press.current && Math.hypot(event.clientX-press.current.x,event.clientY-press.current.y)>=10) cancelPress();}}
      onPointerUp={cancelPress} onPointerCancel={cancelPress}
      onClickCapture={event=>{if (suppressClick.current) {event.preventDefault();event.stopPropagation();suppressClick.current=false;}}}>
      {!touch && dragHandle}
      {children}
      <span className="channel-row-controls" data-has-badge={Boolean(badge) || undefined}>
        {badge}
        <BaseMenu.Trigger ref={setTrigger} render={<IconButton className="channel-actions" icon="more" label={t("channel.actions", {name})} onPointerDown={()=>setPoint(undefined)}/>} />
      </span>
      {explain && <p role="alert" className="position-explain channel-move-explain"><span>{explain}</span><IconButton icon="close" label={t("channel.dismiss")} onClick={()=>setExplain(undefined)}/></p>}
    </li>
    <BaseMenu.Portal><BaseMenu.Positioner className="ui-positioner channel-menu-positioner z-toast" align="start" sideOffset={point?0:4} collisionPadding={8}
      anchor={point ? {getBoundingClientRect:()=>new DOMRect(point.x,point.y,0,0)} : undefined}>
      <BaseMenu.Popup ref={setPopup} tabIndex={0} className={`ui-popup ui-menu max-w-(--available-width) min-w-48 ${menuPopupClass}`} finalFocus={false}>
        {items.map(item=><BaseMenu.Item key={item.id} className={`ui-menu-item ${menuItemClass}`} disabled={item.disabled} aria-disabled={Boolean(item.unavailable)}
          data-unavailable={item.unavailable || undefined} onClick={()=>choose(item.id)}>
          {item.icon && <Icon name={item.icon}/>}<span>{item.label}</span>
        </BaseMenu.Item>)}
      </BaseMenu.Popup>
    </BaseMenu.Positioner></BaseMenu.Portal>
  </BaseMenu.Root>;
}
