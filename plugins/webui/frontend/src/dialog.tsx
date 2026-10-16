import "./dialog-controls.css";
import {useEffect, useId, useRef} from "react";

/**
 * A modal dialog (the native <dialog>, so the browser keeps focus inside and
 * Escape closes it). With a confirm label it asks to confirm, Cancel first
 * and focused; `bare` hands the buttons to its own form.
 */
export function ActionDialog({title, children, confirmLabel, onConfirm, onClose, bare, returnTo, className}: {title: string; children: React.ReactNode; confirmLabel?: string;
  onConfirm?: () => void; onClose: () => void; bare?: boolean;
  /** Where focus goes on close, when the control that opened it is gone (a closed menu). */
  returnTo?: React.RefObject<HTMLElement | null>; className?: string}) {
  const ref = useRef<HTMLDialogElement>(null);
  const titleID = useId();
  useEffect(() => {
    const dialog = ref.current;
    if (!dialog || dialog.open) return;
    const opener = document.activeElement as HTMLElement | null;
    dialog.showModal();
    return () => {
      if (dialog.open) dialog.close();
      const target = returnTo?.current ?? opener;
      requestAnimationFrame(() => target?.focus());
    };
  }, []);
  return <dialog ref={ref} className={`action-dialog${className ? ` ${className}` : ""}`} aria-labelledby={titleID} onCancel={(event) => { event.preventDefault(); onClose(); }}>
    <h2 id={titleID}>{title}</h2>
    {children}
    {!bare && <div className="dialog-actions">
      <button type="button" autoFocus onClick={onClose}>{confirmLabel ? "Cancel" : "Close"}</button>
      {confirmLabel && onConfirm && <button type="button" className="primary" onClick={onConfirm}>{confirmLabel}</button>}
    </div>}
  </dialog>;
}
