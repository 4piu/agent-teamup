import {useEffect, useRef, useState, type ReactNode, type RefObject} from "react";
import {Dialog as DialogPart, DialogContent, DialogFooter, DialogTitle} from "@/components/ui/dialog";
import {useT} from "../i18n";
import {Button} from "./button";
import {IconButton} from "./icon-button";
import {focusLost} from "./focus-return";
import {captureFocusReturn} from "../focus-keeper";
import {useClosing, useReleaseClosed} from "../presence";

/** The side panels and the viewers keep their own layout until their screens are rebuilt; they take no dialog chrome. */
const panelClass = /\b(details-panel|worker-conversation-panel|conversation-panel|image-viewer|file-viewer)\b/;
/** The panels that slide in from the edge rather than appear in the middle. */
const drawerClass = /\b(details-panel|worker-conversation-panel|conversation-panel)\b/;

/** How many dialogs hold the page behind them inert. */
let modalCount = 0;
/** What the page's main landmark held before the first dialog took it. Base UI's own transient mark (a modal still closing) is its to remove, not ours to restore. */
let mainBefore = false;

/**
 * A modal dialog on the shadcn dialog (Base UI), which keeps focus inside it, makes the page behind it inert and asks to close it on
 * Escape or a click outside. Mount it while it is wanted (its content mounts and unmounts with it), or drive it with `open`. Focus
 * returns to the control that opened it, or to `returnTo` when that control is gone (a closed menu).
 *
 * `actions` says how it is dismissed. "close-button" (the default) puts a × beside the title. "footer" ends it with
 * buttons: with a `confirmLabel` it asks to confirm, Cancel first and focused, then the confirm button; without one it
 * has a single Close, focused. "none" leaves the buttons to its content (a form with its own Save and Cancel).
 * `headerActions` sit beside the title; `headerFooter` holds content below it inside the header.
 */
export function Dialog({open: wanted = true, title, context, children, onClose, confirmLabel, confirmVariant = "default", confirmBusy = false, onConfirm, actions = "close-button", returnTo, dialogRef, className, headerActions, headerFooter}: {open?: boolean; title: string; context?: ReactNode; children?: ReactNode;
  onClose: () => void; confirmLabel?: string; confirmVariant?: "default" | "destructive"; confirmBusy?: boolean; onConfirm?: () => void; actions?: "close-button" | "footer" | "none"; returnTo?: RefObject<HTMLElement | null>; dialogRef?: RefObject<HTMLElement | null>; className?: string; headerActions?: ReactNode; headerFooter?: ReactNode}) {
  const t = useT();
  const closing = useClosing();
  const open = wanted && !closing;
  const release = useReleaseClosed();
  const popup = useRef<HTMLDivElement>(null);
  const closeRef = useRef<HTMLButtonElement>(null);
  // The page's frame is inert while the connection overlay is up; the dialog stays mounted but hidden until the frame is live again.
  const [suspended, setSuspended] = useState(false);
  useEffect(() => {
    if (!open) return;
    const opener = document.activeElement as HTMLElement | null;
    const returnTarget = returnTo?.current ?? opener;
    const returnFocus = captureFocusReturn(document, returnTarget);
    const frame = document.querySelector<HTMLElement>(".authenticated-content");
    // The page behind a modal dialog is inert, which the main landmark also says in the DOM (as it did for the panels this replaced).
    const main = document.querySelector<HTMLElement>("main");
    if (main) {if (modalCount++ === 0) mainBefore = Boolean(main.inert) && !main.hasAttribute("data-base-ui-inert");main.inert = true;}
    const repairFocus = () => {
      if (!frame?.hasAttribute("inert")) return;
      const target = frame.parentElement?.querySelector<HTMLElement>(".auth-overlay button, .auth-overlay a");
      if (target && document.activeElement !== target) target.focus();
    };
    const guardFocus = () => repairFocus();
    const sync = () => {
      const blocked = Boolean(frame?.hasAttribute("inert"));
      setSuspended(blocked);
      if (blocked) requestAnimationFrame(() => requestAnimationFrame(repairFocus));
    };
    document.addEventListener("focusin", guardFocus, true);
    sync();
    const observer = frame ? new MutationObserver(sync) : undefined;
    if (frame) observer!.observe(frame, {attributes: true, attributeFilter: ["inert"]});
    return () => {
      const shouldReturn = Boolean(popup.current?.contains(document.activeElement)) || focusLost();
      document.removeEventListener("focusin", guardFocus, true);
      observer?.disconnect();
      // Only the last open dialog gives the page back, as it was before the first took it (a drawer may have held it inert).
      if (main && --modalCount === 0) main.inert = mainBefore;
      const target = returnTo?.current ?? returnTarget;
      // Restore before a generic keeper frame can act; unavailable targets use
      // their captured place, rather than the now-removed dialog's contents.
      if (shouldReturn || focusLost()) returnFocus(target);
    };
  }, [open]);
  useEffect(() => {
    if (dialogRef) dialogRef.current = popup.current;
    return () => { if (dialogRef) dialogRef.current = null; };
  }, [dialogRef]);
  const shown = open && !suspended;
  // Close mirrors open: the part stays on the page, closing, until the kit says its close motion has ended.
  const [onPage, setOnPage] = useState(shown);
  if (shown && !onPage) setOnPage(true);
  return <DialogPart open={shown} onOpenChange={(next) => { if (!next) onClose(); }} onOpenChangeComplete={(next) => { if (!next) {setOnPage(false);release();} }}>
    <DialogContent ref={popup} panel={panelClass.test(className ?? "")} className={drawerClass.test(className ?? "") ? `${className} drawer` : className} inert={!shown || undefined} {...({open: (shown || onPage) || undefined})}
      // header actions such as Reload precede Close in DOM order, so the contracted control takes focus on open, not the first one.
      initialFocus={() => closeRef.current ?? popup.current?.querySelector<HTMLElement>("[data-autofocus]") ?? true} finalFocus={false}
      onClick={(event) => event.stopPropagation()}>
      <div className="ui-dialog-header"><div className="ui-dialog-heading"><DialogTitle title={title}><bdi dir="auto">{title}</bdi></DialogTitle>{context !== undefined && <p className="ui-dialog-context text-sm text-muted-foreground">{context}</p>}</div>{headerActions}
        {actions === "close-button" && <IconButton ref={closeRef} icon="close" label={t("ui.close")} variant="ghost" onClick={onClose} />}{headerFooter !== undefined && <div className="ui-dialog-header-footer">{headerFooter}</div>}</div>
      {children}
      {actions === "footer" && <DialogFooter className="dialog-actions">
        <Button variant="outline" autoFocus data-autofocus onClick={onClose}>{confirmLabel ? t("ui.cancel") : t("ui.close")}</Button>
        {confirmLabel && onConfirm && <Button variant={confirmVariant} disabled={confirmBusy} onClick={onConfirm}>{confirmLabel}</Button>}
      </DialogFooter>}
    </DialogContent>
  </DialogPart>;
}
