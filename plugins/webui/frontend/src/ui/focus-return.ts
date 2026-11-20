import {openModalSelector} from "./modal";

const focusable = 'a[href],button:not([disabled]),input:not([disabled]),select:not([disabled]),textarea:not([disabled]),[tabindex]:not([tabindex="-1"])';

/** The controls Tab really visits inside `container`, in order: rendered and not tabindex -1. */
export function tabbables(container: HTMLElement): HTMLElement[] {
  return [...container.querySelectorAll<HTMLElement>(focusable)].filter((element) => element.tabIndex >= 0 && element.getClientRects().length > 0);
}

/** Whether focus has fallen to the page (the control that had it is gone). */
export const focusLost = () => document.activeElement === document.body || document.activeElement === null;

/**
 * Where focus goes when the control it should return to no longer exists (contract A5): the first control of the dialog still
 * open, else the composer of the channel shown, else that channel's heading. Never the page body. (Keeping focus inside a dialog
 * is the dialog's own: the shadcn dialog, on Base UI.)
 */
export function focusFallback(): void {
  const open = [...document.querySelectorAll<HTMLElement>(openModalSelector)].at(-1);
  const target = (open ? tabbables(open)[0] : undefined) ?? document.querySelector<HTMLElement>("#composer-text:not(:disabled)") ?? document.querySelector<HTMLElement>("#messages-heading");
  target?.focus();
}
