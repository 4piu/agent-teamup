import {measureElement, observeElementRect, useVirtualizer} from "@tanstack/react-virtual";
import {useCallback, useLayoutEffect, useMemo, useRef, useState, type FocusEvent, type RefObject} from "react";
import type {Message} from "./types";

const estimatedHeight = 120;
const overscan = 5;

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
    enabled,
    scrollMargin,
    // Until the viewport is measured, render its leading row and overscan.
    initialRect: {width: 0, height: 1},
    observeElementRect: (instance, update) =>
      observeElementRect(instance, rect => update({...rect, height: Math.max(1, rect.height)})),
    measureElement: (node, entry, instance) =>
      entry?.borderBoxSize?.[0]?.blockSize || measureElement(node, entry, instance) || estimatedHeight,
    // Resolve a retained key against the new window before selecting the mounted range.
    anchorTo: "end",
    scrollEndThreshold: 0,
    directDomUpdates: true,
    directDomUpdatesMode: "position",
  });
  virtualizer.shouldAdjustScrollPositionOnItemSizeChange = (item, _delta, instance) =>
    item.end <= (instance.scrollElement?.scrollTop ?? 0);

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
  useLayoutEffect(() => {
    const before = committed.current;
    committed.current = {messages, indexByID, unreadID};
    if (before.messages === messages && before.unreadID === unreadID) return;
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
      virtualizer.resizeItem(index, row?.getBoundingClientRect().height || estimatedHeight);
    }
  }, [messages, indexByID, unreadID, virtualizer]);

  // Async navigation may have started before the controller published this window.
  const scrollToMessage = (id: string, align: "start" | "center"): boolean => {
    const index = committed.current.indexByID.get(id);
    if (index === undefined || !virtualizer.scrollElement) return false;
    virtualizer.scrollToIndex(index, {align});
    return true;
  };
  const offsetForMessage = (id: string) => {
    const index = indexByID.get(id);
    return index === undefined ? undefined : virtualizer.getOffsetForIndex(index, "start")?.[0];
  };
  const crossedCount = (root: HTMLElement) => {
    const item = virtualizer.getVirtualItemForOffset(root.scrollTop);
    if (item && item.end <= root.scrollTop) return item.index + 1;
    const head = item && root.querySelector(`li[data-index="${item.index}"] article`);
    return readPrefix(item?.index, head?.getBoundingClientRect().top, root.getBoundingClientRect().top);
  };
  return {virtualizer, list, setList, scrollToMessage, offsetForMessage, crossedCount};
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
  return useCallback((event: FocusEvent<HTMLLIElement>) => {
    // React focus events from a portalled row menu still pass through its row.
    focused.current = {row: event.currentTarget, target: event.target};
  }, []);
}
