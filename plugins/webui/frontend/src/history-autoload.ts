import {onVerticalScrollbar} from "./inline-direction";
import {useEffect, useLayoutEffect, useRef} from "react";
import type {RoomController} from "./state";

// Decision: a person's scroll within one scroller height of an end loads one page there (READSCROLL R-8).
// Serves: uninterrupted browsing in both directions. Evidence: Zulip loads when the pointer nears an end.
// Alternative: a visible sentinel alone eagerly crawls short or hidden views; a 64 px edge loads too late for a fast reader.
// Cost: local preference, input/scroll guard and retained paging-error state.
/**
 * After the history error is dismissed with focus on its Dismiss button, focus goes to the Load older / Retry button, but only when the page lost it, and
 * without scrolling: that button sits at the top of the messages, and a reader who scrolled away keeps the message being read (AT-409 rule 2, A-13).
 */
export function refocusLoadOlder(scroller: HTMLElement | null): void {
  if (scroller?.ownerDocument.activeElement !== scroller?.ownerDocument.body) return;
  scroller?.querySelector<HTMLButtonElement>(".load-older")?.focus({preventScroll: true});
}

export function useHistoryAutoload(ref: React.RefObject<HTMLElement | null>, controller: RoomController,
  enabled: boolean, channelID: string | undefined): {onScroll: () => void} {
  const current = useRef({enabled, channelID});
  current.current = {enabled, channelID};
  const intent = useRef<"older"|"newer"|false>(false);
  const gesture = useRef<"older"|"newer"|false>(false);
  const lastTop = useRef(0);
  const binding = useRef<{element: HTMLElement; dispose: () => void}>(undefined);
  const scope = useRef({enabled, channelID});
  useEffect(() => () => { binding.current?.dispose(); binding.current = undefined; }, []);
  useLayoutEffect(() => {
    const element = ref.current;
    if (scope.current.channelID !== channelID || scope.current.enabled !== enabled) {
      intent.current = false; gesture.current = false;
      lastTop.current = element?.scrollTop ?? 0;
      scope.current = {enabled, channelID};
    }
    if (binding.current?.element === element) return;
    binding.current?.dispose();
    binding.current = undefined;
    intent.current = false;
    if (!element) return;
    lastTop.current = element.scrollTop;
    const reset = () => { intent.current = false; gesture.current = false; };
    reset();
    const arm = (direction:"older"|"newer"="older") => {
      gesture.current = direction;
      intent.current = direction;
    };
    const wheel = (event: WheelEvent) => { if(event.deltaY<0)arm("older");else if(event.deltaY>0)arm("newer"); };
    const key = (event: KeyboardEvent) => {
      if (!event.repeat) reset();
      if (["ArrowUp", "PageUp", "Home"].includes(event.key) && !event.altKey && !event.ctrlKey && !event.metaKey) arm();
      else if (["ArrowDown","PageDown","End"].includes(event.key) && !event.altKey && !event.ctrlKey && !event.metaKey) arm("newer");
      else intent.current = false;
    };
    let touchY = 0;
    const touchStart = (event: TouchEvent) => { reset(); touchY = event.touches[0]?.clientY ?? 0; };
    const touchMove = (event: TouchEvent) => {
      const next = event.touches[0]?.clientY ?? touchY;
      if(next>touchY)arm("older");else if(next<touchY)arm("newer");
      touchY = next;
    };
    let scrollbar = false;
    const pointerDown = (event: PointerEvent) => {
      reset();
      pointerY=event.clientY;
      scrollbar = event.button === 0 && onVerticalScrollbar(element, event.clientX);
    };
    let pointerY=0;
    const pointerMove = (event:PointerEvent) => { if(scrollbar){arm(event.clientY<pointerY?"older":"newer");pointerY=event.clientY;} };
    const pointerUp = () => { if (scrollbar) intent.current = false; scrollbar = false; };
    // Native scroll completion retires momentum without a guessed deadline.
    element.addEventListener("scrollend", reset);
    window.addEventListener("resize", reset);
    document.addEventListener("visibilitychange", reset);
    element.addEventListener("wheel", wheel, {passive: true});
    element.addEventListener("keydown", key);
    element.addEventListener("touchstart", touchStart, {passive: true});
    element.addEventListener("touchmove", touchMove, {passive: true});
    element.addEventListener("pointerdown", pointerDown);
    window.addEventListener("pointermove", pointerMove);
    window.addEventListener("pointerup", pointerUp);
    window.addEventListener("pointercancel", pointerUp);
    binding.current = {element, dispose: () => {
      element.removeEventListener("wheel", wheel);
      element.removeEventListener("keydown", key);
      element.removeEventListener("touchstart", touchStart);
      element.removeEventListener("touchmove", touchMove);
      element.removeEventListener("pointerdown", pointerDown);
      window.removeEventListener("pointermove", pointerMove);
      window.removeEventListener("pointerup", pointerUp);
      window.removeEventListener("pointercancel", pointerUp);
      element.removeEventListener("scrollend", reset);
      window.removeEventListener("resize", reset);
      document.removeEventListener("visibilitychange", reset);
    }};
  });
  return {onScroll: () => {
    const element = ref.current;
    if (!element) return;
    const upward = element.scrollTop < lastTop.current;
    const downward = element.scrollTop > lastTop.current;
    lastTop.current = element.scrollTop;
    const browsing = intent.current;
    if(downward&&browsing==="older"||upward&&browsing==="newer")intent.current=false;
    const room = controller.current();
    if (browsing === "older" && upward && current.current.enabled && current.current.channelID &&
      current.current.channelID === room.selectedChannelID && !document.hidden &&
      element.scrollHeight > element.clientHeight && element.scrollTop <= element.clientHeight) {
      void controller.loadOlder(true);
    } else if(browsing==="newer"&&downward&&current.current.enabled&&current.current.channelID===room.selectedChannelID&&!document.hidden&&
      element.scrollHeight>element.clientHeight&&element.scrollHeight-element.clientHeight-element.scrollTop<=element.clientHeight) {
      void controller.loadNewer(true);
    }
  }};
}
