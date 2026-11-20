// RC-2: keep the caret's line inside a text box that scrolls.

/** The least scroll change that puts the line [top, bottom] inside the view; the current scroll when it already is. */
export function scrollToShow(scrollTop: number, viewHeight: number, top: number, bottom: number): number {
  if (top < scrollTop) return top;
  if (bottom > scrollTop + viewHeight) return Math.max(0, bottom - viewHeight);
  return scrollTop;
}

const MIRRORED = ["boxSizing", "fontFamily", "fontSize", "fontStyle", "fontWeight", "fontVariant", "letterSpacing", "lineHeight", "textTransform", "textIndent",
  "paddingTop", "paddingRight", "paddingBottom", "paddingLeft", "borderTopWidth", "borderRightWidth", "borderBottomWidth", "borderLeftWidth", "tabSize"] as const;

/** The caret's line (top and bottom in scroll coordinates), measured on a hidden copy of the text up to the caret. */
export function caretLine(element: HTMLTextAreaElement): {top: number; bottom: number} {
  const doc = element.ownerDocument;
  const style = doc.defaultView!.getComputedStyle(element);
  const mirror = doc.createElement("div");
  for (const key of MIRRORED) (mirror.style as unknown as Record<string, string>)[key] = style[key];
  Object.assign(mirror.style, {position: "absolute", visibility: "hidden", top: "0", left: "-9999px", height: "auto", overflow: "hidden",
    whiteSpace: "pre-wrap", overflowWrap: "break-word", width: `${element.clientWidth + parseFloat(style.borderLeftWidth || "0") + parseFloat(style.borderRightWidth || "0")}px`});
  mirror.textContent = element.value.slice(0, element.selectionEnd);
  const marker = doc.createElement("span");
  marker.textContent = "​";
  mirror.appendChild(marker);
  doc.body.appendChild(mirror);
  const lineHeight = parseFloat(style.lineHeight) || parseFloat(style.fontSize) * 1.2 || 16;
  const top = marker.offsetTop - parseFloat(style.borderTopWidth || "0");
  mirror.remove();
  return {top, bottom: top + lineHeight};
}

/** Scroll the text box by the least amount that shows the caret's line; does nothing when the box doesn't scroll. */
export function keepCaretInView(element: HTMLTextAreaElement): void {
  if (element.scrollHeight <= element.clientHeight + 1) return;
  const {top, bottom} = caretLine(element);
  const next = scrollToShow(element.scrollTop, element.clientHeight, top, bottom + parseFloat(getComputedStyle(element).paddingBottom || "0") * (element.selectionEnd === element.value.length ? 1 : 0));
  if (next !== element.scrollTop) element.scrollTop = next;
}
