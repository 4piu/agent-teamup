import {useLayoutEffect, useMemo, useReducer} from "react";

/** Floating UI observes layout shifts, but a container's transform can move its
 * anchor between them. Refresh through that entry motion, including its last
 * frame, then leave ordinary scroll/resize tracking to the positioner. */
export function useMovingAnchor(anchor: Element | null | undefined, open: boolean) {
  const [revision, refresh] = useReducer(value => value + 1, 0);
  useLayoutEffect(() => {
    if (!open || !anchor) return;
    const moving = () => {
      for (let element: Element | null = anchor; element; element = element.parentElement) {
        if (element.getAnimations?.().some(animation => animation.playState === "running" || animation.pending)) return true;
      }
      return false;
    };
    let frame: number | undefined;
    const follow = () => {
      refresh();
      if (moving()) frame = requestAnimationFrame(follow);
    };
    if (moving()) frame = requestAnimationFrame(follow);
    return () => { if (frame !== undefined) cancelAnimationFrame(frame); };
  }, [anchor, open]);
  return useMemo(() => anchor ? {contextElement: anchor, getBoundingClientRect: () => anchor.getBoundingClientRect()} : undefined, [anchor, revision]);
}
