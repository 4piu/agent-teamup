import {useLayoutEffect, useRef} from "react";
import {usePageDirection} from "./language-runtime";

/** Invalidate placement before an open overlay can paint on the newly mirrored page. */
export function useDirectionChange(onChange: () => void) {
  const direction = usePageDirection();
  const previous = useRef(direction);
  useLayoutEffect(() => {
    if (direction === previous.current) return;
    previous.current = direction;
    onChange();
  }, [direction, onChange]);
}
