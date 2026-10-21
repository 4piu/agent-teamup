import {useRef, type FocusEvent as ReactFocusEvent, type KeyboardEvent as ReactKeyboardEvent} from "react";

const focusable = 'a[href],button:not([disabled]),input:not([disabled]),select:not([disabled]),textarea:not([disabled]),[tabindex]:not([tabindex="-1"])';

/** The controls Tab really visits inside `dialog`, in order: rendered, not tabindex -1, and one radio per group (the checked one). */
export function tabbables(dialog: HTMLElement): HTMLElement[] {
  return [...dialog.querySelectorAll<HTMLElement>(focusable)].filter((element) => {
    if (element.tabIndex < 0 || element.getClientRects().length === 0) return false;
    if (element instanceof HTMLInputElement && element.type === "radio" && element.name && !element.checked) {
      return ![...dialog.querySelectorAll<HTMLInputElement>(`input[type="radio"]`)].some((other) => other.name === element.name && other.checked);
    }
    return true;
  });
}

/** Whether focus has fallen to the page (the control that had it is gone). */
export const focusLost = () => document.activeElement === document.body || document.activeElement === null;

/**
 * Where focus goes when the control it should return to no longer exists (contract A5): the first control of the dialog still
 * open, else the composer of the channel shown, else that channel's heading. Never the page body.
 */
export function focusFallback(): void {
  const open = [...document.querySelectorAll<HTMLElement>("dialog[open]")].at(-1);
  const target = (open ? tabbables(open)[0] : undefined) ?? document.querySelector<HTMLElement>("#composer-text:not(:disabled)") ?? document.querySelector<HTMLElement>("#messages-heading");
  target?.focus();
}

/**
 * Keeps Tab and Shift+Tab inside a modal dialog. A native modal dialog makes the page behind it inert, but Tab past its last
 * control still leaves the document for the browser. The loop wraps in the key handler when it can see the end, and, because
 * the browser's own order has cases it cannot predict (radio groups, scroll boxes), it also brings focus back if a Tab press
 * takes it out of the dialog.
 */
export function useTabLoop() {
  const pressed = useRef<1 | -1 | 0>(0);
  return {
    onKeyDown(event: ReactKeyboardEvent<HTMLElement>) {
      // A portalled child (the image viewer opened from Settings) bubbles its events here through the React tree.
      if (event.key !== "Tab" || !event.currentTarget.contains(event.target as Node)) return;
      pressed.current = event.shiftKey ? -1 : 1;
      const dialog = event.currentTarget, controls = tabbables(dialog);
      if (controls.length === 0) { event.preventDefault(); dialog.focus(); return; }
      const first = controls[0], last = controls[controls.length - 1], active = document.activeElement;
      if (event.shiftKey && (active === first || !dialog.contains(active))) { event.preventDefault(); last.focus(); }
      else if (!event.shiftKey && (active === last || !dialog.contains(active))) { event.preventDefault(); first.focus(); }
    },
    onKeyUp(event: ReactKeyboardEvent<HTMLElement>) { if (event.key === "Tab" && event.currentTarget.contains(event.target as Node)) pressed.current = 0; },
    onBlur(event: ReactFocusEvent<HTMLElement>) {
      const direction = pressed.current, dialog = event.currentTarget, next = event.relatedTarget;
      if (direction === 0 || !dialog.contains(event.target as Node) || (next instanceof Node && dialog.contains(next))) return;
      const controls = tabbables(dialog), target = direction > 0 ? controls[0] : controls[controls.length - 1];
      queueMicrotask(() => { if (!dialog.contains(document.activeElement)) target?.focus(); });
    }
  };
}
