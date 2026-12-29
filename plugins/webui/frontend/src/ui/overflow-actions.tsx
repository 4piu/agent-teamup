import {useCallback, useId, useState, useSyncExternalStore, type ReactNode, type Ref} from "react";
import {Icon} from "../icons";
import {Button} from "./button";
import {IconButton} from "./icon-button";
import {Menu, type MenuItem} from "./menu";
import {Sheet} from "./sheet";
import {Presence} from "../presence";

function useMedia(query: string): boolean {
  const subscribe = useCallback((notify: () => void) => {
    const list = window.matchMedia?.(query);
    list?.addEventListener("change", notify);
    return () => list?.removeEventListener("change", notify);
  }, [query]);
  return useSyncExternalStore(subscribe, () => window.matchMedia?.(query).matches ?? false, () => false);
}

/** True on a device that cannot hover (touch): the stable media query, read at mount and on its change event. */
export const useHoverNone = () => useMedia("(hover: none)");
/** True at 640 px and below: the phone layout. */
/** The phone breakpoint; `phone.css` repeats it in its `@media` rule, so change both together. */
export const phoneQuery = "(max-width: 640px)";
export const usePhone = () => useMedia(phoneQuery);
/** True below 640 px, where a menu becomes a sheet. */
export const useNarrow = () => useMedia("(max-width: 40rem)");

/**
 * On a hover device it renders `children`, the hover cluster.
 * On a touch device it renders one ⋯ button (a 44 px target) that opens a Menu, or a Sheet below 640 px, listing the same
 * actions; every item calls `onSelect` with its id.
 */
export function OverflowActions(props: OverflowActionsProps) {
  return <OverflowActionsView {...props} touch={useHoverNone()} narrow={useNarrow()} />;
}

export interface OverflowActionsProps {label: string; items: MenuItem[]; onSelect: (id: string) => void; children?: ReactNode; className?: string; triggerRef?: Ref<HTMLButtonElement>}

/** The same, with the device facts given: the hook above reads them from the media queries. */
export function OverflowActionsView({label, items, onSelect, children, className, triggerRef, touch, narrow}: OverflowActionsProps & {touch: boolean; narrow: boolean}) {
  const [sheet, setSheet] = useState(false);
  const base = useId();
  // The action runs after the menu or sheet has closed and given focus back: an action that moves focus on (Reply goes to the
  // composer) must not have it taken again by the close, and a modal sheet makes the page behind it inert until it is gone.
  const afterClose = (id: string) => requestAnimationFrame(() => requestAnimationFrame(() => onSelect(id)));
  if (!touch) return <>{children}</>;
  const trigger = <IconButton ref={triggerRef} icon="more" label={label} variant="ghost" className={`ui-overflow-trigger${className ? ` ${className}` : ""}`} />;
  if (!narrow) return <Menu trigger={trigger} items={items} onSelect={afterClose} />;
  return <>
    <IconButton ref={triggerRef} icon="more" label={label} variant="ghost" className={`ui-overflow-trigger${className ? ` ${className}` : ""}`} aria-haspopup="dialog" onClick={() => setSheet(true)} />
    <Presence>{sheet && <Sheet title={label} onClose={() => setSheet(false)}>
      <ul className="ui-sheet-actions">{items.map((item) => <li key={item.id}>
        <Button variant="ghost" className="ui-sheet-action" disabled={item.disabled} aria-disabled={item.unavailable || undefined} data-destructive={item.destructive || undefined}
          aria-describedby={item.description ? `${base}-${item.id}` : undefined}
          onClick={() => { setSheet(false); afterClose(item.id); }}>{item.icon && (item.iconPressed ? <span className="bookmark-selected"><Icon name={item.icon} /></span> : <Icon name={item.icon} />)}<span>{item.label}</span>
          {item.description && <span id={`${base}-${item.id}`} className="visually-hidden" aria-hidden="true">{item.description}</span>}</Button>
      </li>)}</ul>
    </Sheet>}</Presence>
  </>;
}
