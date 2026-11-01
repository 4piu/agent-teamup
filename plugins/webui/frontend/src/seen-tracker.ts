import {useEffect, useRef} from "react";

/** A message is Seen once its end has been in view this long (R-28). The rule, not a setting. */
export const seenDwellMs = 1000;

export interface SeenObserver {
  observe(target: Element): void;
  unobserve(target: Element): void;
  disconnect(): void;
}
export interface SeenEntry { target: Element; isIntersecting: boolean }

/** What the tracker needs from the browser; injected so the logic runs without a DOM. */
export interface SeenEnv {
  observer(callback: (entries: SeenEntry[]) => void): SeenObserver;
  setTimer(callback: () => void, ms: number): unknown;
  clearTimer(handle: unknown): void;
  nextFrame(callback: () => void): unknown;
  cancelFrame(handle: unknown): void;
  /** Visible and focused: the only state in which a dwell counts. */
  attending(): boolean;
}

/**
 * The Seen tracker for one channel view (W5-3). A message end marker that stays inside the scroller for
 * `seenDwellMs` while the tab is visible and focused is Seen; nothing else marks Seen. State: one timer per
 * unread marker in view and the set of markers last reported intersecting. Both are cleared on dispose.
 */
export class SeenTracker {
  private readonly observer: SeenObserver;
  private readonly marker = new Map<string, Element>();
  private readonly byElement = new Map<Element, string>();
  private readonly intersecting = new Set<string>();
  private readonly timers = new Map<string, unknown>();
  /** Fired and handed on; kept out of the watch until the room no longer lists the message as unread. */
  private readonly fired = new Set<string>();
  private batch: string[] = [];
  private frame: unknown;
  private disposed = false;

  constructor(private readonly env: SeenEnv, private readonly flush: (ids: string[]) => void) {
    this.observer = env.observer(entries => this.observed(entries));
  }

  /** Watch exactly these unread markers: new ones start being observed, absent ones stop. */
  sync(markers: Map<string, Element>): void {
    if (this.disposed) return;
    for (const id of this.fired) if (!markers.has(id)) this.fired.delete(id);
    for (const [id, element] of this.marker) {
      if (markers.get(id) === element) continue;
      this.forget(id, element);
    }
    for (const [id, element] of markers) {
      if (this.marker.get(id) === element || this.fired.has(id)) continue;
      const stale = this.marker.get(id);
      if (stale) this.forget(id, stale);
      this.marker.set(id, element);
      this.byElement.set(element, id);
      this.observer.observe(element);
    }
  }

  /** The tab was hidden or lost focus: every dwell starts over. */
  pause(): void {
    for (const handle of this.timers.values()) this.env.clearTimer(handle);
    this.timers.clear();
  }

  /** The tab is visible and focused again: markers in view start a fresh dwell. */
  resume(): void {
    if (this.disposed) return;
    for (const id of this.intersecting) this.start(id);
  }

  dispose(): void {
    this.disposed = true;
    this.pause();
    this.observer.disconnect();
    this.marker.clear(); this.byElement.clear(); this.intersecting.clear(); this.fired.clear(); this.batch = [];
    if (this.frame !== undefined) this.env.cancelFrame(this.frame);
    this.frame = undefined;
  }

  private forget(id: string, element: Element): void {
    this.observer.unobserve(element);
    this.marker.delete(id); this.byElement.delete(element); this.intersecting.delete(id);
    this.cancel(id);
  }

  private observed(entries: SeenEntry[]): void {
    if (this.disposed) return;
    for (const entry of entries) {
      const id = this.byElement.get(entry.target);
      if (id === undefined) continue;
      if (entry.isIntersecting) { this.intersecting.add(id); this.start(id); }
      else { this.intersecting.delete(id); this.cancel(id); }
    }
  }

  private start(id: string): void {
    if (this.timers.has(id) || !this.env.attending()) return;
    this.timers.set(id, this.env.setTimer(() => this.fire(id), seenDwellMs));
  }

  private cancel(id: string): void {
    const handle = this.timers.get(id);
    if (handle === undefined) return;
    this.env.clearTimer(handle);
    this.timers.delete(id);
  }

  private fire(id: string): void {
    this.timers.delete(id);
    const element = this.marker.get(id);
    if (element) this.forget(id, element);
    this.fired.add(id);
    this.batch.push(id);
    if (this.frame === undefined) this.frame = this.env.nextFrame(() => {
      this.frame = undefined;
      const ids = this.batch; this.batch = [];
      if (ids.length > 0) this.flush(ids);
    });
  }
}

const browserEnv = (root: Element): SeenEnv => ({
  observer: callback => new IntersectionObserver(entries => callback(entries.map(entry => ({target: entry.target, isIntersecting: entry.isIntersecting}))), {root, threshold: 0}),
  setTimer: (callback, ms) => window.setTimeout(callback, ms),
  clearTimer: handle => window.clearTimeout(handle as number),
  nextFrame: callback => window.requestAnimationFrame(callback),
  cancelFrame: handle => window.cancelAnimationFrame(handle as number),
  attending: () => document.visibilityState === "visible" && document.hasFocus(),
});

/**
 * One tracker per channel view (W5-3): created with the scroller, replaced when the channel changes, never in a cross view.
 * It re-reads the unread markers whenever the messages change or a marker is added or removed (a folded message expanded).
 */
export function useSeenTracker(options: {scroller: React.RefObject<HTMLElement | null>; enabled: boolean; channelID: string | undefined;
  isUnread: (id: string) => boolean; onSeen: (ids: string[]) => void; messages: unknown}): void {
  const latest = useRef(options);
  latest.current = options;
  const sync = useRef<() => void>(() => undefined);
  const {enabled, channelID, scroller, messages} = options;
  useEffect(() => {
    const root = scroller.current;
    if (!enabled || !root || typeof IntersectionObserver === "undefined") { sync.current = () => undefined; return; }
    const tracker = new SeenTracker(browserEnv(root), ids => latest.current.onSeen(ids));
    const read = () => {
      const markers = new Map<string, Element>();
      for (const element of root.querySelectorAll<HTMLElement>(".seen-marker[data-seen-id]")) {
        const id = element.dataset.seenId!;
        if (latest.current.isUnread(id)) markers.set(id, element);
      }
      tracker.sync(markers);
    };
    sync.current = read;
    read();
    const mutations = new MutationObserver(read);
    mutations.observe(root, {childList: true, subtree: true});
    const hide = () => { if (document.visibilityState === "hidden") tracker.pause(); else if (document.hasFocus()) tracker.resume(); };
    const blur = () => tracker.pause();
    const focus = () => { if (document.visibilityState === "visible") tracker.resume(); };
    document.addEventListener("visibilitychange", hide);
    window.addEventListener("blur", blur);
    window.addEventListener("focus", focus);
    return () => {
      document.removeEventListener("visibilitychange", hide);
      window.removeEventListener("blur", blur);
      window.removeEventListener("focus", focus);
      mutations.disconnect();
      tracker.dispose();
      sync.current = () => undefined;
    };
  }, [enabled, channelID, scroller]);
  // Unread state changes with the messages (a message becomes Seen, new ones arrive).
  useEffect(() => { sync.current(); }, [messages, enabled, channelID]);
}
