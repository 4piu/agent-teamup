import type {Message} from "./types";
import {messageWindowLimit} from "./state";

export interface BookmarkEntry {bookmarked_at: string; message: Message}
export interface BookmarkPage {bookmarks: BookmarkEntry[]; next_before: string | null}
export interface BookmarkWindow extends BookmarkPage {
  /** Opaque cursors at observed page boundaries, for cutting the oldest end. */
  afterRow: Map<string, string>;
}

const position = (row: BookmarkEntry) => `${row.message.id}:${row.bookmarked_at}`;

export async function readBookmarkWindow(read: (before?: string) => Promise<BookmarkPage>, base: BookmarkWindow | undefined, older: boolean): Promise<BookmarkWindow> {
  const cursors = new Map<string, string>();
  const readPage = async (before?: string): Promise<BookmarkPage> => {
    const page = await read(before);
    const last = page.bookmarks.at(-1);
    if (last && page.next_before !== null) cursors.set(position(last), page.next_before);
    return page;
  };
  const first = await readPage(older ? base?.next_before ?? undefined : undefined);
  if (!base) return {...first, afterRow: cursors};
  if (older) {
    const ids = new Set(first.bookmarks.map(row => row.message.id));
    const rows = [...base.bookmarks.filter(row => !ids.has(row.message.id)), ...first.bookmarks].slice(-messageWindowLimit);
    return bounded(rows, first.next_before, new Map([...base.afterRow, ...cursors]));
  }

  const positions = new Map(base.bookmarks.map((row, index) => [position(row), index]));
  let page = first;
  let fresh = first.bookmarks;
  const overlap = () => fresh.reduce((last, row) => Math.max(last, positions.get(position(row)) ?? -1), -1);
  if (overlap() === -1 && page.next_before !== null && positions.size) {
    page = await readPage(page.next_before);
    const firstIDs = new Set(fresh.map(row => row.message.id));
    fresh = [...fresh, ...page.bookmarks.filter(row => !firstIDs.has(row.message.id))];
  }
  const matched = overlap();
  if (matched === -1 || page.next_before === null) return {bookmarks: fresh, next_before: page.next_before, afterRow: cursors};
  const ids = new Set(fresh.map(row => row.message.id));
  const tail = base.bookmarks.slice(matched + 1).filter(row => !ids.has(row.message.id));
  return bounded([...fresh, ...tail], tail.length ? base.next_before : page.next_before, new Map([...base.afterRow, ...cursors]));
}

function bounded(rows: BookmarkEntry[], next: string | null, cursors: Map<string, string>): BookmarkWindow {
  let bookmarks = rows;
  if (rows.length > messageWindowLimit) {
    let cut = messageWindowLimit - 1;
    while (cut >= 0 && !cursors.has(position(rows[cut]))) cut--;
    // A newly read page supplies at least one boundary before the cutoff.
    if (cut < 0) throw new SyntaxError();
    bookmarks = rows.slice(0, cut + 1);
    next = cursors.get(position(rows[cut]))!;
  }
  const afterRow = new Map<string, string>();
  for (const row of bookmarks) {
    const key = position(row), cursor = cursors.get(key);
    if (cursor !== undefined) afterRow.set(key, cursor);
  }
  return {bookmarks, next_before: next, afterRow};
}
