import {useEffect, useRef} from "react";
import {openModalSelector} from "./ui/modal";

/** One message row of the window, as the scroller shows it. `top` is the row's top edge in the same units as `scrollerTop`. */
export interface ReadRow { id: string; top: number; unread: boolean }

export interface ReadView {
  rows: ReadRow[];
  scrollerTop: number;
  /** The window reaches the channel's latest message (MB-11). */
  reachesLatest: boolean;
  /** The scroller is at its bottom (MB-10), which includes a channel that doesn't overflow. */
  atBottom: boolean;
}

/**
 * R-1 and R-2: the unread messages that are read now, in window order. A message whose top edge is above the scroller's
 * top edge has been scrolled past; at the bottom of a window that reaches the latest, everything is read. Folded messages
 * are rows like any other, and there is no dwell time.
 */
export function readDue(view: ReadView): string[] {
  const everything = view.reachesLatest && view.atBottom;
  return view.rows.filter(row => row.unread && (everything || row.top < view.scrollerTop)).map(row => row.id);
}

/**
 * R-6: whether reading is held for the opening. Held before the channel's entry is captured; while a jump to its first unread runs;
 * and from a late capture until that jump has started (unless the person scrolled first). Never held after the open is over: R-1 and R-2
 * then apply as written, including to a channel that doesn't overflow.
 */
export function openingHold(state: {captured: boolean; jumping: boolean; entryPending: boolean; scrolled: boolean; jumpStarted: boolean}): boolean {
  if (!state.captured || state.jumping) return true;
  return state.entryPending && !state.scrolled && !state.jumpStarted;
}

/**
 * R-6: whether the first-unread open applies to the channel. `intent` is how the channel was entered: undefined for the first load, the
 * channel's ID when the person opened it (sidebar, badge, bar, Next unread, `N`), null for a targeted open (For you, search, a reply quote, a
 * notification), a restoration or a personal view, which never open at the first unread.
 */
export function opensAtFirstUnread(intent: string | null | undefined, channelID: string): boolean {
  return intent === undefined || intent === channelID;
}

/** R-6: whether the late-capture open to the first unread starts now: once per entry, never after the person scrolled, never for a non-entry. */
export function firstUnreadOpenDue(state: {entryPending: boolean; opensAtFirstUnread: boolean; scrolled: boolean; started: boolean}): boolean {
  return state.entryPending && state.opensAtFirstUnread && !state.scrolled && !state.started;
}

/**
 * Whether a pointer press on the scroller is a person's scroll: only on its own scrollbar, never on a message, a link or a button inside it.
 */
export function pointerScrolls(event: {target: unknown; currentTarget: unknown; offsetX: number}, clientWidth: number): boolean {
  return event.target === event.currentTarget && event.offsetX >= clientWidth;
}

const scrollKeys = ["ArrowUp", "ArrowDown", "PageUp", "PageDown", "Home", "End"];
/** Whether a key press is a person's scroll: a scroll key outside a field, and Space only when the scroller itself holds focus. */
export function keyScrolls(event: {key: string; target: unknown; currentTarget: unknown}, inField: boolean): boolean {
  if (inField) return false;
  return event.key === " " ? event.target === event.currentTarget : scrollKeys.includes(event.key);
}

/** What the model needs from the browser; injected so the logic runs without a DOM. */
export interface ReadEnv {
  /** Visible, focused, and no modal dialog open (R-3). */
  attending(): boolean;
  /** The `Mark messages as read on scroll` setting (R-5). */
  enabled(): boolean;
  /** The channel's unread entry is captured and the opening is over: reading may begin (R-6). */
  ready(): boolean;
  view(): ReadView | undefined;
  nextFrame(callback: () => void): unknown;
  cancelFrame(handle: unknown): void;
}

/**
 * The read-on-scroll model for one channel view (R-1 to R-5). `check` is called after every scroll and every change to the
 * window; the work runs at most once per animation frame. A message is handed on once, until the room no longer lists it unread.
 */
export class ReadOnScroll {
  private frame: unknown;
  private readonly handed = new Set<string>();
  private disposed = false;

  constructor(private readonly env: ReadEnv, private readonly flush: (ids: string[]) => void) {}

  check(): void {
    if (this.disposed || this.frame !== undefined) return;
    this.frame = this.env.nextFrame(() => { this.frame = undefined; this.run(); });
  }

  /** The tab is attended again: R-1 and R-2 are checked at once (R-3). */
  attend(): void { if (!this.disposed) this.run(); }

  dispose(): void {
    this.disposed = true;
    if (this.frame !== undefined) this.env.cancelFrame(this.frame);
    this.frame = undefined;
    this.handed.clear();
  }

  private run(): void {
    if (this.disposed || !this.env.enabled() || !this.env.ready() || !this.env.attending()) return;
    const view = this.env.view();
    if (!view) return;
    const unread = new Set(view.rows.filter(row => row.unread).map(row => row.id));
    for (const id of this.handed) if (!unread.has(id)) this.handed.delete(id);
    const ids = readDue(view).filter(id => !this.handed.has(id));
    if (ids.length === 0) return;
    for (const id of ids) this.handed.add(id);
    this.flush(ids);
  }
}

/** The bottom slack of MB-10, in CSS pixels. */
export const bottomSlack = 48;

export const documentAttending = (): boolean =>
  document.visibilityState === "visible" && document.hasFocus() && !document.querySelector(`${openModalSelector}, [aria-modal='true']`);

/**
 * One model per channel view: created with the scroller, replaced when the channel changes, never in a cross view.
 * `reachesLatest` is false while newer messages remain unloaded.
 */
export function useReadOnScroll(options: {scroller: React.RefObject<HTMLElement | null>; active: boolean; enabled: boolean; ready?: () => boolean; channelID: string | undefined;
  reachesLatest: boolean; virtualRows?: (root: HTMLElement) => {ids: string[]; crossed: number}; isUnread: (id: string) => boolean; onSeen: (ids: string[]) => void; messages: unknown}): {check: () => void} {
  const latest = useRef(options);
  latest.current = options;
  const model = useRef<ReadOnScroll | undefined>(undefined);
  const {active, channelID, scroller} = options;
  useEffect(() => {
    const root = scroller.current;
    if (!active || !root) { model.current = undefined; return; }
    const view = (): ReadView => {
      const box = root.getBoundingClientRect();
      const virtual = latest.current.virtualRows?.(root);
      if (virtual) {
        // The loaded prefix counts as crossed even when it has no mounted DOM.
        const rows = virtual.ids.map((id, index) => ({id, top: index < virtual.crossed ? -1 : 0, unread: latest.current.isUnread(id)}));
        return {rows, scrollerTop: 0, reachesLatest: latest.current.reachesLatest,
          atBottom: root.scrollHeight - root.clientHeight - root.scrollTop <= bottomSlack};
      }
      const rows: ReadRow[] = [];
      for (const element of root.querySelectorAll<HTMLElement>("li[data-message-id]")) {
        const id = element.dataset.messageId!;
        rows.push({id, top: (element.querySelector("article") ?? element).getBoundingClientRect().top, unread: latest.current.isUnread(id)});
      }
      return {rows, scrollerTop: box.top, reachesLatest: latest.current.reachesLatest,
        atBottom: root.scrollHeight - root.clientHeight - root.scrollTop <= bottomSlack};
    };
    const next = new ReadOnScroll({
      attending: documentAttending, enabled: () => latest.current.enabled, ready: () => latest.current.ready?.() ?? true, view,
      nextFrame: callback => window.requestAnimationFrame(callback), cancelFrame: handle => window.cancelAnimationFrame(handle as number),
    }, ids => latest.current.onSeen(ids));
    model.current = next;
    const check = () => next.check();
    const attend = () => next.attend();
    const mutations = new MutationObserver(check);
    mutations.observe(root, {childList: true, subtree: true});
    root.addEventListener("scroll", check, {passive: true});
    window.addEventListener("resize", check);
    document.addEventListener("visibilitychange", attend);
    window.addEventListener("focus", attend);
    // A modal dialog closing (or focus coming back inside the document) makes the tab attended again without a window event (R-3).
    let attended = documentAttending();
    const transition = () => { const now = documentAttending(); if (now && !attended) next.attend(); attended = now; };
    const attendance = new MutationObserver(transition);
    attendance.observe(document.body, {childList: true, subtree: true, attributes: true, attributeFilter: ["open", "data-open", "aria-modal", "inert"]});
    document.addEventListener("focusin", transition);
    next.check();
    return () => {
      root.removeEventListener("scroll", check);
      window.removeEventListener("resize", check);
      document.removeEventListener("visibilitychange", attend);
      window.removeEventListener("focus", attend);
      mutations.disconnect();
      attendance.disconnect();
      document.removeEventListener("focusin", transition);
      next.dispose();
      if (model.current === next) model.current = undefined;
    };
  }, [active, channelID, scroller]);
  // The unread state, the setting or the window's reach changed: check again.
  useEffect(() => { model.current?.check(); }, [options.messages, options.enabled, options.reachesLatest, channelID]);
  return {check: () => model.current?.check()};
}
