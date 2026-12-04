import {onVerticalScrollbar} from "./inline-direction";
import {useCallback, useEffect, useLayoutEffect, useRef, useState} from "react";
import {t} from "./i18n";
import type {Message, MessageChange} from "./types";

/** Distance from the bottom, in CSS pixels, that still counts as "at the latest message". */
const bottomSlack = 48;
// A focus the page makes with `preventScroll: true` never makes the browser scroll, so it has no reveal to wait for. `focus` is wrapped once so the
// `focusin` it dispatches synchronously can tell it from a browser-driven focus (Tab, a click, a focus without `preventScroll`).
// It is a global wrap, not a page helper, because the UI kit (Base UI) also focuses into the scroller with `preventScroll` (its return focus to a
// trigger, such as a row's actions menu), out of reach of any helper; a missed one would arm and leave a following reader unpinned. SVG elements
// are not wrapped: no focusable SVG sits in the scroller.
let quietFocus = false;
if (typeof HTMLElement !== "undefined" && !(HTMLElement.prototype.focus as {quiet?: true}).quiet) {
  const original = HTMLElement.prototype.focus;
  const wrapped = function (this: HTMLElement, options?: FocusOptions) {
    const before = quietFocus;
    quietFocus = options?.preventScroll === true;
    try { return original.call(this, options); } finally { quietFocus = before; }
  } as typeof original & {quiet?: true};
  wrapped.quiet = true;
  HTMLElement.prototype.focus = wrapped;
}

/** Raised by a row that reveals a focused control, so the scroller stops following the latest. */
export const revealEvent = "teamup-focus-reveal";

interface VirtualConversationScroll {
  scroller: React.RefObject<HTMLElement | null>;
  list: React.RefObject<HTMLOListElement | null>;
  offsetForMessage: (id: string) => number | undefined;
  /** Tell the virtual list the page itself just moved the scroll position by this much. */
  followPageScroll?: (delta: number) => void;
}

export interface ConversationScroll {
  scrollerRef: React.RefObject<HTMLElement | null>;
  onScroll: () => boolean | undefined;
  /** Record an explicit navigation's placement, which supersedes following the bottom. */
  recordPlacement: () => void;
  revealUnread: (article: HTMLElement) => boolean | undefined;
  endUnreadPlacement: () => void;
  /** Live arrivals from others received while the reader was scrolled up. */
  unseen: number;
  jumpToLatest: () => void;
  /** Polite announcement text for live arrivals; empty when there is nothing new to say. */
  announcement: string;
  /** Whether the reader is at the latest message (no jump button needed). */
  atBottom: boolean;
  /** Apply a sibling layout change without changing the message being read. */
  preserveLayout: (change: () => void) => void;
  /** The first message at least partly visible, for a refresh that must keep the reader's place. */
  topMessageID: () => string | undefined;
}

const unreadSpaceProperty = "--unread-scroll-space";

/**
 * Keeps one conversation's scroll position the way an IM does: it opens at
 * the latest message, follows new messages while the reader is at the bottom
 * (also through resizes), keeps the reader's place when older messages are
 * prepended or the viewport changes, and never moves a reader who scrolled up.
 * Only a live arrival from someone else is counted and announced; a channel
 * switch, a reconnect or mutation refresh, a prepend or a read-state update
 * is not. The reader's own sent message always brings the view to it.
 */
// Is any part of `target` inside `scroller`'s box?
function inView(scroller: HTMLElement, target: Element) {
  const box = target.getBoundingClientRect(), view = scroller.getBoundingClientRect();
  return box.bottom > view.top && box.top < view.bottom;
}

export function useConversationScroll(messages: Message[], change: MessageChange | undefined, channelID: string | undefined,
  channelName: string, selfID: string | undefined, virtual?: VirtualConversationScroll): ConversationScroll {
  const ownScroller = useRef<HTMLElement | null>(null);
  const scrollerRef = virtual?.scroller ?? ownScroller;
  const virtualState = useRef(virtual);
  virtualState.current = virtual;
  // The unread anchor can be active even when the view has enough natural range.
  const unreadPlacement = useRef(false);
  // Where the page itself left the scroller for the unread placement (a reveal, an anchor restore).
  const unreadTop = useRef<number>(undefined);
  const unreadSpace = useRef<{scroller: HTMLElement; pixels: number}>(undefined);
  const clearUnreadSpace = useCallback(() => {
    unreadSpace.current?.scroller.style.removeProperty(unreadSpaceProperty);
    unreadSpace.current = undefined;
  }, []);
  const endUnreadPlacement = useCallback(() => {
    unreadPlacement.current = false;
    unreadTop.current = undefined;
    clearUnreadSpace();
  }, [clearUnreadSpace]);
  const retireUnreadSpace = useCallback((scroller: HTMLElement) => {
    const space = unreadSpace.current;
    if (!unreadPlacement.current && space &&
        scroller.scrollTop <= Math.max(0, scroller.scrollHeight - space.pixels - scroller.clientHeight)) {
      clearUnreadSpace();
    }
  }, [clearUnreadSpace]);
  const atBottom = useRef(true);
  // A focus reveal puts the reader in browsing at once, before its scroll event; any return to the bottom ends it.
  const revealed = useRef(false);
  // The first message at least partly visible, and its offset from the
  // scroller's top, so a resize can keep it in place.
  const anchor = useRef<{id: string; offset: number; articleInset: number} | undefined>(undefined);
  // The scroller's geometry as last recorded (after the previous update or
  // the latest scroll), before any browser scroll anchoring of this update.
  const previous = useRef<{channelID?: string; lastSequence?: number; scrollHeight: number; scrollTop: number; clientHeight: number; serial?: number}>({scrollHeight: 0, scrollTop: 0, clientHeight: 0});
  const [unseen, setUnseen] = useState(0);
  const [announcement, setAnnouncement] = useState("");
  const [atBottomView, setAtBottomView] = useState(true);
  const scrollIntent = useRef(false);
  // Where the page's own pin left the scroller, until a delivered scroll event records it: a focus that finds the scroller there moved nothing.
  const ownTop = useRef<number>(undefined);
  // Rule (a pending focus reveal). A focus into the scroller on a control that is out of view makes the browser scroll to it. WebKit applies that
  // scroll 10 to 210 ms after the focus event, and delivers its scroll event with it, with the list resized by the rows mounting at the new position.
  // The control stays `revealTarget` until it is in view: that is the reveal applied, and the first thing that sees it (its delivered scroll event, a
  // resize or an arrival) records the placement before anything pins or restores the old anchor. A focus on a control already in view arms nothing, so a following reader keeps following, and neither does a
  // focus the page makes with `preventScroll` (nothing will scroll). Focus moving to another control or leaving the scroller ends it.
  // The writers of the placement state (atBottom, revealed, revealTarget, revealThen, anchor, previous, ownTop, scrollIntent) and how each meets a
  // pending reveal. Every entry that reads or writes the placement starts with `settleReveal()`, so an applied reveal is recorded first and no writer
  // reads a stale one. Entries: the delivered scroll event (onScroll), the resize observer, the message-list layout effect (arrivals, a send, paging
  // older and newer, the latest window, a channel switch), the virtual-anchor capture, `preserveLayout` (composer), the folded-row reveal (MD-4),
  // the reader's scroll intent (arm: it cancels only the page's put-back; the browser's reveal is still to come), `recordPlacement` for the page's own jumps, and Jump to latest (a new navigation replaces an earlier put-back; so does the reader's own message). The last two record the jump as a placement
  // and, while a reveal is still to come, remember to put the reader back where the page put them when that reveal lands (`revealThen`); so does
  // the latest window; a channel switch forgets the reveal. Not entries: the focus handlers (focusin records a reveal Chromium already applied, then
  // owns `revealTarget`; focusout forgets it), the scroll-intent resets (scrollend, window pointerup, keyup and blur, a channel change: they read
  // no placement), `scrollToBottom`, `restoreAnchor` and `recordPosition` (called only from the entries). The page's own scrolls (`keepRevealed`'s
  // `scrollIntoView`, the virtualizer's `scrollToIndex`) reach the hook through onScroll or `recordPlacement`.
  const revealTarget = useRef<Element | null>(null);
  // Where the page itself put the reader (`bottom` or `anchor`) after the focus whose reveal is still to come. The browser's reveal is later than that
  // navigation and cannot be cancelled, so when it lands the page puts the reader back (MB-8, MB-11b(3)); the reader's own scroll cancels it.
  const revealThen = useRef<"bottom" | "anchor" | null>(null);
  const intentBinding = useRef<{element: HTMLElement; dispose: () => void}>(undefined);
  const scrollToBottom = useCallback(() => {
    const scroller = scrollerRef.current;
    revealed.current = false;
    if (!scroller) return;
    endUnreadPlacement();
    scroller.scrollTop = scroller.scrollHeight;
    ownTop.current = scroller.scrollTop;
  }, [endUnreadPlacement]);

  const visibleSelector = "[data-message-id] article";
  const makeRoomForUnread = useCallback((scroller: HTMLElement, offset: number) => {
    const previousSpace = unreadSpace.current?.pixels ?? 0;
    if (!previousSpace && offset <= scroller.scrollHeight - scroller.clientHeight) return;
    const tail = scroller.lastElementChild;
    if (!tail) return;
    // scrollHeight is floored at clientHeight, even when the content ends
    // sooner. Use the real content end to calculate the missing range.
    const naturalEnd = tail.getBoundingClientRect().bottom - scroller.getBoundingClientRect().top + scroller.scrollTop
      + (parseFloat(getComputedStyle(tail).marginBottom) || 0)
      + (parseFloat(getComputedStyle(scroller).paddingBottom) || 0) - previousSpace;
    const pixels = Math.max(0, Math.ceil(offset + scroller.clientHeight - naturalEnd));
    if (pixels === previousSpace) return;
    if (!pixels) clearUnreadSpace();
    else {
      unreadSpace.current = {scroller, pixels};
      scroller.style.setProperty(unreadSpaceProperty, `${pixels}px`);
    }
  }, [clearUnreadSpace]);

  const restoreAnchor = useCallback(() => {
    const scroller = scrollerRef.current;
    const kept = anchor.current;
    if (!scroller || !kept) return false;
    const selector = `[data-message-id="${CSS.escape(kept.id)}"] article`;
    const item = scroller.querySelector<HTMLElement>(selector);
    const before = scroller.scrollTop;
    const rowOffset = item ? undefined : virtualState.current?.offsetForMessage(kept.id);
    if (!item && rowOffset === undefined) {
      unreadPlacement.current = false;
      return false;
    }
    const offset = item
      ? before + item.getBoundingClientRect().top - scroller.getBoundingClientRect().top - kept.offset
      : rowOffset! + kept.articleInset - kept.offset;
    if (unreadPlacement.current) makeRoomForUnread(scroller, offset);
    if (Math.abs(offset - scroller.scrollTop) > 0.5) scroller.scrollTop = offset;
    if (scroller.scrollTop !== before) virtualState.current?.followPageScroll?.(scroller.scrollTop - before);
    if (unreadPlacement.current) unreadTop.current = scroller.scrollTop;
    return true;
  }, [scrollerRef, makeRoomForUnread]);

  const recordPosition = useCallback((chooseAnchor = true, article?: HTMLElement) => {
    const scroller = scrollerRef.current;
    if (!scroller) return;
    retireUnreadSpace(scroller);
    atBottom.current = !unreadPlacement.current && !unreadSpace.current && scroller.scrollHeight - scroller.scrollTop - scroller.clientHeight <= bottomSlack;
    setAtBottomView(atBottom.current);
    if (!article && anchor.current && (unreadPlacement.current || !chooseAnchor)) return;
    const viewport = scroller.getBoundingClientRect();
    const visible = article ?? [...scroller.querySelectorAll<HTMLElement>(visibleSelector)].find(item => {
      const box = item.getBoundingClientRect();
      return box.bottom > viewport.top && (!virtualState.current || box.top < viewport.bottom);
    });
    const row = visible?.closest<HTMLElement>("[data-message-id]");
    if (!visible || !row) { anchor.current = undefined; return; }
    const articleTop = visible.getBoundingClientRect().top;
    anchor.current = {
      id: row.dataset.messageId!,
      offset: articleTop - viewport.top,
      articleInset: virtualState.current ? articleTop - row.getBoundingClientRect().top : 0,
    };
  }, [scrollerRef, visibleSelector, retireUnreadSpace]);

  useEffect(() => () => intentBinding.current?.dispose(), []);
  useLayoutEffect(() => {
    const element = scrollerRef.current;
    if (intentBinding.current?.element === element) return;
    intentBinding.current?.dispose();
    intentBinding.current = undefined;
    scrollIntent.current = false;
    if (!element) return;
    const arm = () => {
      scrollIntent.current = true;
      settleReveal();
      // Keep the physical range until removing it cannot clamp the current offset.
      unreadPlacement.current = false;
      // The reader took over from the page's navigation; the browser's own reveal is still to come.
      revealThen.current = null;
    };
    const reset = () => { scrollIntent.current = false; };
    const key = (event: KeyboardEvent) => { if (scrollKeys.has(event.key) && !inTextField(event.target)) arm(); };
    const pointer = (event: PointerEvent) => {
      if (event.button === 0 && onVerticalScrollbar(element, event.clientX)) arm();
    };
    // A focus reveal (MD-4) moves the reader off the latest: stop following until they return to the bottom (G-1).
    const reveal = () => {
      settleReveal();
      unreadPlacement.current = false;
      recordPosition();
      previous.current = {...previous.current, scrollHeight: element.scrollHeight, scrollTop: element.scrollTop, clientHeight: element.clientHeight};
      revealed.current = true;
      atBottom.current = false;
      setAtBottomView(false);
      scrollIntent.current = true;
    };
    element.addEventListener(revealEvent, reveal);
    element.addEventListener("wheel", arm, {passive: true});
    element.addEventListener("touchmove", arm, {passive: true});
    // A focus into the scroller. If the reveal has already moved the scroller (Chromium scrolls before the focus event), record that placement now,
    // as the delivered event would. Otherwise, if the control is out of view, the reveal is still to come (see revealTarget).
    const moved = () => Math.abs(element.scrollTop - previous.current.scrollTop) > 1 &&
      (ownTop.current === undefined || Math.abs(element.scrollTop - ownTop.current) > 1);
    const focused = (event: Event) => {
      const nativeReveal = !quietFocus;
      const target = event.target;
      // The pending reveal belongs to the control focused now: a new focus that needs no reveal ends it.
      revealTarget.current = nativeReveal && target instanceof Element && !inView(element, target) ? target : null;
      revealThen.current = null;
      const record = () => {
        if (!moved()) return;
        // A page navigation can claim the pending reveal before this microtask runs.
        if (revealThen.current) { settleReveal(); return; }
        if (nativeReveal) unreadPlacement.current = false;
        recordPlacement();
      };
      record();
      queueMicrotask(() => { if (element.ownerDocument.activeElement === target) record(); });
    };
    // Focus leaving the scroller ends any reveal still pending for it. One already applied is recorded first, so its late event finds nothing to pin.
    const left = (event: FocusEvent) => {
      if (event.relatedTarget instanceof Node && element.contains(event.relatedTarget)) return;
      settleReveal();
      revealTarget.current = null;
      revealThen.current = null;
    };
    element.addEventListener("focusin", focused);
    element.addEventListener("focusout", left);
    element.addEventListener("keydown", key);
    element.addEventListener("pointerdown", pointer);
    element.addEventListener("scrollend", reset);
    window.addEventListener("pointerup", reset);
    window.addEventListener("keyup", reset);
    window.addEventListener("blur", reset);
    intentBinding.current = {element, dispose: () => {
      element.removeEventListener(revealEvent, reveal);element.removeEventListener("wheel", arm);element.removeEventListener("touchmove", arm);
      element.removeEventListener("focusin", focused);element.removeEventListener("focusout", left);element.removeEventListener("keydown", key);element.removeEventListener("pointerdown", pointer);
      element.removeEventListener("scrollend", reset);window.removeEventListener("pointerup", reset);
      window.removeEventListener("keyup", reset);window.removeEventListener("blur", reset);
    }};
  });
  useLayoutEffect(() => { scrollIntent.current = false; }, [channelID]);

  const recordPlacement = useCallback(() => {
    const scroller = scrollerRef.current;
    if (!scroller) return;
    ownTop.current = undefined;
    recordPosition(Math.abs(scroller.scrollTop - previous.current.scrollTop) > 1);
    previous.current = {...previous.current, scrollHeight: scroller.scrollHeight, scrollTop: scroller.scrollTop, clientHeight: scroller.clientHeight};
    if (atBottom.current) { revealed.current = false; setUnseen(0); }
  }, [recordPosition]);

  // Has the focused control's reveal been applied, that is, is it in view now? Then the scroller has moved for it, and the placement is recorded
  // here, once, before a pin or an anchor restore reads the old one. A reveal still to come (the control out of view) needs nothing.
  // The control's reveal, once applied, is recorded here, or undone when the page navigated the reader since the focus (`revealThen`).
  const settleReveal = useCallback(() => {
    const scroller = scrollerRef.current, target = revealTarget.current;
    if (!scroller || !target) return;
    if (!target.isConnected) { revealTarget.current = null; revealThen.current = null; return; }
    if (!inView(scroller, target)) return;
    const then = revealThen.current;
    revealTarget.current = null;
    revealThen.current = null;
    if (then === "bottom") scrollToBottom();
    else if (then === "anchor") restoreAnchor();
    else if (Math.abs(scroller.scrollTop - previous.current.scrollTop) > 1) unreadPlacement.current = false;
    recordPlacement();
  }, [recordPlacement, scrollToBottom, restoreAnchor]);


  // Decision: restore the conversation in the same layout transaction as a
  // sibling resize. Serves: composer growth must not expose the browser's
  // scroll-anchor ordering to readers. Evidence: WebKit/Safari can adjust the
  // scroller after textarea autosizing, before ResizeObserver repairs it.
  // Alternative: ResizeObserver alone runs after layout and is engine-ordered.
  // Cost: autosizing calls this small synchronous geometry wrapper.
  const preserveLayout = useCallback((change: () => void) => {
    const scroller = scrollerRef.current;
    if (!scroller) { change(); return; }
    settleReveal();
    const wasAtBottom = !unreadPlacement.current && !unreadSpace.current && scroller.scrollHeight - scroller.scrollTop - scroller.clientHeight <= bottomSlack;
    const beforeTop = scroller.scrollTop;
    const kept = anchor.current;
    const item = kept && scroller.querySelector<HTMLElement>(`[data-message-id="${CSS.escape(kept.id)}"] article`);
    const beforeOffset = item?.getBoundingClientRect().top;
    change();
    if (wasAtBottom) scrollToBottom();
    else if (unreadPlacement.current) restoreAnchor();
    else if (item && beforeOffset !== undefined) scroller.scrollTop += item.getBoundingClientRect().top - beforeOffset;
    else scroller.scrollTop = beforeTop;
    recordPosition(false);
    previous.current = {...previous.current, scrollHeight: scroller.scrollHeight, scrollTop: scroller.scrollTop, clientHeight: scroller.clientHeight};
  }, [recordPosition, scrollToBottom, settleReveal, restoreAnchor]);

  const topMessageID = useCallback(() => anchor.current?.id, []);

  const announce = useCallback((text: string) => {
    // Clear first so an identical text (two single arrivals) is announced again.
    setAnnouncement("");
    requestAnimationFrame(() => setAnnouncement(text));
  }, []);

  useLayoutEffect(() => {
    const scroller = scrollerRef.current;
    const last = messages.at(-1);
    if (!scroller) return;
    settleReveal();
    const before = previous.current;
    // Judged from the layout before this update, not only from scroll events,
    // which may not have run yet after a programmatic or very recent scroll.
    const wasAtBottom = !unreadPlacement.current && !unreadSpace.current && !revealed.current && before.scrollHeight - before.scrollTop - before.clientHeight <= bottomSlack;
    if (before.channelID !== channelID) {
      anchor.current = undefined;
      // A new channel opens at its latest message; a focus reveal still to come belongs to the old channel's control.
      revealTarget.current = null;
      revealThen.current = null;
      setUnseen(0);
      setAnnouncement("");
      scrollToBottom();
    } else if (change?.reason === "latest" && change.serial !== before.serial) {
      setUnseen(0);scrollToBottom();
      if (revealTarget.current) revealThen.current = "bottom";
    } else if ((change?.reason === "older" || change?.reason === "newer") && change.serial !== before.serial) {
      // Paging in either direction keeps the reader on the same message.
      if (virtualState.current) {
        if (!restoreAnchor()) anchor.current = undefined;
      } else if (!restoreAnchor()) {
        anchor.current = undefined;
        scroller.scrollTop += scroller.scrollHeight - before.scrollHeight;
      }
    } else {
      const arrived = before.lastSequence === undefined ? [] : messages.filter((message) => message.accepted_sequence > before.lastSequence!);
      const own = arrived.some((message) => message.sender_member_id === selfID);
      const others = arrived.filter((message) => message.sender_member_id !== selfID).length;
      // A scroll the page hasn't been told of yet (its event is still to come) is where the reader is now: restoring the unread anchor
      // recorded before it would undo it (KA-3). It is told from a layout change by the sizes: the scroller moved off where the page put
      // it while neither it nor its content changed size. The unread placement ends as with any scroll by the reader.
      const unseenScroll = unreadPlacement.current && unreadTop.current !== undefined && Math.abs(scroller.scrollTop - unreadTop.current) > 1 &&
        scroller.scrollHeight === before.scrollHeight && scroller.clientHeight === before.clientHeight;
      if (unseenScroll && !own && !wasAtBottom) { unreadPlacement.current = false; unreadTop.current = undefined; ownTop.current = undefined; recordPosition(true); }
      if (own || wasAtBottom) scrollToBottom();
      else if (!restoreAnchor()) anchor.current = undefined;
      // The reader's own message is a navigation to the latest: it replaces an earlier one a late reveal would undo.
      if (own && revealTarget.current) revealThen.current = "bottom";
      if (change?.reason === "live" && change.serial !== before.serial && others > 0) {
        announce(t("conversation.newMessagesIn", {count: others, name: channelName}));
        if (!own && !wasAtBottom) setUnseen((count) => count + others);
      }
      if (own) setUnseen(0);
      // A resynchronization announces nothing; clear an earlier live notice.
      if (change?.reason === "resync" && change.serial !== before.serial) setAnnouncement("");
    }
    recordPosition(before.channelID !== channelID || wasAtBottom);
    previous.current = {channelID, lastSequence: last?.accepted_sequence, scrollHeight: scroller.scrollHeight, scrollTop: scroller.scrollTop, clientHeight: scroller.clientHeight, serial: change?.serial};
  }, [messages, change, channelID, channelName, selfID, scrollToBottom, recordPosition, recordPlacement, restoreAnchor, announce]);

  // A large native scroll can arrive before the virtual range commits. If
  // none of the old articles intersected the viewport, capture the new range
  // as it mounts, before an automatic history response needs the anchor.
  useLayoutEffect(() => {
    if (virtualState.current && !anchor.current) { settleReveal(); recordPosition(); }
  });

  // A resize (window, zoom, phone keyboard, composer growth) keeps a reader at
  // the bottom there, and otherwise keeps the anchored message in place.
  const observed = useRef<{element: HTMLElement; list?: HTMLOListElement | null; paging?: Element | null; observer: ResizeObserver}>(undefined);
  useEffect(() => () => { observed.current?.observer.disconnect(); observed.current = undefined; }, []);
  useLayoutEffect(() => {
    const scroller = scrollerRef.current;
    const list = virtualState.current?.list.current;
    const firstChild = scroller?.firstElementChild;
    const paging = firstChild?.matches(".history-paging") ? firstChild : null;
    if (observed.current?.element === scroller && observed.current?.list === list && observed.current?.paging === paging) return;
    observed.current?.observer.disconnect();
    observed.current = undefined;
    if (!scroller || typeof ResizeObserver === "undefined") return;
    const observer = new ResizeObserver(entries => {
      settleReveal();
      if (atBottom.current) { scrollToBottom(); return; }
      // At the top, keep the paging controls in view as they resize.
      // A prepend still restores the article in the paging layout effect.
      if (!unreadPlacement.current && scroller.scrollTop === 0 && previous.current.scrollTop === 0 &&
          entries.some(entry => entry.target === paging)) recordPosition();
      else restoreAnchor();
      retireUnreadSpace(scroller);
      previous.current = {...previous.current, scrollHeight: scroller.scrollHeight, scrollTop: scroller.scrollTop, clientHeight: scroller.clientHeight};
    });
    observer.observe(scroller);
    // Message rows can finish measuring and folding after the scroller's own
    // box is stable. Observe the content box too so a reader at latest stays
    // there when that late layout changes the scroll height.
    for (const child of scroller.children) observer.observe(child);
    observed.current = {element: scroller, list, paging, observer};
  });

  const onScroll = useCallback(() => {
    const scroller = scrollerRef.current;
    if (!scroller) return;
    settleReveal();
    const before = previous.current;
    const resized = scroller.scrollHeight !== before.scrollHeight || scroller.clientHeight !== before.clientHeight;
    // Browser anchoring and late row/composer layout can emit scroll before
    // ResizeObserver repairs it. Keep a following reader following in that
    // event too; an actual gesture, or a stable-size programmatic scroll,
    // still enters browsing immediately.
    if (unreadPlacement.current && resized) restoreAnchor();
    else if (!unreadPlacement.current && !unreadSpace.current && !scrollIntent.current && resized &&
        before.scrollHeight - before.scrollTop - before.clientHeight <= bottomSlack) scrollToBottom();
    recordPlacement();
    return atBottom.current;
  }, [recordPlacement, restoreAnchor, scrollToBottom, settleReveal]);

  const jumpToLatest = useCallback(() => {
    revealThen.current = null;
    settleReveal();
    revealed.current = false;
    atBottom.current = true;
    setAtBottomView(atBottom.current);
    setUnseen(0);
    scrollToBottom();
    // The jump is a placement: an arrival before its scroll event must not read the old one.
    recordPlacement();
    if (revealTarget.current) revealThen.current = "bottom";
  }, [scrollToBottom, settleReveal, recordPlacement]);

  // The page calls this after it moved the scroller itself (a jump to a message, a reveal it scrolled to).
  const placed = useCallback(() => {
    revealThen.current = null;
    settleReveal();
    recordPlacement();
    if (revealTarget.current) revealThen.current = "anchor";
  }, [settleReveal, recordPlacement]);

  const revealUnread = (article: HTMLElement) => {
    const scroller = scrollerRef.current;
    if (!scroller) return;
    settleReveal();
    const padding = parseFloat(getComputedStyle(scroller).scrollPaddingTop) || 0;
    const before = scroller.scrollTop;
    const offset = before + article.getBoundingClientRect().top - scroller.getBoundingClientRect().top - padding;
    unreadPlacement.current = true;
    ownTop.current = undefined;
    makeRoomForUnread(scroller, offset);
    article.scrollIntoView({block: "start"});
    unreadTop.current = scroller.scrollTop;
    virtualState.current?.followPageScroll?.(scroller.scrollTop - before);
    revealThen.current = revealTarget.current ? "anchor" : null;
    recordPosition(true, article);
    previous.current = {...previous.current, scrollHeight: scroller.scrollHeight, scrollTop: scroller.scrollTop, clientHeight: scroller.clientHeight};
    return atBottom.current;
  };

  return {scrollerRef, onScroll, recordPlacement: placed, revealUnread, endUnreadPlacement, unseen, jumpToLatest, announcement, atBottom: atBottomView, preserveLayout, topMessageID};
}

const scrollKeys = new Set(["ArrowUp", "ArrowDown", "PageUp", "PageDown", "Home", "End", " "]);
const inTextField = (target: unknown): boolean => {
  const element = target as {tagName?: string; isContentEditable?: boolean} | null;
  return element?.isContentEditable === true || ["INPUT", "TEXTAREA", "SELECT"].includes(element?.tagName ?? "");
};

/**
 * W5-4: an opened message (For you, Search, Teamup mail, a same-channel open) stays shown while the layout changes after the open (the
 * composer appearing, images or footers loading). On every frame, a row no taller than the scroller that is not wholly inside it is centered
 * again; a taller row is never re-scrolled. It lasts `durationMs` and ends sooner on a scroll intent on the scroller (wheel, touchstart,
 * pointerdown), on a scrolling key outside a text field (arrows, Page Up and Down, Home, End, Space), when another navigation started
 * (`current` is false) or when the row left the document. Its own scrolls never release it: it listens for intent, not for `scroll`.
 */
export function keepRevealed(article: HTMLElement, scroller: HTMLElement, current: () => boolean, durationMs = 2000,
  next: (callback: () => void) => unknown = (callback) => requestAnimationFrame(callback), now: () => number = () => performance.now()): void {
  const started = now();
  const doc = scroller.ownerDocument;
  const onKey = (event: unknown) => {
    const key = event as {key?: string; target?: unknown};
    if (scrollKeys.has(key.key ?? "") && !inTextField(key.target)) stop();
  };
  const intents: Array<[EventTarget, string, EventListener]> = [[scroller, "wheel", () => stop()], [scroller, "touchstart", () => stop()],
    [scroller, "pointerdown", () => stop()], [doc, "keydown", onKey as EventListener]];
  let done = false;
  function stop() {
    if (done) return;
    done = true;
    for (const [target, type, handler] of intents) target.removeEventListener(type, handler);
  }
  for (const [target, type, handler] of intents) target.addEventListener(type, handler, {passive: true});
  const step = () => next(() => {
    if (done) return;
    if (!current() || !article.isConnected || now() - started >= durationMs) { stop(); return; }
    const box = article.getBoundingClientRect(), view = scroller.getBoundingClientRect();
    if (box.height <= view.height && (box.top < view.top || box.bottom > view.bottom)) article.scrollIntoView({block: "center"});
    step();
  });
  step();
}

/**
 * KEEPFOCUS K-1: whether the Jump to latest button is drawn. It follows the
 * show condition (MB-10), except that it never leaves while it has keyboard
 * focus; it leaves once focus moves off it.
 */
export function jumpToLatestShown(conditionHolds: boolean, focused: boolean): boolean {
  return conditionHolds || focused;
}
