import {useEffect, useLayoutEffect, useRef, useState, type RefObject} from "react";

// CO-25 / F-1: after the answer to a Send, the text box takes focus when the person had focus in the composer and focus is now
// still in the composer (the keeper lent it to the form or gave it back to Send, P-10) or on the page itself. Focus the person
// moved elsewhere during the send stays there.
export function refocusAfterSend(form: Element, doc: Document, focusedInComposer: boolean): boolean {
  if (!focusedInComposer) return false;
  const active = doc.activeElement;
  return active === null || active === doc.body || form.contains(active);
}

/** CO-25 / CP-12: consume a send's focus intent on the enabled render. */
export function useComposerSendFocus(field: RefObject<HTMLTextAreaElement | null>) {
  const pending = useRef<{form: Element; field: HTMLTextAreaElement; answered: boolean} | undefined>(undefined);
  const [, renderAnswer] = useState(0);
  useEffect(() => {
    const moved = (event: FocusEvent) => {
      const intent = pending.current;
      if (intent && event.target !== document.body && !intent.form.contains(event.target as Node)) pending.current = undefined;
    };
    document.addEventListener("focusin", moved, true);
    return () => { pending.current = undefined; document.removeEventListener("focusin", moved, true); };
  }, []);
  useLayoutEffect(() => {
    const intent = pending.current;
    if (!intent) return;
    if (field.current !== intent.field || !intent.form.isConnected || !refocusAfterSend(intent.form, intent.form.ownerDocument, true)) {
      pending.current = undefined; return;
    }
    if (!intent.answered || intent.field.disabled) return;
    pending.current = undefined;
    intent.field.focus();
  });
  return (form?: Element | null) => {
    const control = field.current;
    if (!form || !control || !form.contains(form.ownerDocument.activeElement)) return () => {};
    const intent = {form, field: control, answered: false};
    pending.current = intent;
    return () => {
      if (pending.current !== intent) return;
      intent.answered = true;
      renderAnswer(value => value + 1);
    };
  };
}
