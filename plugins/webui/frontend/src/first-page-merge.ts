/**
 * The first page of a list read again, joined to the rows already loaded (P-5, P-6). The fresh page replaces the loaded rows
 * down to its last row that the list already held; everything loaded after that row stays, in order, so a row that moved past
 * the page boundary is not lost. A fresh page that shares no row with the list starts it again. Returns the rows and whether
 * the loaded tail was kept (its continuation cursor is then still the right one).
 */
export function joinFirstPage<T>(loaded: readonly T[], fresh: readonly T[], id: (row: T) => string): {rows: T[]; keptTail: boolean; overlapped: boolean} {
  const held = new Map(loaded.map((row, index) => [id(row), index]));
  let last = -1;
  for (const row of fresh) last = Math.max(last, held.get(id(row)) ?? -1);
  const tail = last < 0 ? [] : loaded.slice(last + 1);
  return {rows: [...fresh, ...tail], keptTail: tail.length > 0, overlapped: last >= 0};
}

/**
 * Past the limit the far end drops, back to the last row the list can continue after. `cursorAfter` gives the cursor that
 * continues after a row, when there is one; paging then reads the dropped rows again.
 */
export function trimFarEnd<T, C>(rows: T[], limit: number, cursorAfter: (row: T) => C | undefined): {rows: T[]; cursor?: C} | undefined {
  if (rows.length <= limit) return undefined;
  for (let index = limit - 1; index >= 0; index--) {
    const cursor = cursorAfter(rows[index]);
    if (cursor !== undefined) return {rows: rows.slice(0, index + 1), cursor};
  }
  return undefined;
}

/** The nearest ancestor that scrolls. */
export function scrollParent(element: HTMLElement | null): HTMLElement | undefined {
  let node = element?.parentElement ?? null;
  while (node && !/(auto|scroll)/.test(getComputedStyle(node).overflowY)) node = node.parentElement;
  return node ?? undefined;
}

/**
 * Rows dropped from the start of a list that the reader is scrolled down: how far the first kept row sits below the first
 * row, so the scroll position can follow and the reader stays on the same rows.
 */
export function slideShift(list: HTMLElement | null, dropped: number): {scroller: HTMLElement; shift: number} | undefined {
  const scroller = scrollParent(list);
  const first = list?.children[0] as HTMLElement | undefined, kept = list?.children[dropped] as HTMLElement | undefined;
  if (!scroller || !first || !kept || dropped <= 0) return undefined;
  return {scroller, shift: kept.offsetTop - first.offsetTop};
}
