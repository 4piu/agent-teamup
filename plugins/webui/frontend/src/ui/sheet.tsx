import "../dialog-controls.css";
import {useEffect, useId, useRef, type KeyboardEvent as ReactKeyboardEvent, type PointerEvent as ReactPointerEvent, type ReactNode, type RefObject} from "react";

/** How far, in CSS pixels, a downward drag must travel to close the sheet. */
export const swipeCloseDistance = 64;
/** A drag closes the sheet when it moved down far enough; an upward or short drag does not. */
export const swipeCloses = (startY: number, endY: number) => endY - startY >= swipeCloseDistance;

const focusable = 'a[href],button:not([disabled]),input:not([disabled]),select:not([disabled]),textarea:not([disabled]),[tabindex]:not([tabindex="-1"])';

/** Keeps Tab and Shift+Tab inside the dialog: at its last control Tab wraps to the first, and back. */
function wrapTab(event: ReactKeyboardEvent<HTMLElement>) {
  if (event.key !== "Tab") return;
  const controls = [...event.currentTarget.querySelectorAll<HTMLElement>(focusable)];
  if (controls.length === 0) { event.preventDefault(); return; }
  const first = controls[0], last = controls[controls.length - 1];
  const active = document.activeElement;
  if (event.shiftKey && (active === first || !event.currentTarget.contains(active))) { event.preventDefault(); last.focus(); }
  else if (!event.shiftKey && (active === last || !event.currentTarget.contains(active))) { event.preventDefault(); first.focus(); }
}

/**
 * A bottom sheet for phone overlays, where a desktop popover would cover content (artboard 6). It is a native modal
 * `<dialog>`, so focus stays inside; it closes on Esc, on the backdrop and on a swipe down from the grab handle, and focus
 * returns to the control that opened it (or `returnTo`).
 */
export function Sheet({open = true, title, header, children, onClose, returnTo, className}: {open?: boolean; title: string;
  /** A custom header in place of the plain title (an avatar beside the name, badges, a close button); it labels the sheet through the id it is given. */
  header?: (titleID: string) => ReactNode; children: ReactNode; onClose: () => void;
  returnTo?: RefObject<HTMLElement | null>; className?: string}) {
  const ref = useRef<HTMLDialogElement>(null);
  const titleID = useId();
  const drag = useRef<number>(undefined);
  useEffect(() => {
    const dialog = ref.current;
    if (!open || !dialog || dialog.open) return;
    const opener = document.activeElement as HTMLElement | null;
    dialog.showModal();
    return () => {
      if (dialog.open) dialog.close();
      const target = returnTo?.current ?? opener;
      // Focus returns to the opener only if the close left it nowhere; an action that moved focus on (to the composer) keeps it.
      requestAnimationFrame(() => { if (!document.activeElement || document.activeElement === document.body || dialog.contains(document.activeElement)) target?.focus(); });
    };
  }, [open]);
  const end = (event: ReactPointerEvent) => {
    const start = drag.current;
    drag.current = undefined;
    if (start !== undefined && swipeCloses(start, event.clientY)) onClose();
  };
  return <dialog ref={ref} className={`ui-sheet${className ? ` ${className}` : ""}`} aria-labelledby={titleID}
    onCancel={(event) => { event.preventDefault(); onClose(); }} onKeyDown={wrapTab}
    onClick={(event) => { if (event.target === event.currentTarget) onClose(); }}>
    <div className="ui-sheet-grab" onPointerDown={(event) => { drag.current = event.clientY; event.currentTarget.setPointerCapture?.(event.pointerId); }} onPointerUp={end} onPointerCancel={() => { drag.current = undefined; }}>
      <span className="ui-sheet-handle" aria-hidden="true" />
    </div>
    {header ? header(titleID) : <h2 id={titleID} className="ui-sheet-title">{title}</h2>}
    <div className="ui-sheet-body">{children}</div>
  </dialog>;
}
