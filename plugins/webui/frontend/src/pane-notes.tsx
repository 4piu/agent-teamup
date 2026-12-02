import {useLayoutEffect, useRef, type ReactNode} from "react";

/**
 * AT-437 / CO-23: the storage lines laid over the foot of the message list. They take no space, so the list gets that much room as
 * a bottom padding and the Jump to latest button sits above them: `--pane-notes-height` on the pane carries their height. A reader
 * at the bottom stays at the bottom, so the newest message is fully above the lines.
 */
export function PaneNotes({children}: {children: ReactNode}) {
  const notes = useRef<HTMLDivElement>(null);
  useLayoutEffect(() => {
    const box = notes.current, pane = box?.parentElement;
    if (!box || !pane) return;
    const apply = () => {
      const scroller = pane.querySelector<HTMLElement>(".messages-region");
      const atBottom = scroller ? scroller.scrollHeight - scroller.scrollTop - scroller.clientHeight < 2 : false;
      pane.style.setProperty("--pane-notes-height", `${box.getBoundingClientRect().height}px`);
      if (scroller && atBottom) scroller.scrollTop = scroller.scrollHeight;
    };
    apply();
    const watch = typeof ResizeObserver === "undefined" ? undefined : new ResizeObserver(apply);
    watch?.observe(box);
    return () => {
      watch?.disconnect();
      const scroller = pane.querySelector<HTMLElement>(".messages-region");
      const atBottom = scroller ? scroller.scrollHeight - scroller.scrollTop - scroller.clientHeight < 2 : false;
      pane.style.removeProperty("--pane-notes-height");
      if (scroller && atBottom) scroller.scrollTop = scroller.scrollHeight;
    };
  }, []);
  return <div className="pane-notes" ref={notes}>{children}</div>;
}
