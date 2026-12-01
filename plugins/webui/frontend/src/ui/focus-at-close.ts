import {useCallback, useLayoutEffect, useRef, type RefObject} from "react";
import {registerFocusPopup} from "../focus-keeper";

export function usePopupFocusRef(trigger: HTMLElement | null) {
  const popup = useRef<HTMLDivElement>(null);
  const setPopup = useCallback((element: HTMLDivElement | null) => {
    popup.current = element;
    if (element) registerFocusPopup(element, trigger);
  }, [trigger]);
  return [popup, setPopup] as const;
}

/**
 * Focus goes where it goes today the moment a popup starts to close (AT-364, MO-2), not when its exit motion ends, which is when
 * Base UI would return it. If focus is still inside the popup as it closes (Escape, a chosen item), it moves to `target` now; if it
 * is already elsewhere (an outside press, an action that moved it) it is left alone. Focus on the body also returns after an Escape (AT-376): a
 * menu opened by a long press never took focus, so it was never inside the popup. The popup's own `finalFocus` is turned off.
 */
export function useReturnFocusAtClose(open: boolean, popup: RefObject<HTMLElement | null>, target: () => HTMLElement | null | undefined) {
  const latest = useRef(target);
  latest.current = target;
  useLayoutEffect(() => {
    if (!open) return;
    // A popup opened by touch or pointer may never have taken focus, so it is on the body while the popup is open. Escape still
    // returns it to `target` (AT-376); a close by pointer, a hover leaving or an outside press keeps leaving a body focus alone.
    let escaped = false;
    const key = (event: KeyboardEvent) => { if (event.key === "Escape") escaped = true; };
    document.addEventListener("keydown", key, true);
    return () => {
      document.removeEventListener("keydown", key, true);
      const element = popup.current;
      const active = document.activeElement;
      if (!element || !(element.contains(active) || (escaped && (!active || active === document.body)))) return;
      // After the library's own effects of this commit, which may put focus back on the popup's item; still nowhere else by then.
      queueMicrotask(() => {
        const now = document.activeElement;
        if (!now || now === document.body || element.contains(now)) latest.current()?.focus({preventScroll: true});
        // An outside press on blank page closes the popup on its pointerdown and then moves focus to the body; the next frame puts it back.
        requestAnimationFrame(() => { if (!document.activeElement || document.activeElement === document.body) latest.current()?.focus({preventScroll: true}); });
      });
    };
  }, [open, popup]);
}
