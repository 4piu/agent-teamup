// RC-2: keep the caret's line inside a text box that scrolls.

/** The least scroll change that puts the line [top, bottom] inside the view; the current scroll when it already is. */
export function scrollToShow(scrollTop: number, viewHeight: number, top: number, bottom: number): number {
  if (top < scrollTop) return top;
  if (bottom > scrollTop + viewHeight) return Math.max(0, bottom - viewHeight);
  return scrollTop;
}

const MIRRORED = ["unicodeBidi", "fontFamily", "fontSize", "fontStyle", "fontWeight", "fontVariant", "letterSpacing", "lineHeight", "textTransform", "textIndent",
  "paddingTop", "paddingRight", "paddingBottom", "paddingLeft", "tabSize"] as const;

/**
 * Whether an edit added or removed exactly one ordinary character at the caret (not a line break) with nothing selected: the caret then
 * stays on its line unless that line wraps, and the browser keeps it in view itself. `caret` is the caret's offset after the edit.
 */
export function oneOrdinaryCharacter(before: string, after: string, caret: number, collapsed: boolean): boolean {
  if (!collapsed) return false;
  if (after.length === before.length + 1) return after[caret - 1] !== "\n" && after.slice(0, caret - 1) + after.slice(caret) === before;
  if (before.length === after.length + 1) return before[caret] !== "\n" && before.slice(0, caret) + before.slice(caret + 1) === after;
  return false;
}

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
  mirror.style.direction = style.direction;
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

/**
 * Scroll the text box by the least amount that shows the caret's line; does nothing when the box doesn't scroll. With a caret mirror
 * (AT-448) the text is written first and every read comes after, so the page is laid out once, where a fresh mirror took two. When the
 * mirror's text is already current (`textWritten`, from its own resize observer) nothing is written and the reads need no new layout.
 */
export function keepCaretInView(element: HTMLTextAreaElement, caretMirror?: TextMirror, textWritten = false): void {
  if (!textWritten) caretMirror?.setText();
  if (element.scrollHeight <= element.clientHeight + 1) return;
  const style = getComputedStyle(element);
  let top: number, bottom: number;
  if (caretMirror) {
    if (caretMirror.node.style.direction !== style.direction) caretMirror.node.style.direction = style.direction;
    bottom = caretMirror.node.getBoundingClientRect().height - parseFloat(style.paddingBottom || "0");
    top = bottom - (parseFloat(style.lineHeight) || parseFloat(style.fontSize) * 1.2 || 16);
  } else ({top, bottom} = caretLine(element));
  // The line plus the box's inner padding on each side stays visible: the first line scrolls to the very top, the last to the bottom.
  const next = scrollToShow(element.scrollTop, element.clientHeight, top - parseFloat(style.paddingTop || "0"), bottom + parseFloat(style.paddingBottom || "0"));
  if (next !== element.scrollTop) element.scrollTop = next;
}

/**
 * AT-448: a hidden copy of the text box's text with the same typography and width. Its height changes exactly when the number of lines
 * does, and a ResizeObserver reports that after layout, so a keystroke that keeps the line count costs the page no forced layout. The
 * copy is only written here; nothing on the keystroke's path reads its size. With `toCaret` it holds the text up to the caret instead, which
 * the caret follower measures.
 */
export interface TextMirror {node: HTMLDivElement; sync: () => void; setText: () => void; dispose: () => void}
export function createTextMirror(element: HTMLTextAreaElement, toCaret = false): TextMirror {
  const doc = element.ownerDocument;
  const node = doc.createElement("div");
  node.setAttribute("aria-hidden", "true");
  node.dir = "auto";
  Object.assign(node.style, {position: "fixed", visibility: "hidden", pointerEvents: "none", top: "0", left: "-9999px", height: "auto", overflow: "hidden",
    whiteSpace: "pre-wrap", overflowWrap: "break-word", boxSizing: "border-box"});
  doc.body.appendChild(node);
  return {
    node,
    // The style and the width are read here, where the page has just been laid out (a resize observer or the first bind), never per key.
    sync: () => {
      const style = doc.defaultView!.getComputedStyle(element);
      for (const key of MIRRORED) (node.style as unknown as Record<string, string>)[key] = style[key];
      // The box's text width is fractional where `clientWidth` is rounded; a copy a fraction wider breaks its lines at other words.
      const rect = element.getBoundingClientRect().width;
      const borders = (parseFloat(style.borderLeftWidth) || 0) + (parseFloat(style.borderRightWidth) || 0);
      const scrollbar = Math.max(0, element.offsetWidth - element.clientWidth - borders);
      node.style.width = `${rect > 0 ? rect - borders - scrollbar : element.clientWidth}px`;
    },
    // A marker keeps an empty last line (a text ending in a newline) as tall as it is in the box. After a space at the end of a line it would
    // wrap to a new line the box does not have (the box lets that space hang until the next word), so the text copy has none there.
    setText: () => {
      const text = toCaret ? element.value.slice(0, caretOffset(element.selectionStart, element.selectionEnd, element.selectionDirection ?? "none")) : element.value;
      node.textContent = toCaret || text.endsWith("\n") ? `${text}\u200b` : text;
    },
    dispose: () => node.remove(),
  };
}
