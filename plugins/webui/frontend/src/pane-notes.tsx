import {useLayoutEffect, useRef, type ReactNode} from "react";

/**
 * AT-437 / CO-23: the storage lines laid over the foot of the message list. They take no space, so the list gets that much room as
 * a bottom padding and the Jump to latest button sits above them: `--pane-notes-height` on the pane carries their height. Only the
 * variable is written here. The padding change resizes the scroller, and the conversation scroll hook already pins a reader who
 * follows the latest and keeps the place of one who scrolled up.
 */
export function PaneNotes({children}: {children: ReactNode}) {
  const notes = useRef<HTMLDivElement>(null);
  useLayoutEffect(() => {
    const box = notes.current, pane = box?.parentElement;
    if (!box || !pane) return;
    const apply = () => pane.style.setProperty("--pane-notes-height", `${box.getBoundingClientRect().height}px`);
    apply();
    const watch = typeof ResizeObserver === "undefined" ? undefined : new ResizeObserver(apply);
    watch?.observe(box);
    return () => { watch?.disconnect(); pane.style.removeProperty("--pane-notes-height"); };
  }, []);
  return <div className="pane-notes" ref={notes}>{children}</div>;
}
