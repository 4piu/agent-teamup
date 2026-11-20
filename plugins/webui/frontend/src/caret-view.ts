// RC-2: keep the caret's line inside a text box that scrolls.

/** The least scroll change that puts the line [top, bottom] inside the view; the current scroll when it already is. */
export function scrollToShow(scrollTop: number, viewHeight: number, top: number, bottom: number): number {
  if (top < scrollTop) return top;
  if (bottom > scrollTop + viewHeight) return Math.max(0, bottom - viewHeight);
  return scrollTop;
}

const MIRRORED = ["fontFamily", "fontSize", "fontStyle", "fontWeight", "fontVariant", "letterSpacing", "lineHeight", "textTransform", "textIndent",
  "paddingTop", "paddingRight", "paddingBottom", "paddingLeft", "tabSize"] as const;

/** Where the caret is: a backward selection (made upwards) has it at its start, any other at its end. */
export function caretOffset(selectionStart: number, selectionEnd: number, direction: string): number {
  return direction === "backward" ? selectionStart : selectionEnd;
}

/** The caret's line (top and bottom in scroll coordinates), measured on a hidden copy of the text up to the caret. */
export function caretLine(element: HTMLTextAreaElement): {top: number; bottom: number} {
  const doc = element.ownerDocument;
  const style = doc.defaultView!.getComputedStyle(element);
  const mirror = doc.createElement("div");
  for (const key of MIRRORED) (mirror.style as unknown as Record<string, string>)[key] = style[key];
  Object.assign(mirror.style, {position: "absolute", visibility: "hidden", top: "0", left: "-9999px", height: "auto", overflow: "hidden",
    whiteSpace: "pre-wrap", overflowWrap: "break-word", boxSizing: "border-box", width: `${element.clientWidth}px`});
  mirror.textContent = element.value.slice(0, caretOffset(element.selectionStart, element.selectionEnd, element.selectionDirection ?? "none"));
  const marker = doc.createElement("span");
  marker.textContent = "​";
  mirror.appendChild(marker);
  doc.body.appendChild(mirror);
  const lineHeight = parseFloat(style.lineHeight) || parseFloat(style.fontSize) * 1.2 || 16;
  // The line's bottom is the mirror's content height with the text up to the caret: line boxes stack exactly, at any leading, where the
  // marker's own rectangle sits half the leading below the line's top. The mirror has the box's padding box (clientWidth, no border), so
  // its top is the padding edge, where the box's scroll content starts; the rectangle is fractional where scrollHeight would round.
  const bottom = mirror.getBoundingClientRect().height - parseFloat(style.paddingBottom || "0");
  const top = bottom - lineHeight;
  mirror.remove();
  return {top, bottom};
}

/** Scroll the text box by the least amount that shows the caret's line; does nothing when the box doesn't scroll. */
export function keepCaretInView(element: HTMLTextAreaElement): void {
  if (element.scrollHeight <= element.clientHeight + 1) return;
  const {top, bottom} = caretLine(element);
  const style = getComputedStyle(element);
  // The line plus the box's inner padding on each side stays visible: the first line scrolls to the very top, the last to the bottom.
  const next = scrollToShow(element.scrollTop, element.clientHeight, top - parseFloat(style.paddingTop || "0"), bottom + parseFloat(style.paddingBottom || "0"));
  if (next !== element.scrollTop) element.scrollTop = next;
}
