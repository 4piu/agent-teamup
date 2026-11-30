import {useLayoutEffect, useRef, type RefObject} from "react";

/**
 * Focus goes where it goes today the moment a popup starts to close (AT-364, MO-2), not when its exit motion ends, which is when
 * Base UI would return it. If focus is still inside the popup as it closes (Escape, a chosen item), it moves to `target` now; if it
 * is already elsewhere (an outside press, an action that moved it) it is left alone. The popup's own `finalFocus` is turned off.
 */
export function useReturnFocusAtClose(open: boolean, popup: RefObject<HTMLElement | null>, target: () => HTMLElement | null | undefined) {
  const latest = useRef(target);
  latest.current = target;
  useLayoutEffect(() => {
    if (!open) return;
    return () => {
      const element = popup.current;
      if (!element || !element.contains(document.activeElement)) return;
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
