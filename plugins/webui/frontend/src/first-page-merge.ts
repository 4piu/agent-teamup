/**
 * The first page of a list read again, joined to the rows already loaded (P-5, P-6). The fresh page replaces the loaded rows
 * down to its last row that the list already held; everything loaded after that row stays, in order, so a row that moved past
 * the page boundary is not lost. A fresh page that shares no row with the list starts it again. Returns the rows and whether
 * the loaded tail was kept (its continuation cursor is then still the right one).
 */
export function joinFirstPage<T>(loaded: readonly T[], fresh: readonly T[], id: (row: T) => string, limit: number): {rows: T[]; keptTail: boolean} {
  const held = new Map(loaded.map((row, index) => [id(row), index]));
  let last = -1;
  for (const row of fresh) last = Math.max(last, held.get(id(row)) ?? -1);
  const tail = last < 0 ? [] : loaded.slice(last + 1);
  // Over the limit the list starts again from the fresh page, so no cursor ever points past a dropped row.
  if (fresh.length + tail.length > limit) return {rows: [...fresh], keptTail: false};
  return {rows: [...fresh, ...tail], keptTail: tail.length > 0};
}
