import "../dialog-controls.css";
import {useEffect, useId, useRef, type ReactNode, type RefObject} from "react";
import {createPortal} from "react-dom";
import {Button} from "./button";
import {IconButton} from "./icon-button";
import {focusLost, useTabLoop} from "./focus-trap";
import {captureFocusReturn} from "../focus-keeper";

/**
 * A modal dialog on the native <dialog>, so the browser keeps focus inside it and Escape asks to close it. Mount it
 * while it is wanted (its content mounts and unmounts with it), or drive it with `open`. Focus returns to the control
 * that opened it, or to `returnTo` when that control is gone (a closed menu).
 *
 * `actions` says how it is dismissed. "close-button" (the default) puts a × beside the title. "footer" ends it with
 * buttons: with a `confirmLabel` it asks to confirm, Cancel first and focused, then the confirm button; without one it
 * has a single Close, focused. "none" leaves the buttons to its content (a form with its own Save and Cancel).
 * `headerActions` sit beside the title; `headerFooter` holds content below it inside the header.
 */
export function Dialog({open = true, title, context, children, onClose, confirmLabel, confirmVariant = "default", confirmBusy = false, onConfirm, actions = "close-button", returnTo, dialogRef, className, headerActions, headerFooter}: {open?: boolean; title: string; context?: ReactNode; children?: ReactNode;
  onClose: () => void; confirmLabel?: string; confirmVariant?: "default" | "destructive"; confirmBusy?: boolean; onConfirm?: () => void; actions?: "close-button" | "footer" | "none"; returnTo?: RefObject<HTMLElement | null>; dialogRef?: RefObject<HTMLElement | null>; className?: string; headerActions?: ReactNode; headerFooter?: ReactNode}) {
  const ref = useRef<HTMLDialogElement>(null);
  const closeRef = useRef<HTMLButtonElement>(null);
  const titleID = useId();
  const tabLoop = useTabLoop();
  useEffect(() => {
    const dialog = ref.current;
    if (!open || !dialog) return;
    const opener = document.activeElement as HTMLElement | null;
    const returnTarget = returnTo?.current ?? opener;
    const returnFocus = captureFocusReturn(document, returnTarget);
    const frame = document.querySelector<HTMLElement>(".authenticated-content");
    // The page behind a modal dialog is inert, which the main landmark also says in the DOM (as it did for the panels this replaced).
    const main = document.querySelector<HTMLElement>("main");
    const mainWasInert = main?.inert ?? false;
    if (main) main.inert = true;
    const repairFocus = () => {
      if (!frame?.hasAttribute("inert")) return;
      const target = frame.parentElement?.querySelector<HTMLElement>(".auth-overlay button, .auth-overlay a");
      if (target && document.activeElement !== target) target.focus();
    };
    const guardFocus = () => repairFocus();
    const sync = () => {
      if (frame?.hasAttribute("inert")) {
        if (dialog.open) dialog.close();
        requestAnimationFrame(() => requestAnimationFrame(repairFocus));
      }
      else if (!dialog.open) {
        dialog.showModal();
        // P-8: header actions such as Reload precede Close in DOM order;
        // native dialog focus alone would select those actions instead.
        closeRef.current?.focus();
      }
    };
    document.addEventListener("focusin", guardFocus, true);
    sync();
    const observer = frame ? new MutationObserver(sync) : undefined;
    if (frame) observer!.observe(frame, {attributes: true, attributeFilter: ["inert"]});
    return () => {
      const shouldReturn = dialog.contains(document.activeElement) || focusLost();
      document.removeEventListener("focusin", guardFocus, true);
      observer?.disconnect();
      if (main) main.inert = mainWasInert;
      if (dialog.open) dialog.close();
      const target = returnTo?.current ?? returnTarget;
      // Restore before a generic keeper frame can act; unavailable targets use
      // their captured place, rather than the now-removed dialog's contents.
      if (shouldReturn || focusLost()) returnFocus(target);
    };
  }, [open]);
  useEffect(() => {
    if (dialogRef) dialogRef.current = ref.current;
    return () => { if (dialogRef) dialogRef.current = null; };
  }, [dialogRef]);
  const content = <dialog ref={ref} className={`ui-dialog${className ? ` ${className}` : ""}`} aria-labelledby={titleID}
    onClick={(event) => { event.stopPropagation(); if (event.target === event.currentTarget) onClose(); }}
    onCancel={(event) => { event.preventDefault(); event.stopPropagation(); onClose(); }} {...tabLoop}>
    <header><div className="ui-dialog-heading"><h2 id={titleID} title={title}>{title}</h2>{context !== undefined && <p className="ui-dialog-context">{context}</p>}</div>{headerActions}
      {actions === "close-button" && <IconButton ref={closeRef} icon="close" label="Close" variant="ghost" onClick={onClose} />}{headerFooter !== undefined && <div className="ui-dialog-header-footer">{headerFooter}</div>}</header>
    {children}
    {actions === "footer" && <div className="dialog-actions">
      <Button variant="outline" autoFocus onClick={onClose}>{confirmLabel ? "Cancel" : "Close"}</Button>
      {confirmLabel && onConfirm && <Button variant={confirmVariant} disabled={confirmBusy} onClick={onConfirm}>{confirmLabel}</Button>}
    </div>}
  </dialog>;
  return typeof document === "undefined" ? content : createPortal(content, document.body);
}
