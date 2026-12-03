/** A physical horizontal delta pointing toward the inline end. */
export const inlineSign = (direction: string) => direction === "rtl" ? -1 : 1;

export function tabIndexForKey(key: string, current: number, count: number, direction: string): number {
  if (key === "Home") return 0;
  if (key === "End") return count - 1;
  if (key !== "ArrowRight" && key !== "ArrowLeft") return -1;
  const step = (key === "ArrowRight" ? 1 : -1) * inlineSign(direction);
  return (current + step + count) % count;
}

export function inlineScrollEdges(element: HTMLElement, direction: string) {
  // Browsers report negative scrollLeft from the right edge in RTL. Ignore elastic overscroll.
  const position = element.scrollLeft * inlineSign(direction);
  const end = element.scrollWidth - element.clientWidth;
  return {before: position > 1, after: position < end - 1};
}

export function onVerticalScrollbar(element: HTMLElement, x: number): boolean {
  const box = element.getBoundingClientRect();
  const left = box.left + element.clientLeft;
  return x < left || x >= left + element.clientWidth;
}
