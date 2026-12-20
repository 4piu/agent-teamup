// keep the caret's line inside the message box when it scrolls.

/** The least scroll change that puts the line [top, bottom] inside the view; the current scroll when it already is. */
export function scrollToShow(scrollTop: number, viewHeight: number, top: number, bottom: number): number {
  if (top < scrollTop) return top;
  if (bottom > scrollTop + viewHeight) return Math.max(0, bottom - viewHeight);
  return scrollTop;
}


/**
 * The scroll position that shows the line the range (the caret) is on, by the least change: the line plus the box's inner padding on each
 * side stays visible, so the first line scrolls to the very top and the last to the bottom. A caret whose rectangle the browser can't
 * give (an empty line in some engines) leaves the scroll as it is.
 */
export function composerRangeInView(element: HTMLElement, range: Range): number {
  const rect = range.getClientRects?.()[0] ?? range.getBoundingClientRect?.();
  if (!rect || rect.height === 0) return element.scrollTop;
  const style = getComputedStyle(element), box = element.getBoundingClientRect();
  // the glyphs' rectangle is shorter than the line it sits in: the line is as tall as the box's line height, with the glyphs centred in it.
  const lineHeight = parseFloat(style.lineHeight) || rect.height, lineTop = rect.top - (lineHeight - rect.height) / 2;
  const top = lineTop - (box.top + element.clientTop) + element.scrollTop, bottom = top + lineHeight;
  return scrollToShow(element.scrollTop, element.clientHeight, top - parseFloat(style.paddingTop || "0"), bottom + parseFloat(style.paddingBottom || "0"));
}
