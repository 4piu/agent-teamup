import {useEffect, useId, useRef, useState, type PointerEvent as ReactPointerEvent, type ReactNode, type RefObject} from "react";
import {useClosing, useReleaseClosed} from "../presence";
import {Sheet as SheetPart, SheetContent, SheetTitle} from "@/components/ui/sheet";

/** How far, in CSS pixels, a downward drag must travel to close the sheet. */
export const swipeCloseDistance = 64;
/** A drag closes the sheet when it moved down far enough; an upward or short drag does not. */
export const swipeCloses = (startY: number, endY: number) => endY - startY >= swipeCloseDistance;

/**
 * A bottom sheet for phone overlays, where a desktop popover would cover content (artboard 6). It is the shadcn sheet (Base UI), so
 * focus stays inside; it closes on Esc, on the backdrop and on a swipe down from the grab handle, and focus
 * returns to the control that opened it (or `returnTo`).
 */
export function Sheet({open: wanted = true, title, header, children, onClose, returnTo, className, initialFocus}: {open?: boolean; title: string; /** Where focus lands when the sheet opens; by default its first control. */ initialFocus?: (popup: HTMLElement | null) => HTMLElement | null | boolean;
  /** A custom header in place of the plain title (an avatar beside the name, badges, a close button); it labels the sheet through the id it is given. */
  header?: (titleID: string) => ReactNode; children: ReactNode; onClose: () => void;
  returnTo?: RefObject<HTMLElement | null>; className?: string}) {
  const closing = useClosing();
  const open = wanted && !closing;
  const release = useReleaseClosed();
  const popup = useRef<HTMLDivElement>(null);
  const titleID = useId();
  const drag = useRef<number>(undefined);
  // Close mirrors open: the part stays on the page, closing, until the kit says its close motion has ended.
  const [onPage, setOnPage] = useState(open);
  if (open && !onPage) setOnPage(true);
  useEffect(() => {
    if (!open) return;
    const opener = document.activeElement as HTMLElement | null;
    return () => {
      const target = returnTo?.current ?? opener;
      // Focus returns to the opener only if the close left it nowhere; an action that moved focus on (to the composer) keeps it.
      requestAnimationFrame(() => { if (!document.activeElement || document.activeElement === document.body || popup.current?.contains(document.activeElement)) target?.focus(); });
    };
  }, [open]);
  const end = (event: ReactPointerEvent) => {
    const start = drag.current;
    drag.current = undefined;
    if (start !== undefined && swipeCloses(start, event.clientY)) onClose();
  };
  return <SheetPart open={open} onOpenChange={(next) => { if (!next) onClose(); }} onOpenChangeComplete={(next) => { if (!next) {setOnPage(false);release();} }}>
    <SheetContent ref={popup} className={className} {...(initialFocus ? {initialFocus: () => initialFocus(popup.current)} : {})} {...({open: (open || onPage) || undefined})} finalFocus={false} {...(header ? {"aria-labelledby": titleID} : {})}>
      <div className="ui-sheet-grab flex touch-none justify-center pt-3 pb-2 cursor-grab" onPointerDown={(event) => { drag.current = event.clientY; event.currentTarget.setPointerCapture?.(event.pointerId); }} onPointerUp={end} onPointerCancel={() => { drag.current = undefined; }}>
        <span className="ui-sheet-handle h-1 w-10 rounded-full bg-border" aria-hidden="true" />
      </div>
      {header ? header(titleID) : <SheetTitle className="ui-sheet-title px-(--frame-padding) pb-2"><bdi dir="auto">{title}</bdi></SheetTitle>}
      <div className="ui-sheet-body overflow-y-auto px-(--frame-padding) pb-(--frame-padding)">{children}</div>
    </SheetContent>
  </SheetPart>;
}
