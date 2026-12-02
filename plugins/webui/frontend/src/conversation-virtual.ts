import {observeElementRect, useVirtualizer} from "@tanstack/react-virtual";
import {flushSync} from "react-dom";
import {useCallback, useLayoutEffect, useMemo, useReducer, useRef, useState, type FocusEvent, type RefObject} from "react";
import type {Message} from "./types";

const estimatedHeight = 120;
const overscan = 5;

/** A fold commit changes the row before its control can be scrolled into view. */
export const measureUnfoldEvent = "teamup-measure-unfold";

/** The library's range differs from the one on screen, so a scroll has moved rows that are not yet committed (AT-440). */
export function rangeNeedsCommit(range: {startIndex: number; endIndex: number} | null | undefined,
  shown: {startIndex: number; endIndex: number} | null): boolean {
  return Boolean(range) && (!shown || shown.startIndex !== range!.startIndex || shown.endIndex !== range!.endIndex);
}

/** Count the fully crossed prefix and include the first row only after its article crosses the fold. */
export function readPrefix(index: number | undefined, articleTop: number | undefined, viewportTop: number): number {
  return index === undefined ? 0 : index + Number(articleTop !== undefined && articleTop < viewportTop);
}

export function useConversationVirtual(messages: readonly Message[], scroller: RefObject<HTMLElement | null>,
  enabled: boolean, hasOlderControl: boolean, unreadID?: string) {
  const list = useRef<HTMLOListElement | null>(null);
  const [scrollMargin, setScrollMargin] = useState(0);
  const indexByID = useMemo(() => new Map(messages.map((message, index) => [message.id, index])), [messages]);
  const getItemKey = useCallback((index: number) => messages[index].id, [messages]);
  const virtualizer = useVirtualizer<HTMLElement, HTMLLIElement>({
    count: messages.length,
    getScrollElement: () => scroller.current,
    getItemKey,
    estimateSize: () => estimatedHeight,
    overscan,
    // Retain measured heights while a cross-view temporarily unmounts the list.
    enabled: messages.length > 0,
    scrollMargin,
    // Until the viewport is measured, render its leading row and overscan.
    initialRect: {width: 0, height: 1},
    observeElementRect: (instance, update) =>
      observeElementRect(instance, rect => update({...rect, height: Math.max(1, rect.height)})),
    measureElement: (node, entry) =>
      entry?.borderBoxSize?.[0]?.blockSize || node.getBoundingClientRect().height || estimatedHeight,
    // Resolve a retained key against the new window before selecting the mounted range.
    anchorTo: "end",
    // The conversation follows the latest itself. The library's end-size
    // correction would also follow when the latest row is unfolded in place.
    scrollEndThreshold: -1,
    directDomUpdates: true,
    directDomUpdatesMode: "position",
  });
  virtualizer.shouldAdjustScrollPositionOnItemSizeChange = (item, _delta, instance) =>
    item.end <= (instance.scrollElement?.scrollTop ?? 0);

  useLayoutEffect(() => {
    const root = scroller.current;
    if (!enabled || !root) return;
    const measureUnfold = (event: Event) => {
      const row = (event.target as HTMLElement).closest<HTMLLIElement>("li[data-index]");
      if (!row) return;
      virtualizer.resizeItem(Number(row.dataset.index), row.getBoundingClientRect().height);
    };
    root.addEventListener(measureUnfoldEvent, measureUnfold);
    return () => root.removeEventListener(measureUnfoldEvent, measureUnfold);
  }, [enabled, scroller, virtualizer]);

  // A scroll the page did not make (a Tab reveal, a scrollbar drag, a find-in-page jump) moves the library's range in the scroll event, but its
  // own re-render is a scheduled task that runs after the frame has painted: the pane shows the rows of the old range until then (AT-440).
  // Commit the new range in the frame's rendering steps, before the paint. Only a range that differs from the one on screen is committed.
  const [, commitRange] = useReducer((count: number) => count + 1, 0);
  const shownRange = useRef<{startIndex: number; endIndex: number} | null>(null);
  useLayoutEffect(() => { shownRange.current = virtualizer.range ? {startIndex: virtualizer.range.startIndex, endIndex: virtualizer.range.endIndex} : null; });
  useLayoutEffect(() => {
    const root = scroller.current;
    if (!enabled || !root) return;
    let frame = 0;
    const onScroll = () => {
      if (frame) return;
      frame = requestAnimationFrame(() => {
        frame = 0;
        const range = virtualizer.range, shown = shownRange.current;
        if (rangeNeedsCommit(range, shown)) flushSync(commitRange);
      });
    };
    root.addEventListener("scroll", onScroll, {passive: true});
    return () => { root.removeEventListener("scroll", onScroll); if (frame) cancelAnimationFrame(frame); };
  }, [enabled, scroller, virtualizer]);

  const setList = useCallback((element: HTMLOListElement | null) => {
    list.current = element;
    virtualizer.containerRef(element);
  }, [virtualizer]);

  // The older-page control and list margin are inside the same scrollport.
  useLayoutEffect(() => {
    const root = scroller.current;
    const element = list.current;
    if (!enabled || !root || !element) return;
    const measure = () => {
      setScrollMargin(element.getBoundingClientRect().top - root.getBoundingClientRect().top + root.scrollTop - root.clientTop);
    };
    measure();
    if (typeof ResizeObserver === "undefined") return;
    const observer = new ResizeObserver(measure);
    observer.observe(root);
    for (let sibling = element.previousElementSibling; sibling; sibling = sibling.previousElementSibling) observer.observe(sibling);
    return () => observer.disconnect();
  }, [scroller, enabled, hasOlderControl]);

  const committed = useRef({messages, indexByID, unreadID});
  // The library keeps a jump (`scrollToIndex`) settling for a few frames, by index. A window change in that time (older rows prepended)
  // would make the index name another message and the settling would move the reader off the message held in place.
  const jump = useRef<{id: string; index: number}>(undefined);
  useLayoutEffect(() => {
    const before = committed.current;
    committed.current = {messages, indexByID, unreadID};
    if (before.messages === messages && before.unreadID === unreadID) return;
    if (jump.current && indexByID.get(jump.current.id) !== jump.current.index) {
      virtualizer.cancelScroll();
      jump.current = undefined;
    }
    for (const [id] of virtualizer.itemSizeCache) {
      if (typeof id !== "string") continue;
      const index = indexByID.get(id);
      if (index === undefined) {
        virtualizer.itemSizeCache.delete(id);
        continue;
      }
      const previousIndex = before.indexByID.get(id);
      const changed = previousIndex === undefined || before.messages[previousIndex] !== messages[index] ||
        before.messages[previousIndex - 1]?.id !== messages[index - 1]?.id ||
        (before.unreadID === id) !== (unreadID === id) ||
        (previousIndex === before.messages.length - 1) !== (index === messages.length - 1);
      if (!changed) continue;
      const row = virtualizer.elementsCache.get(id);
      const height = row?.isConnected ? row.getBoundingClientRect().height : 0;
      if (height) virtualizer.resizeItem(index, height);
    }
  }, [messages, indexByID, unreadID, virtualizer]);

  // Async navigation may have started before the controller published this window.
  const scrollToMessage = (id: string, align: "start" | "center", requestedIndex?: number): number | undefined => {
    const index = committed.current.indexByID.get(id);
    if (index === undefined || index === requestedIndex || !virtualizer.scrollElement) return undefined;
    jump.current = {id, index};
    virtualizer.scrollToIndex(index, {align});
    return index;
  };
  // The jump has landed (its row is placed): stop the library's settling and forget the target, so a later prepend cancels nothing.
  const endJump = () => {
    jump.current = undefined;
    virtualizer.cancelScroll();
  };
  // The page wrote the scroll position itself, by `delta`. The library learns an offset only from the scroll event, which is not delivered
  // yet, so its next measurement correction would start from the offset before that write and undo it (MB-11b(2)). Move its layout position
  // by the same amount.
  const followPageScroll = (delta: number) => { if (virtualizer.scrollOffset !== null) virtualizer.scrollOffset += delta; };
  // Resolves when the list can set the scroll position again. While the person's own gesture moves the view (a wheel or touch momentum,
  // WebKit only) the library holds its corrections back and paints them a frame later; a page added then would be placed by the page and the
  // library on two different views (MB-11b(2)). Resolves at once when no gesture holds the list; otherwise in the same task in which the
  // library releases it.
  //
  // The library can write when `_canWriteScroll() && _holdOffset === 0`, with `_canWriteScroll = !(iOS && gesture in motion) &&
  // !_reportedOverscroll && _wheelTimer === null`. Every way those inputs go from blocked to free (virtual-core 3.19.16), and where it is seen:
  //   wheel timer     `_wheelTimer = null` in the timer callback, the edge flush and `_startScroll`; each is followed by `_flushHoldIfReady`.
  //   overscroll      `_reportedOverscroll = false` in the scroll observer, which calls `_flushHoldIfReady` after it.
  //   iOS gesture     `_touch` leaves motion in the tail timer (then `onTailClosed`, which calls `_flushHoldIfReady`), in `onScroll`'s expiry of
  //                   a late fling (the observer then calls `_flushHoldIfReady`), and in `IosGesture.end()`, which `_startScroll` calls with no
  //                   flush when no correction is held: `end` is wrapped here.
  //   held correction `_holdOffset = 0` in `_flushHoldIfReady` only.
  //   the list gone   `cleanup()` resets the first three and the hold; the waiters are woken in this effect's cleanup.
  const waiters = useRef<Array<() => void>>([]);
  const canSetScroll = () => {
    const state = virtualizer as unknown as {_canWriteScroll(): boolean; _holdOffset: number};
    return state._canWriteScroll() && state._holdOffset === 0;
  };
  const wake = () => { if (waiters.current.length > 0 && canSetScroll()) waiters.current.splice(0).forEach(resolve => resolve()); };
  useLayoutEffect(() => {
    const state = virtualizer as unknown as {_flushHoldIfReady: (sync: boolean) => void; _iosGesture: {end: () => void}};
    const flush = state._flushHoldIfReady, gesture = state._iosGesture, end = gesture.end;
    state._flushHoldIfReady = sync => { flush(sync); wake(); };
    // `end()` also runs inside a touch start or a new tail, which put the gesture back in motion right after it returns: look once they have.
    gesture.end = () => { end(); queueMicrotask(wake); };
    return () => {
      state._flushHoldIfReady = flush;
      gesture.end = end;
      // A list that is gone holds nothing.
      waiters.current.splice(0).forEach(resolve => resolve());
    };
  }, [virtualizer]);
  const whenListCanSetScroll = () => new Promise<void>(resolve => {
    if (canSetScroll()) resolve();
    else waiters.current.push(resolve);
  });
  const offsetForMessage = (id: string) => {
    const index = indexByID.get(id);
    return index === undefined ? undefined : virtualizer.getOffsetForIndex(index, "start")?.[0];
  };
  const articleStart = (key: string | number | bigint, rowStart: number) => {
    const row = virtualizer.elementsCache.get(key);
    const article = row?.isConnected ? row.querySelector("article") : null;
    return rowStart + (article && row ? article.getBoundingClientRect().top - row.getBoundingClientRect().top : 0);
  };
  const isMessageStartVisible = (root: HTMLElement, id: string) => {
    const index = indexByID.get(id);
    if (index === undefined) return false;
    virtualizer.getTotalSize(); // Refresh the measurements after any pending resize.
    const item = virtualizer.measurementsCache[index];
    if (!item) return false;
    const start = articleStart(item.key, item.start);
    return start >= root.scrollTop && start < root.scrollTop + root.clientHeight;
  };
  const crossedCount = (root: HTMLElement) => {
    const item = virtualizer.getVirtualItemForOffset(root.scrollTop);
    if (!item) return 0;
    if (item.end <= root.scrollTop) return item.index + 1;
    return readPrefix(item.index, articleStart(item.key, item.start), root.scrollTop);
  };
  return {virtualizer, list, setList, scrollToMessage, endJump, offsetForMessage, whenListCanSetScroll, followPageScroll, crossedCount, isMessageStartVisible};
}

export function useConversationFocus(scroller: RefObject<HTMLElement | null>) {
  const focused = useRef<{row: HTMLLIElement; target: EventTarget}>(undefined);
  useLayoutEffect(() => {
    const last = focused.current;
    if (!last || last.row.isConnected) return;
    focused.current = undefined;
    const active = last.row.ownerDocument.activeElement;
    if (active === last.target || active === last.row.ownerDocument.body) scroller.current?.focus({preventScroll: true});
  });
  useLayoutEffect(() => {
    const document = scroller.current?.ownerDocument ?? window.document;
    const focusIn = (event: Event) => {
      if (focused.current?.target !== event.target) focused.current = undefined;
    };
    const focusOut = (event: Event) => {
      const last = focused.current;
      if (!last || last.target !== event.target) return;
      queueMicrotask(() => {
        if (focused.current === last && last.row.isConnected && document.activeElement !== last.target) {
          focused.current = undefined;
        }
      });
    };
    document.addEventListener("focusin", focusIn);
    document.addEventListener("focusout", focusOut);
    return () => {
      document.removeEventListener("focusin", focusIn);
      document.removeEventListener("focusout", focusOut);
    };
  }, [scroller]);
  return useCallback((event: FocusEvent<HTMLLIElement>) => {
    // React focus events from a portalled row menu still pass through its row.
    focused.current = {row: event.currentTarget, target: event.target};
  }, []);
}
