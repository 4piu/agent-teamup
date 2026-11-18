// CO-25 / F-1: after the answer to a Send, the text box takes focus when the person had focus in the composer and focus is now
// still in the composer (the keeper lent it to the form or gave it back to Send, P-10) or on the page itself. Focus the person
// moved elsewhere during the send stays there.
export function refocusAfterSend(form: Element, doc: Document, focusedInComposer: boolean): boolean {
  if (!focusedInComposer) return false;
  const active = doc.activeElement;
  return active === null || active === doc.body || form.contains(active);
}

/** React may commit the enabled field after the answer's first animation frame. */
export function returnFocusAfterSend(form: Element, field: HTMLTextAreaElement): void {
  const restore = () => {
    if (!form.isConnected || !field.isConnected || !refocusAfterSend(form, form.ownerDocument, true)) return;
    if (field.disabled) { requestAnimationFrame(restore); return; }
    field.focus();
  };
  requestAnimationFrame(restore);
}
