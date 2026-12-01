import {useCallback, useLayoutEffect, useState, type HTMLAttributes} from "react";
import {createPortal} from "react-dom";
import {registerFocusPopup} from "./focus-keeper";

/** Where the list stands: its edges are the message box's, its bottom edge a fixed gap above the composer. */
export type MentionPlace = {left: number; width: number; bottom: number};
export const mentionGap = 6;

/**
 * The edges of the mention list from the composer's and the message box's rectangles. The list is placed by its bottom
 * edge, so rows added or removed as the query filters move only its top edge.
 */
export function mentionPlace(composer: {top: number}, box: {left: number; right: number}, viewportHeight: number): MentionPlace {
  return {left: box.left, width: box.right - box.left, bottom: viewportHeight - composer.top + mentionGap};
}

/** The message box the list lines up with: the bordered box around the text and its buttons where the page draws one, else the text box itself. */
export function mentionBox(form: HTMLElement | null): HTMLElement | null {
  const frame = form?.querySelector<HTMLElement>(".composer-box");
  if (frame && getComputedStyle(frame).display !== "contents") return frame;
  return form?.querySelector<HTMLElement>("#composer-text") ?? null;
}

/** The suggestion list, drawn in the popup layer (the page body) above the composer. It never takes focus. */
export function MentionPopup({composer, box, style, ...props}: {composer: HTMLElement | null; box: HTMLElement | null} & HTMLAttributes<HTMLDivElement>) {
  const [place, setPlace] = useState<MentionPlace>();
  useLayoutEffect(() => {
    if (!composer || !box) return;
    const update = () => {
      const next = mentionPlace(composer.getBoundingClientRect(), box.getBoundingClientRect(), document.documentElement.clientHeight);
      setPlace(old => old && old.left === next.left && old.width === next.width && old.bottom === next.bottom ? old : next);
    };
    update();
    const observer = new ResizeObserver(update);
    observer.observe(composer); observer.observe(box); observer.observe(document.documentElement);
    window.addEventListener("resize", update); window.addEventListener("scroll", update, true);
    window.visualViewport?.addEventListener("resize", update);
    return () => { observer.disconnect(); window.removeEventListener("resize", update); window.removeEventListener("scroll", update, true); window.visualViewport?.removeEventListener("resize", update); };
  }, [composer, box]);
  const setPopup = useCallback((element: HTMLDivElement | null) => {
    if (element) registerFocusPopup(element, composer?.querySelector<HTMLElement>("#composer-text") ?? null);
  }, [composer]);
  if (!place) return null;
  return createPortal(<div {...props} ref={setPopup} style={{...style, position: "fixed", left: place.left, width: place.width, bottom: place.bottom}} />, document.body);
}
