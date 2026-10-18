import {useCallback, useEffect, useId, useRef, useState} from "react";
import {useDismissOnOutside} from "./dismiss";
import {IconButton} from "./icons";
import {useFloatingRow, type MenuOrder} from "./member-menu";
import "./sidebar-order.css";
import {effectiveOrder, moveAnnouncement, moveTo, refreshOnFocus, type OrderKind, type SidebarNotice, type SidebarOrder, type SidebarOrderStore} from "./sidebar-order";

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
  rowProps: (id: string) => React.HTMLAttributes<HTMLLIElement> & {"data-order-id": string; "data-dragging"?: boolean};
  handleProps: (id: string) => React.HTMLAttributes<HTMLButtonElement> & {draggable: boolean};
  menuOrder: (id: string) => MenuOrder;
}

export type DragRow = {id: string; top: number; bottom: number};

/** Presentation-only order for one drag. Saving is deliberately owned by the hook's valid-drop path. */
export class DragSession {
  readonly original: string[];
  order: string[];
  constructor(readonly id: string, shown: string[]) { this.original = [...shown]; this.order = [...shown]; }
  move(pointerY: number, rows: DragRow[]): string[] {
    let at = this.order.indexOf(this.id);
    if (at < 0) return this.order;
    const byID = new Map(rows.map((row) => [row.id, row]));
    while (at > 0) {
      const previous = byID.get(this.order[at - 1]);
      if (!previous || pointerY >= (previous.top + previous.bottom) / 2) break;
      [this.order[at - 1], this.order[at]] = [this.order[at], this.order[at - 1]]; at--;
    }
    while (at < this.order.length - 1) {
      const next = byID.get(this.order[at + 1]);
      if (!next || pointerY <= (next.top + next.bottom) / 2) break;
      [this.order[at], this.order[at + 1]] = [this.order[at + 1], this.order[at]]; at++;
    }
    return [...this.order];
  }
  finish(valid: boolean): string[] | undefined { return valid && this.order.some((id, index) => id !== this.original[index]) ? [...this.order] : undefined; }
}

/**
 * Drag, menu and Alt+↑/↓ moves for one list. `shown` is the list as it is
 * displayed now (the effective order of the items that exist); a move saves
 * that list reordered, so IDs that no longer exist drop out on the next save.
 */
export function useReorder(kind: OrderKind, store: SidebarOrderStore | undefined, saved: string[], shown: string[], busy: boolean, label: (id: string) => string): Reorder {
  const [dragging, setDragging] = useState<string>();
  const [presentation, setPresentation] = useState<string[]>();
  const [pointerOffset, setPointerOffset] = useState(0);
  const drag = useRef<DragSession | undefined>(undefined);
  const pointer = useRef<{id: number; startY: number; originTop: number} | undefined>(undefined);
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
  const rows = (element: HTMLElement): DragRow[] => Array.from(element.parentElement?.querySelectorAll<HTMLElement>("[data-order-id]") ?? []).map((row) => {
    const box = row.getBoundingClientRect(); return {id: row.dataset.orderId!, top: box.top, bottom: box.bottom};
  });
  const present = (next: string[], before: DragRow[], container: HTMLElement) => {
    setPresentation(next);
    if (typeof window === "undefined" || window.matchMedia("(prefers-reduced-motion: reduce)").matches) return;
    requestAnimationFrame(() => requestAnimationFrame(() => {
      for (const prior of before) {
        if (prior.id === drag.current?.id) continue;
        const element = container.querySelector<HTMLElement>(`[data-order-id="${CSS.escape(prior.id)}"]`); const now = element?.getBoundingClientRect();
        if (element && now && Math.abs(prior.top - now.top) > .5) element.animate([{transform: `translateY(${prior.top - now.top}px)`}, {transform: "translateY(0)"}], {duration: 120, easing: "ease-out"});
      }
    }));
  };
  const start = (id: string) => { drag.current = new DragSession(id, shown); setPresentation([...shown]); setDragging(id); };
  const cancel = useCallback(() => { drag.current = undefined; pointer.current = undefined; setDragging(undefined); setPresentation(undefined); setPointerOffset(0); }, []);
  const commit = useCallback((valid: boolean) => {
    const session = drag.current; const next = session?.finish(valid); cancel();
    if (!next || !store || busy || !session) return;
    void store.save(kind, next, moveAnnouncement(next, session.id, label));
  }, [store, busy, kind, label, cancel]);
  useEffect(() => {
    if (!dragging) return;
    const escape = (event: KeyboardEvent) => { if (event.key === "Escape") { event.preventDefault(); cancel(); } };
    window.addEventListener("keydown", escape, true); return () => window.removeEventListener("keydown", escape, true);
  }, [dragging, cancel]);
  return {
    sorted: (items) => effectiveOrder(items, presentation ?? saved),
    rowProps: (id) => ({
      "data-order-id": id,
      "data-dragging": dragging === id || undefined,
      style: dragging === id && pointer.current ? {transform: `translateY(${pointerOffset}px)`} : undefined,
      onKeyDown: (event) => {
        if (event.altKey && !event.ctrlKey && !event.metaKey && (event.key === "ArrowUp" || event.key === "ArrowDown")) { event.preventDefault(); step(id, event.key === "ArrowUp" ? -1 : 1); }
      },
      onDragOver: (event) => {
        if (!drag.current) return; event.preventDefault(); const container = event.currentTarget.parentElement; if (!container) return; const before = rows(event.currentTarget); present(drag.current.move(event.clientY, before), before, container);
      },
      onDrop: (event) => {
        if (!drag.current) return; event.preventDefault(); commit(true);
      }
    }),
    handleProps: (id) => ({
      draggable: !busy,
      onDragStart: (event) => { start(id); event.dataTransfer.effectAllowed = "move"; event.dataTransfer.setData("text/plain", label(id)); },
      onDragEnd: () => { if (drag.current) cancel(); },
      onPointerDown: (event) => {
        if (busy || event.pointerType !== "touch") return;
        const row = event.currentTarget.closest<HTMLElement>("[data-order-id]"); if (!row) return;
        start(id); pointer.current = {id: event.pointerId, startY: event.clientY, originTop: row.getBoundingClientRect().top}; event.currentTarget.setPointerCapture(event.pointerId);
      },
      onPointerMove: (event) => {
        if (!pointer.current || pointer.current.id !== event.pointerId || !drag.current) return;
        const row = event.currentTarget.closest<HTMLElement>("[data-order-id]"); if (!row) return;
        const current = row.getBoundingClientRect(); const baseTop = current.top - pointerOffset;
        setPointerOffset(event.clientY - pointer.current.startY + pointer.current.originTop - baseTop);
        const container = row.parentElement; if (!container) return; const before = rows(row); present(drag.current.move(event.clientY, before), before, container);
      },
      onPointerUp: (event) => {
        if (!pointer.current || pointer.current.id !== event.pointerId) return;
        const row = event.currentTarget.closest<HTMLElement>("[data-order-id]"); const list = row?.parentElement?.getBoundingClientRect();
        const valid = Boolean(list && event.clientX >= list.left && event.clientX <= list.right && event.clientY >= list.top && event.clientY <= list.bottom);
        pointer.current = undefined; commit(valid); if (event.currentTarget.hasPointerCapture(event.pointerId)) event.currentTarget.releasePointerCapture(event.pointerId);
      },
      onPointerCancel: () => cancel(),
      onLostPointerCapture: () => { if (pointer.current) cancel(); }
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
  return <IconButton className="drag-handle" icon="grip" label={`Drag ${label} to reorder`} tabIndex={-1} aria-keyshortcuts="Alt+ArrowUp Alt+ArrowDown" aria-disabled={busy || undefined}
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
    <IconButton buttonRef={opener} className="order-menu-button" icon="more" label={`Reorder ${label}`} tabIndex={-1} aria-expanded={open} aria-controls={id} onClick={() => setOpen(!open)} />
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
