import {useCallback, useLayoutEffect, useRef, useState, type CSSProperties, type HTMLAttributes} from "react";
import {createPortal} from "react-dom";
import {registerFocusPopup} from "./focus-keeper";

/** Where the list stands: its edges are the message box's, its bottom edge a fixed gap above the composer. */
export type MentionPlace = {left: number; width: number; bottom: number; room: number};
export const mentionGap = 6;
/** The gap kept between the list's top edge and the top of the visible area. */
export const mentionEdge = 8;

/**
 * The edges of the mention list from the composer's and the message box's rectangles. The list is placed by its bottom
 * edge, so rows added or removed as the query filters move only its top edge. `room` is the height the list may take:
 * the visible space above its bottom edge, from the top of the visible area (`visibleTop`, below any open keyboard's
 * shift), less `mentionEdge`.
 */
export function mentionPlace(composer: {top: number}, box: {left: number; right: number}, viewportHeight: number, visibleTop = 0): MentionPlace {
  return {left: box.left, width: box.right - box.left, bottom: viewportHeight - composer.top + mentionGap, room: Math.max(0, composer.top - mentionGap - visibleTop - mentionEdge)};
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
  const popup = useRef<HTMLDivElement>(null);
  useLayoutEffect(() => {
    const input = composer?.querySelector<HTMLElement>("#composer-text");
    if (!input || !popup.current) return;
    const direction = getComputedStyle(input).direction;
    if (popup.current.dir !== direction) popup.current.dir = direction;
  });
  useLayoutEffect(() => {
    if (!composer || !box) return;
    const update = () => {
      const next = mentionPlace(composer.getBoundingClientRect(), box.getBoundingClientRect(), document.documentElement.clientHeight, window.visualViewport?.offsetTop ?? 0);
      setPlace(old => old && old.left === next.left && old.width === next.width && old.bottom === next.bottom && old.room === next.room ? old : next);
    };
    update();
    const observer = new ResizeObserver(update);
    observer.observe(composer); observer.observe(box); observer.observe(document.documentElement);
    window.addEventListener("resize", update); window.addEventListener("scroll", update, true);
    window.visualViewport?.addEventListener("resize", update); window.visualViewport?.addEventListener("scroll", update);
    return () => { observer.disconnect(); window.removeEventListener("resize", update); window.removeEventListener("scroll", update, true); window.visualViewport?.removeEventListener("resize", update); window.visualViewport?.removeEventListener("scroll", update); };
  }, [composer, box]);
  const setPopup = useCallback((element: HTMLDivElement | null) => {
    popup.current = element;
    if (element) registerFocusPopup(element, composer?.querySelector<HTMLElement>("#composer-text") ?? null);
  }, [composer]);
  if (!place) return null;
  // The measured rectangle keeps both edges aligned in viewport coordinates, in either direction.
  return createPortal(<div {...props} ref={setPopup} style={{...style, position: "fixed", left: place.left, width: place.width, bottom: place.bottom, "--mention-room": `${place.room}px`} as CSSProperties} />, document.body);
}
