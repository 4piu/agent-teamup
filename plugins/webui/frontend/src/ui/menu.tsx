import {useDirectionChange} from "../use-direction-change";
import {useMovingAnchor} from "./moving-anchor";
import {Menu as BaseMenu} from "@base-ui/react/menu";
import {Fragment, useEffect, useId, useLayoutEffect, useRef, useState, type ReactElement, type ReactNode} from "react";
import {Icon, type IconName} from "../icons";
import {usePopupFocusRef, useReturnFocusAtClose} from "./focus-at-close";
import {menuItemClass, menuPopupClass} from "@/components/ui/dropdown-menu";
import {cn} from "cn";
import {useT} from "../i18n";

export interface MenuItem {
  id: string;
  separatorBefore?: boolean;
  label: string;
  icon?: IconName;
  iconPressed?: boolean;
  /** Not selectable and skipped by the keyboard. */
  disabled?: boolean;
  /** Not available now: the item stays focusable and selectable so its owner can say why, and reads as dimmed and aria-disabled. */
  unavailable?: boolean;
  destructive?: boolean;
  /** A choice among the items: the current one is checked. Items that set it are one radio group. */
  checked?: boolean;
  /** Why the item is as it is; read out with the item as its accessible description. */
  description?: string;
  /** The current state shown at the row's end, for a row that toggles something (for example `On`). */
  value?: string;
  /** A second line under the label, always visible (for example why the row's action is not available). */
  detail?: string;
  /** Selecting the row leaves the menu open, so the person sees the state change. */
  keepOpen?: boolean;
  /** A small update dot after the label; `ariaLabel` then names the row with that fact. */
  dot?: boolean;
  ariaLabel?: string;
}

/**
 * A menu opened by its trigger: roving focus, typeahead, Escape and an outside click close it and focus returns to the
 * trigger. It is not modal, so the page behind keeps scrolling and the menu follows its trigger.
 */
/** `note` is plain text above the items (with its own button, if it needs one), for something the person should read before choosing. */
export function Menu({trigger, items, onSelect, onOpenChange, className, note, open, point, focusFirst, finalFocus, align, edge = 8}: {trigger: ReactElement; items: MenuItem[]; onSelect: (id: string) => void;
  onOpenChange?: (open: boolean) => void; className?: string; note?: ReactNode; open?: boolean; point?: {x: number; y: number}; focusFirst?: boolean; finalFocus?: () => HTMLElement | null; align?: "start" | "center" | "end"; /** Least distance in px between the menu and the window edge (8 by default). */ edge?: number}) {
  const t = useT();
  const base = useId();
  const [triggerElement, setTriggerElement] = useState<HTMLElement | null>(null);
  const [internalOpen, setInternalOpen] = useState(false);
  const isOpen = open ?? internalOpen;
  useDirectionChange(() => {
    if (!isOpen) return;
    closeReason.current = undefined;
    setInternalOpen(false);
    onOpenChange?.(false);
  });
  const movingAnchor = useMovingAnchor(triggerElement, !point && isOpen);
  const [popup, setPopup] = usePopupFocusRef(triggerElement);
  // Base UI would return focus when the exit motion ends; it returns now.
  useReturnFocusAtClose(open ?? internalOpen, popup, () => finalFocus ? (closeReason.current === "escape-key" ? finalFocus() : null) : triggerElement);
  const choices = items.some((item) => item.checked !== undefined);
  // Item actions own their resulting focus; only Escape requests an explicit return.
  const closeReason = useRef<string | undefined>(undefined);
  useEffect(() => {
    if (!open || !focusFirst) return;
    const frame = requestAnimationFrame(() => popup.current?.querySelector<HTMLElement>('[role="menuitem"]:not([data-disabled])')?.focus());
    return () => cancelAnimationFrame(frame);
  }, [open, focusFirst]);
  return <BaseMenu.Root open={isOpen} onOpenChange={(open, details) => {closeReason.current = open ? undefined : details.reason;setInternalOpen(open);onOpenChange?.(open);}}>
    <BaseMenu.Trigger ref={setTriggerElement} render={trigger} />
    {/* A menu that has started to close takes no Tab stop and no pointer while its exit motion runs. The positioner is inert, not only the popup: Base UI's focus guards sit beside the popup inside it. */}
    {/* Keep the press point inside the menu gutter even when collision makes it open above. */}
    <BaseMenu.Portal keepMounted><BaseMenu.Positioner inert={!isOpen} positionMethod="fixed" className="ui-positioner z-toast" align={point ? "start" : align} sideOffset={point ? -2 : 4} collisionPadding={edge} anchor={point ? {getBoundingClientRect: () => new DOMRect(point.x, point.y, 0, 0)} : movingAnchor}>
      <BaseMenu.Popup ref={setPopup} tabIndex={0} finalFocus={false} className={cn("ui-popup ui-menu max-w-(--available-width) min-w-48", menuPopupClass, className)}>
        {note && <div className="ui-menu-note m-0 px-2 py-1.5 text-sm wrap-anywhere text-muted-foreground" role="status">{note}</div>}
        {choices ? <BaseMenu.RadioGroup value={items.find((item) => item.checked)?.id ?? ""}>{items.map((item) => { const Item = (item.checked === undefined ? BaseMenu.Item : BaseMenu.RadioItem) as typeof BaseMenu.Item; return <Fragment key={item.id}>{item.separatorBefore && <BaseMenu.Separator className="member-menu-separator -mx-1 my-1 h-px bg-border"/>}<Item {...(item.checked === undefined ? {} : {value: item.id})} className={`ui-menu-item ${menuItemClass}`} data-variant={item.destructive ? "destructive" : undefined} data-destructive={item.destructive || undefined} data-unavailable={item.unavailable || undefined}
          aria-disabled={Boolean(item.unavailable || item.disabled)} closeOnClick={item.keepOpen ? false : undefined} data-tooltip={item.unavailable ? t("ui.itemUnavailable", {label: item.label}) : undefined} disabled={item.disabled} onClick={() => {
            // Let the library finish its selection focus before the action moves it.
            queueMicrotask(() => onSelect(item.id));
          }}
          aria-label={item.ariaLabel} aria-describedby={item.description ? `${base}-${item.id}` : undefined}>
          {item.checked !== undefined && <span className="ui-menu-check" aria-hidden="true">{item.checked && <Icon name="check" />}</span>}{item.icon && (item.iconPressed ? <span className="bookmark-selected"><Icon name={item.icon} /></span> : <Icon name={item.icon} />)}<span className="ui-menu-label">{item.label}{item.dot && <span className="update-dot update-dot-tab" aria-hidden="true" />}</span>
          {item.value !== undefined && <span className="ui-menu-value">{item.value}</span>}
          {item.detail && <span className="ui-menu-detail">{item.detail}</span>}
          {item.description && <span id={`${base}-${item.id}`} className="visually-hidden" aria-hidden="true">{item.description}</span>}
        </Item></Fragment>; })}</BaseMenu.RadioGroup> : <>{items.map((item) => { const Item = (item.checked === undefined ? BaseMenu.Item : BaseMenu.RadioItem) as typeof BaseMenu.Item; return <Fragment key={item.id}>{item.separatorBefore && <BaseMenu.Separator className="member-menu-separator -mx-1 my-1 h-px bg-border"/>}<Item {...(item.checked === undefined ? {} : {value: item.id})} className={`ui-menu-item ${menuItemClass}`} data-variant={item.destructive ? "destructive" : undefined} data-destructive={item.destructive || undefined} data-unavailable={item.unavailable || undefined}
          closeOnClick={item.keepOpen ? false : undefined} aria-disabled={Boolean(item.unavailable || item.disabled)} data-tooltip={item.unavailable ? t("ui.itemUnavailable", {label: item.label}) : undefined} disabled={item.disabled} onClick={() => {
            // Let the library finish its selection focus before the action moves it.
            queueMicrotask(() => onSelect(item.id));
          }}
          aria-label={item.ariaLabel} aria-describedby={item.description ? `${base}-${item.id}` : undefined}>
          {item.checked !== undefined && <span className="ui-menu-check" aria-hidden="true">{item.checked && <Icon name="check" />}</span>}{item.icon && (item.iconPressed ? <span className="bookmark-selected"><Icon name={item.icon} /></span> : <Icon name={item.icon} />)}<span className="ui-menu-label">{item.label}{item.dot && <span className="update-dot update-dot-tab" aria-hidden="true" />}</span>
          {item.value !== undefined && <span className="ui-menu-value">{item.value}</span>}
          {item.detail && <span className="ui-menu-detail">{item.detail}</span>}
          {item.description && <span id={`${base}-${item.id}`} className="visually-hidden" aria-hidden="true">{item.description}</span>}
        </Item></Fragment>; })}</>}
      </BaseMenu.Popup>
    </BaseMenu.Positioner></BaseMenu.Portal>
  </BaseMenu.Root>;
}
