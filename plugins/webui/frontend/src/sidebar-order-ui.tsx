import {useCallback, useEffect, useId, useRef, useState} from "react";
import {Icon, IconButton} from "./icons";
import type {MenuOrder} from "./member-menu";
import {effectiveOrder, moveAnnouncement, moveTo, refreshOnFocus, type OrderKind, type SidebarNotice, type SidebarOrder, type SidebarOrderStore} from "./sidebar-order";
import {Button, OverflowActions} from "./ui";
import {t, useT} from "./i18n";

import {say, type Text} from "./words";
/** The owner's saved order and its notices, read on load, after this browser's own save and when the window gains focus. */
export function useSidebarOrder(store: SidebarOrderStore | undefined, enabled: boolean): {order: SidebarOrder; busy: boolean; notice?: SidebarNotice; announcement?: Text} {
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
  /** Changes exactly when what the functions below read changes (the order shown, a drag in progress, a move being saved): a row that compares it can skip a render. */
  key: string;
  /** Rows in the order shown. */
  sorted: <T extends {id: string}>(items: T[]) => T[];
  rowProps: (id: string) => React.HTMLAttributes<HTMLLIElement> & {"data-order-id": string; "data-dragging"?: boolean};
  /** A row that is dragged by itself, without a handle (AT-335 MR-4); `enabled` is false on a device that can't hover or while a move is saved. */
  rowDragProps?: (id: string, enabled: boolean) => React.HTMLAttributes<HTMLLIElement> & {draggable: boolean};
  handleProps: (id: string) => React.HTMLAttributes<HTMLButtonElement> & {draggable: boolean};
  /** `opener` finds the row's menu button, which gets focus back after a menu move. */
  menuOrder: (id: string, opener?: () => HTMLElement | null | undefined) => MenuOrder;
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
  // The label is read when a move is announced, not when the row last rendered: a row skips renders while nothing it shows changes
  // (AT-399), so a renamed neighbour must not be announced under its old name. Hence `Reorder.key` does not include it.
  const labelRef = useRef(label);
  labelRef.current = label;
  const labelOf = useCallback((id: string) => labelRef.current(id), []);
  const [dragging, setDragging] = useState<string>();
  const [presentation, setPresentation] = useState<string[]>();
  const drag = useRef<DragSession | undefined>(undefined);
  const focus = useRef<{element: HTMLElement; from: string; at: number} | null>(null);
  useEffect(() => {
    const pending = focus.current;
    // A reordered row is moved in the document, which drops focus; give it back once the new order is shown. A move that was
    // refused leaves the order alone, and its claim lapses.
    if (!pending) return;
    if (performance.now() - pending.at > 5000) { focus.current = null; return; }
    if (pending.from === shown.join("\n")) return;
    focus.current = null;
    if (pending.element.isConnected && document.activeElement !== pending.element) pending.element.focus();
  });
  const place = useCallback((id: string, index: number) => {
    if (!store || busy) return;
    const next = moveTo(shown, id, index);
    if (next === shown) return;
    focus.current = typeof document !== "undefined" && document.activeElement instanceof HTMLElement ? {element: document.activeElement, from: shown.join("\n"), at: performance.now()} : null;
    void store.save(kind, next, moveAnnouncement(next, id, labelOf));
  }, [store, busy, shown, kind, labelOf]);
  const step = (id: string, delta: number) => place(id, shown.indexOf(id) + delta);
  const rows = (element: HTMLElement): DragRow[] => Array.from(element.parentElement?.querySelectorAll<HTMLElement>("[data-order-id]") ?? []).map((row) => {
    const box = row.getBoundingClientRect(); return {id: row.dataset.orderId!, top: box.top, bottom: box.bottom};
  });
  const present = (next: string[], before: DragRow[], container: HTMLElement) => {
    setPresentation(next);
    if (typeof window === "undefined" || document.documentElement.dataset.motion === "off") return;
    requestAnimationFrame(() => requestAnimationFrame(() => {
      for (const prior of before) {
        if (prior.id === drag.current?.id) continue;
        const element = container.querySelector<HTMLElement>(`[data-order-id="${CSS.escape(prior.id)}"]`); const now = element?.getBoundingClientRect();
        if (element && now && Math.abs(prior.top - now.top) > .5) element.animate([{transform: `translateY(${prior.top - now.top}px)`}, {transform: "translateY(0)"}], {duration: document.documentElement.dataset.motion === "fast" ? 60 : 120, easing: "ease-out"});
      }
    }));
  };
  const press = useRef<{y: number; moved: number; control: boolean} | undefined>(undefined);
  const start = (id: string) => { drag.current = new DragSession(id, shown); setPresentation([...shown]); setDragging(id); };
  const cancel = useCallback(() => { drag.current = undefined; setDragging(undefined); setPresentation(undefined); }, []);
  const commit = useCallback((valid: boolean) => {
    const session = drag.current; const next = session?.finish(valid); cancel();
    if (!next || !store || busy || !session) return;
    void store.save(kind, next, moveAnnouncement(next, session.id, labelOf));
  }, [store, busy, kind, labelOf, cancel]);
  useEffect(() => {
    if (!dragging) return;
    const escape = (event: KeyboardEvent) => { if (event.key === "Escape") { event.preventDefault(); cancel(); } };
    window.addEventListener("keydown", escape, true); return () => window.removeEventListener("keydown", escape, true);
  }, [dragging, cancel]);
  return {
    key: [kind, dragging ?? "", (presentation ?? saved).join("\n"), shown.join("\n"), busy].join("|"),
    sorted: (items) => effectiveOrder(items, presentation ?? saved),
    rowProps: (id) => ({
      "data-order-id": id,
      "data-dragging": dragging === id || undefined,
      onKeyDownCapture: (event) => {
        if (event.altKey && !event.ctrlKey && !event.metaKey && (event.key === "ArrowUp" || event.key === "ArrowDown")) { event.preventDefault(); event.stopPropagation(); step(id, event.key === "ArrowUp" ? -1 : 1); }
      },
      onDragOver: (event) => {
        if (!drag.current) return; event.preventDefault(); const container = event.currentTarget.parentElement; if (!container) return; const before = rows(event.currentTarget); present(drag.current.move(event.clientY, before), before, container);
      },
      onDrop: (event) => {
        if (!drag.current) return; event.preventDefault(); commit(true);
      }
    }),
    rowDragProps: (id, enabled) => ({
      draggable: enabled,
      onPointerMove: (event) => { if (press.current && event.buttons) press.current.moved = Math.max(press.current.moved, Math.abs(event.clientY - press.current.y)); },
      onPointerDown: (event) => { press.current = {y: event.clientY, moved: 0, control: Boolean((event.target as Element).closest(".member-actions, .person-head button, .person-head a, .person-head [role=button]"))}; },
      onDragStart: (event) => {
        const from = press.current;
        // A press on a control, or a move that is not at least 4 px vertical, is not a row drag.
        if (!enabled || !from || from.control || from.moved < 4) { event.preventDefault(); return; }
        start(id); event.dataTransfer.effectAllowed = "move"; event.dataTransfer.setData("text/plain", labelOf(id));
      },
      onDragEnd: () => { if (drag.current) cancel(); }
    }),
    handleProps: (id) => ({
      draggable: !busy,
      onDragStart: (event) => { start(id); event.dataTransfer.effectAllowed = "move"; event.dataTransfer.setData("text/plain", labelOf(id)); },
      onDragEnd: () => { if (drag.current) cancel(); }
    }),
    menuOrder: (id, opener) => {
      const at = shown.indexOf(id);
      // A move chosen in a row's menu returns focus to that row's ⋯ once the row has been moved.
      const move = (delta: number) => { step(id, delta); const button = opener?.(); if (button) focus.current = {element: button, from: shown.join("\n"), at: performance.now()}; };
      return {up: () => move(-1), down: () => move(1),
        upUnavailable: busy ? t("order.saving") : at <= 0 ? t("order.first") : undefined,
        downUnavailable: busy ? t("order.saving") : at < 0 || at >= shown.length - 1 ? t("order.last") : undefined};
    }
  };
}

/** The handle that appears on hover or focus; the whole row also answers to Alt+↑ / Alt+↓. */
export function DragHandle({label, busy, ...rest}: {label: string; busy: boolean} & React.HTMLAttributes<HTMLButtonElement> & {draggable: boolean}) {
  const t = useT();
  return <IconButton className="drag-handle" icon="grip" label={t("order.drag", {name: label})} tabIndex={-1} aria-keyshortcuts="Alt+ArrowUp Alt+ArrowDown" aria-disabled={busy || undefined}
    data-tooltip={t("order.dragHint")} {...rest} />;
}

/**
 * The reorder controls of one list row (contract UI-4 §4). With a pointer, the row shows its drag handle on hover or focus.
 * On touch there is no handle: one ⋯ button offers Move up and Move down, which do what a drag does. A move that cannot be
 * made at the end of the list stays in the menu and says why when chosen.
 */
/** The two touch menu entries for one row; a move that cannot be made stays listed and flagged. */
export function reorderItems(order: MenuOrder) {
  return [{id: "up", label: t("order.up"), icon: "up" as const, unavailable: Boolean(order.upUnavailable)}, {id: "down", label: t("order.down"), icon: "down" as const, unavailable: Boolean(order.downUnavailable)}];
}

/** Runs the chosen move, or returns the reason it cannot be made. */
export function chooseMove(order: MenuOrder, id: string): string | undefined {
  const reason = id === "up" ? order.upUnavailable : order.downUnavailable;
  if (reason) return reason;
  (id === "up" ? order.up : order.down)();
  return undefined;
}

export function ReorderActions({label, order, children}: {label: string; order: MenuOrder; children: React.ReactNode}) {
  const t = useT();
  const [explain, setExplain] = useState<string>();
  const items = reorderItems(order);
  const choose = (id: string) => setExplain(chooseMove(order, id));
  return <>
    <OverflowActions label={t("order.reorder", {name: label})} items={items} onSelect={choose} className="reorder-overflow">{children}</OverflowActions>
    {explain && <p role="alert" className="position-explain"><span>{explain}</span><IconButton icon="close" label={t("order.dismiss")} onClick={() => setExplain(undefined)} /></p>}
  </>;
}

/** A dismissible notice for a failed or conflicting move. */
export function OrderNotice({notice, kind, dismiss}: {notice?: SidebarNotice; kind: OrderKind; dismiss: () => void}) {
  const t = useT();
  if (!notice || notice.kind !== kind) return null;
  return <p role="alert" className="order-notice"><span>{say(notice.text)}</span><IconButton icon="close" label={t("order.dismiss")} onClick={dismiss} /></p>;
}
