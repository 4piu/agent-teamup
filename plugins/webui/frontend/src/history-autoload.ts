import {useEffect, useLayoutEffect, useRef} from "react";
import type {RoomController} from "./state";

// Decision: default-on optional paging needs an upward browsing gesture.
// Serves: uninterrupted older-history browsing. Evidence: the existing cursor
// and prepend anchor already bound pages. Alternative: a visible sentinel
// alone eagerly crawls short/hidden views; button-only interrupts browsing.
// Cost: local preference, input/scroll guard and retained paging-error state.
export function useHistoryAutoload(ref: React.RefObject<HTMLElement | null>, controller: RoomController,
  enabled: boolean, channelID: string | undefined): {onScroll: () => void} {
  const current = useRef({enabled, channelID});
  current.current = {enabled, channelID};
  const intent = useRef(false);
  const lastTop = useRef(0);
  const binding = useRef<{element: HTMLElement; dispose: () => void}>(undefined);
  const scope = useRef({enabled, channelID});
  useEffect(() => () => { binding.current?.dispose(); binding.current = undefined; }, []);
  useLayoutEffect(() => {
    const element = ref.current;
    if (scope.current.channelID !== channelID || scope.current.enabled !== enabled) {
      intent.current = false;
      lastTop.current = element?.scrollTop ?? 0;
      scope.current = {enabled, channelID};
    }
    if (binding.current?.element === element) return;
    binding.current?.dispose();
    binding.current = undefined;
    intent.current = false;
    if (!element) return;
    lastTop.current = element.scrollTop;
    const arm = () => { intent.current = true; };
    const wheel = (event: WheelEvent) => { if (event.deltaY < 0) arm(); else intent.current = false; };
    const key = (event: KeyboardEvent) => {
      if (["ArrowUp", "PageUp", "Home"].includes(event.key) && !event.altKey && !event.ctrlKey && !event.metaKey) arm();
      else intent.current = false;
    };
    let touchY = 0;
    const touchStart = (event: TouchEvent) => { touchY = event.touches[0]?.clientY ?? 0; };
    const touchMove = (event: TouchEvent) => {
      const next = event.touches[0]?.clientY ?? touchY;
      if (next > touchY) arm();
      touchY = next;
    };
    let scrollbar = false;
    const pointerDown = (event: PointerEvent) => {
      intent.current = false;
      const box = element.getBoundingClientRect();
      scrollbar = event.button === 0 && event.clientX >= box.left + element.clientWidth;
    };
    const pointerMove = () => { if (scrollbar) arm(); };
    const pointerUp = () => { if (scrollbar) intent.current = false; scrollbar = false; };
    const reset = () => { intent.current = false; };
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
    if (downward) intent.current = false;
    const room = controller.current();
    if (browsing && upward && current.current.enabled && current.current.channelID &&
      current.current.channelID === room.selectedChannelID && !document.hidden &&
      element.scrollHeight > element.clientHeight && element.scrollTop <= 64) {
      intent.current = false;
      void controller.loadOlder(true);
    }
  }};
}
