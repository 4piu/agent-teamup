// keep the caret's line inside the message box when it scrolls.

/** The least scroll change that puts the line [top, bottom] inside the view; the current scroll when it already is. */
export function scrollToShow(scrollTop: number, viewHeight: number, top: number, bottom: number): number {
  if (top < scrollTop) return top;
  if (bottom > scrollTop + viewHeight) return Math.max(0, bottom - viewHeight);
  return scrollTop;
}


/**
 * The rectangle of the caret. On an empty line the browser gives a collapsed range no rectangle, and then the line's own block, one line
 * tall, stands for it: without it the browser's own scroll leaves the line short of its bottom padding.
 */
function caretRect(range: Range, lineHeight: number): {top: number; height: number} | undefined {
  const rect = range.getClientRects?.()[0] ?? range.getBoundingClientRect?.();
  if (rect && rect.height > 0) return rect;
  const node = range.endContainer, block = node.nodeType === 1 ? node as Element : node.parentElement;
  const blockRect = block?.getBoundingClientRect?.();
  return blockRect && lineHeight > 0 && blockRect.height > 0 && blockRect.height <= lineHeight * 1.5 ? blockRect : undefined;
}

/**
 * The scroll position that shows the line the range (the caret) is on, by the least change: the line plus the box's inner padding on each
 * side stays visible, so the first line scrolls to the very top and the last to the bottom. A caret whose rectangle the browser can't
 * give at all leaves the scroll as it is.
 */
export function composerRangeInView(element: HTMLElement, range: Range): number {
  const style = getComputedStyle(element), box = element.getBoundingClientRect();
  const styledLineHeight = parseFloat(style.lineHeight) || 0;
  const rect = caretRect(range, styledLineHeight);
  if (!rect) return element.scrollTop;
  const lineHeight = styledLineHeight || rect.height;
  // the glyphs' rectangle is shorter than the line it sits in: the line is as tall as the box's line height, with the glyphs centred in it.
  const lineTop = rect.top - (lineHeight - rect.height) / 2;
  const top = lineTop - (box.top + element.clientTop) + element.scrollTop, bottom = top + lineHeight;
  return scrollToShow(element.scrollTop, element.clientHeight, top - parseFloat(style.paddingTop || "0"), bottom + parseFloat(style.paddingBottom || "0"));
}
