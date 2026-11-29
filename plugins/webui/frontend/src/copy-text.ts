export async function copyText(text: string): Promise<void> {
  const clipboard = navigator.clipboard;
  if (typeof clipboard?.writeText === "function") {
    await clipboard.writeText(text);
    return;
  }

  const active = document.activeElement;
  const field = document.createElement("textarea");
  field.value = text;
  field.readOnly = true;
  field.tabIndex = -1;
  Object.assign(field.style, {position: "fixed", top: "0", left: "0", opacity: "0", pointerEvents: "none"});
  // Keep focus inside the dialog when copying from a modal.
  (active?.closest("dialog, [role='dialog'], [role='alertdialog']") ?? document.body).append(field);
  try {
    field.focus({preventScroll: true});
    field.select();
    field.setSelectionRange(0, field.value.length);
    if (!document.execCommand?.("copy")) throw new Error("Copy failed");
  } finally {
    field.remove();
    if (active instanceof HTMLElement) active.focus({preventScroll: true});
  }
}
