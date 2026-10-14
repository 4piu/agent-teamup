import {useEffect, type RefObject} from "react";

/**
 * Closes an open menu when the pointer goes down outside it, or on Escape
 * (then focus returns to its toggle), as menus do elsewhere (owner,
 * 2026-10-13). A modal dialog opened from the menu handles its own Escape.
 */
export function useDismissOnOutside(open: boolean, container: RefObject<HTMLElement | null>, close: () => void, toggle?: RefObject<HTMLElement | null>): void {
  useEffect(() => {
    if (!open) return;
    const outside = (event: PointerEvent) => {
      if (event.target instanceof Element && event.target.closest("dialog[open]")) return;
      if (container.current && !container.current.contains(event.target as Node)) close();
    };
    const escape = (event: KeyboardEvent) => {
      if (event.key !== "Escape" || document.querySelector("dialog[open]")) return;
      event.stopPropagation();
      close();
      toggle?.current?.focus();
    };
    document.addEventListener("pointerdown", outside, true);
    document.addEventListener("keydown", escape, true);
    return () => {
      document.removeEventListener("pointerdown", outside, true);
      document.removeEventListener("keydown", escape, true);
    };
  }, [open, container, close, toggle]);
}
