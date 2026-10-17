import {useCallback, useEffect, useId, useRef, useState} from "react";
import {useDismissOnOutside} from "./dismiss";
import {IconButton} from "./icons";
import {useFloatingRow, type MenuOrder} from "./member-menu";
import "./sidebar-order.css";
import {dropIndex, effectiveOrder, moveAnnouncement, moveTo, refreshOnFocus, type OrderKind, type SidebarNotice, type SidebarOrder, type SidebarOrderStore} from "./sidebar-order";

/** The owner's saved order and its notices, read on load, after this browser's own save and when the window gains focus. */
export function useSidebarOrder(store: SidebarOrderStore | undefined, enabled: boolean): {order: SidebarOrder; busy: boolean; notice?: SidebarNotice; announcement?: string} {
  const [, setVersion] = useState(0);
  useEffect(() => {
    if (!store) return;
    const unsubscribe = store.subscribe(() => setVersion((value) => value + 1));
    return unsubscribe;
  }, [store]);
  useEffect(() => {
    if (!store || !enabled) return;
    void store.load();
    return refreshOnFocus(store, window);
  }, [store, enabled]);
  return {order: store?.current() ?? {revision: 0, channels: [], members: []}, busy: store?.busy() ?? false, notice: store?.notice(), announcement: store?.announcement()};
}

export interface Reorder {
  /** Rows in the order shown. */
  sorted: <T extends {id: string}>(items: T[]) => T[];
  rowProps: (id: string) => React.HTMLAttributes<HTMLLIElement> & {"data-order-id": string; "data-drop"?: "before" | "after"};
  handleProps: (id: string) => React.HTMLAttributes<HTMLButtonElement> & {draggable: boolean};
  menuOrder: (id: string) => MenuOrder;
}

/**
 * Drag, menu and Alt+↑/↓ moves for one list. `shown` is the list as it is
 * displayed now (the effective order of the items that exist); a move saves
 * that list reordered, so IDs that no longer exist drop out on the next save.
 */
export function useReorder(kind: OrderKind, store: SidebarOrderStore | undefined, saved: string[], shown: string[], busy: boolean, label: (id: string) => string): Reorder {
  const [dragging, setDragging] = useState<string>();
  const [over, setOver] = useState<{id: string; after: boolean}>();
  const focus = useRef<HTMLElement | null>(null);
  useEffect(() => {
    const element = focus.current;
    focus.current = null;
    // A reordered row is moved in the document, which drops focus; give it back.
    if (element?.isConnected && document.activeElement !== element) element.focus();
  });
  const place = useCallback((id: string, index: number) => {
    if (!store || busy) return;
    const next = moveTo(shown, id, index);
    if (next === shown) return;
    focus.current = typeof document !== "undefined" && document.activeElement instanceof HTMLElement ? document.activeElement : null;
    void store.save(kind, next, moveAnnouncement(next, id, label));
  }, [store, busy, shown, kind, label]);
  const step = (id: string, delta: number) => place(id, shown.indexOf(id) + delta);
  return {
    sorted: (items) => effectiveOrder(items, saved),
    rowProps: (id) => ({
      "data-order-id": id,
      "data-drop": over?.id === id && dragging !== id ? (over.after ? "after" : "before") : undefined,
      onKeyDown: (event) => {
        if (event.altKey && !event.ctrlKey && !event.metaKey && (event.key === "ArrowUp" || event.key === "ArrowDown")) { event.preventDefault(); step(id, event.key === "ArrowUp" ? -1 : 1); }
      },
      onDragOver: (event) => {
        if (!dragging) return;
        event.preventDefault();
        const box = event.currentTarget.getBoundingClientRect();
        setOver({id, after: event.clientY > box.top + box.height / 2});
      },
      onDrop: (event) => {
        if (!dragging) return;
        event.preventDefault();
        const target = shown.indexOf(id), from = shown.indexOf(dragging);
        // The position in the list once the dragged row is lifted out: before or after the target.
        if (target >= 0 && from >= 0) place(dragging, dropIndex(from, target, Boolean(over?.after)));
        setDragging(undefined); setOver(undefined);
      }
    }),
    handleProps: (id) => ({
      draggable: !busy,
      onDragStart: (event) => { setDragging(id); event.dataTransfer.effectAllowed = "move"; event.dataTransfer.setData("text/plain", label(id)); },
      onDragEnd: () => { setDragging(undefined); setOver(undefined); }
    }),
    menuOrder: (id) => {
      const at = shown.indexOf(id);
      return {up: () => step(id, -1), down: () => step(id, 1),
        upUnavailable: busy ? "A move is being saved." : at <= 0 ? "It is already first." : undefined,
        downUnavailable: busy ? "A move is being saved." : at < 0 || at >= shown.length - 1 ? "It is already last." : undefined};
    }
  };
}

/** The handle that appears on hover or focus; the whole row also answers to Alt+↑ / Alt+↓. */
export function DragHandle({label, busy, ...rest}: {label: string; busy: boolean} & React.HTMLAttributes<HTMLButtonElement> & {draggable: boolean}) {
  return <IconButton className="drag-handle" icon="grip" label={`Drag ${label} to reorder`} aria-keyshortcuts="Alt+ArrowUp Alt+ArrowDown" aria-disabled={busy || undefined}
    data-tooltip="Drag to reorder, or press Alt+↑ / Alt+↓" {...rest} />;
}

/** A channel row's Move up / Move down, in a small menu like a member's. */
export function OrderMenu({label, order}: {label: string; order: MenuOrder}) {
  const [open, setOpen] = useState(false);
  const [explain, setExplain] = useState<string>();
  const id = useId();
  const container = useRef<HTMLDivElement>(null);
  const opener = useRef<HTMLButtonElement>(null);
  const row = useRef<HTMLDivElement>(null);
  const close = useCallback(() => setOpen(false), []);
  useDismissOnOutside(open, container, close, opener);
  useFloatingRow(open, row, opener);
  const choose = (run: () => void, unavailable?: string) => { setOpen(false); if (unavailable) setExplain(unavailable); else run(); };
  return <div className="order-menu" ref={container}>
    <IconButton buttonRef={opener} className="order-menu-button" icon="more" label={`Reorder ${label}`} aria-expanded={open} aria-controls={id} onClick={() => setOpen(!open)} />
    <div id={id} ref={row} popover="manual" className="member-action-row" hidden={!open}>
      <IconButton icon="up" label="Move up" aria-disabled={Boolean(order.upUnavailable)} onClick={() => choose(order.up, order.upUnavailable)} />
      <IconButton icon="down" label="Move down" aria-disabled={Boolean(order.downUnavailable)} onClick={() => choose(order.down, order.downUnavailable)} />
    </div>
    {explain && <p role="alert" className="order-explain"><span>{explain}</span><IconButton icon="close" label="Dismiss" onClick={() => setExplain(undefined)} /></p>}
  </div>;
}

/** A dismissible notice for a failed or conflicting move. */
export function OrderNotice({notice, kind, dismiss}: {notice?: SidebarNotice; kind: OrderKind; dismiss: () => void}) {
  if (!notice || notice.kind !== kind) return null;
  return <p role="alert" className="order-notice"><span>{notice.text}</span><IconButton icon="close" label="Dismiss" onClick={dismiss} /></p>;
}
