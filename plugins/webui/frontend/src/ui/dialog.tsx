import "../dialog-controls.css";
import {useEffect, useId, useRef, type ReactNode, type RefObject} from "react";

/**
 * A modal dialog on the native <dialog>, so the browser keeps focus inside it and Escape asks to close it. Mount it
 * while it is wanted (its content mounts and unmounts with it), or drive it with `open`. Focus returns to the control
 * that opened it, or to `returnTo` when that control is gone (a closed menu).
 *
 * `actions` says how it is dismissed. "close-button" (the default) puts a × beside the title. "footer" ends it with
 * buttons: with a `confirmLabel` it asks to confirm, Cancel first and focused, then the confirm button; without one it
 * has a single Close, focused. "none" leaves the buttons to its content (a form with its own Save and Cancel).
 * `headerActions` sit beside the title.
 */
export function Dialog({open = true, title, children, onClose, confirmLabel, onConfirm, actions = "close-button", returnTo, className, headerActions}: {open?: boolean; title: string; children?: ReactNode;
  onClose: () => void; confirmLabel?: string; onConfirm?: () => void; actions?: "close-button" | "footer" | "none"; returnTo?: RefObject<HTMLElement | null>; className?: string; headerActions?: ReactNode}) {
  const ref = useRef<HTMLDialogElement>(null);
  const titleID = useId();
  useEffect(() => {
    const dialog = ref.current;
    if (!open || !dialog || dialog.open) return;
    const opener = document.activeElement as HTMLElement | null;
    dialog.showModal();
    return () => {
      if (dialog.open) dialog.close();
      const target = returnTo?.current ?? opener;
      requestAnimationFrame(() => target?.focus());
    };
  }, [open]);
  return <dialog ref={ref} className={`ui-dialog${className ? ` ${className}` : ""}`} aria-labelledby={titleID} onCancel={(event) => { event.preventDefault(); onClose(); }}>
    <header><h2 id={titleID}>{title}</h2>{headerActions}
      {actions === "close-button" && <button type="button" className="ui-button" data-variant="ghost" data-size="icon" aria-label="Close" onClick={onClose}>×</button>}</header>
    {children}
    {actions === "footer" && <div className="dialog-actions">
      <button type="button" autoFocus onClick={onClose}>{confirmLabel ? "Cancel" : "Close"}</button>
      {confirmLabel && onConfirm && <button type="button" className="primary" onClick={onConfirm}>{confirmLabel}</button>}
    </div>}
  </dialog>;
}
