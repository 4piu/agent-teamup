import {afterEach, beforeEach, describe, expect, it, vi} from "vitest";
import {AttachmentPager, pageRange, type AttachmentFetch} from "./attachment-pager";
import type {AttachmentEntry, AttachmentPage} from "./types";

const total = 120;
const row = (index: number) => ({id: `att_${index}`, file_name: `f${index}`} as unknown as AttachmentEntry);
/** A room of `total` files, cursors `c<offset>`, filtered by name when `q` is given. */
function room(count = total) {
  const calls: Parameters<AttachmentFetch>[0][] = [];
  const names = () => Array.from({length: count}, (_, index) => index + 1);
  const fetch: AttachmentFetch = async (request) => {
    calls.push(request);
    const all = names().filter((index) => `f${index}`.includes(request.q));
    const start = request.cursor ? Number(request.cursor.slice(1)) : request.offset ?? 0;
    const rows = all.slice(start, start + request.limit);
    const next = start + request.limit < all.length ? `c${start + request.limit}` : null;
    return {attachments: rows.map(row), next_cursor: next, total_count: all.length, total_bytes: "1"} as AttachmentPage;
  };
  return {fetch, calls, remove: (n: number) => { count = n; }};
}
const ids = (pager: AttachmentPager) => pager.state.page!.attachments.map((entry) => entry.id);

beforeEach(() => vi.useFakeTimers());
afterEach(() => vi.useRealTimers());

describe("attachment paging (A-1 to A-3)", () => {
  it("shows 50 rows a page with the range, and Previous uses the saved cursor", async () => {
    const {fetch, calls} = room();
    const pager = new AttachmentPager(fetch, () => undefined);
    await pager.open();
    expect(pageRange(pager.state)).toBe("1–50 of 120");
    const first = ids(pager);
    await pager.next();
    const second = ids(pager);
    expect(pageRange(pager.state)).toBe("51–100 of 120");
    await pager.next();
    expect(pageRange(pager.state)).toBe("101–120 of 120");
    expect(pager.state.page!.next_cursor).toBeNull();
    await pager.previous();
    expect(calls.at(-1)).toMatchObject({cursor: "c50", offset: undefined});
    expect(ids(pager)).toEqual(second);
    await pager.previous();
    expect(ids(pager)).toEqual(first);
    expect(pager.state.index).toBe(0);
  });
  it("waits 300 ms after the last key, then shows page 1 of the matches", async () => {
    const {fetch, calls} = room();
    const pager = new AttachmentPager(fetch, () => undefined);
    await pager.open(); await pager.next();
    pager.setQuery("f1"); await vi.advanceTimersByTimeAsync(299); pager.setQuery("f12");
    await vi.advanceTimersByTimeAsync(299);
    expect(calls).toHaveLength(2);
    await vi.advanceTimersByTimeAsync(2);
    expect(calls.at(-1)).toMatchObject({q: "f12", cursor: undefined});
    expect(pager.state).toMatchObject({index: 0, applied: "f12"});
    expect(pager.state.page!.total_count).toBe(2);
  });
  it("changing the sort shows page 1", async () => {
    const {fetch, calls} = room();
    const pager = new AttachmentPager(fetch, () => undefined);
    await pager.open(); await pager.next();
    await pager.setOrder("newest");
    expect(pager.state.index).toBe(0);
    expect(calls.at(-1)).toMatchObject({order: "newest", cursor: undefined});
  });
  it("reads the open page again with its own cursor, and steps back when it came back empty", async () => {
    const world = room();
    const pager = new AttachmentPager(world.fetch, () => undefined);
    await pager.open(); await pager.next(); await pager.next();
    world.remove(100);
    await pager.refresh();
    expect(world.calls.slice(-2)).toEqual([
      {order: "size", q: "", cursor: "c100", offset: undefined, limit: 50},
      {order: "size", q: "", cursor: "c50", offset: undefined, limit: 50},
    ]);
    expect(pager.state.index).toBe(1);
    expect(pageRange(pager.state)).toBe("51–100 of 100");
    world.remove(60);
    const reads = world.calls.length;
    await pager.refresh();
    expect(world.calls.slice(reads)).toEqual([
      {order: "size", q: "", cursor: "c50", offset: undefined, limit: 50},
    ]);
    expect(pageRange(pager.state)).toBe("51–60 of 60");
  });
  it("recovers by offset when the cursor is exhausted but its page still exists", async () => {
    const world = room();
    let cursorExhausted = false;
    const pager = new AttachmentPager(async (request) => {
      const page = await world.fetch(request);
      // Room changes can leave all current rows for this page before the old cursor.
      return cursorExhausted && request.cursor === "c50" ? {...page, attachments: [], next_cursor: null} : page;
    }, () => undefined);
    await pager.open();
    await pager.next();
    cursorExhausted = true;
    const reads = world.calls.length;

    await pager.refresh();

    expect(world.calls.slice(reads)).toEqual([
      {order: "size", q: "", cursor: "c50", offset: undefined, limit: 50},
      {order: "size", q: "", cursor: undefined, offset: 50, limit: 50},
    ]);
    expect(pager.state.index).toBe(1);
    expect(ids(pager)).toHaveLength(50);
    expect(pageRange(pager.state)).toBe("51–100 of 120");
  });
  it("tells a search with no matches apart, and keeps the typed text", async () => {
    const {fetch} = room();
    const pager = new AttachmentPager(fetch, () => undefined);
    await pager.open();
    pager.setQuery("zzz"); await vi.advanceTimersByTimeAsync(300);
    expect(pager.state).toMatchObject({q: "zzz", applied: "zzz"});
    expect(pager.state.page!.attachments).toEqual([]);
    expect(pageRange(pager.state)).toBe("");
  });
  it("a read that finishes after a newer one is ignored", async () => {
    let release!: (page: AttachmentPage) => void;
    const slow = new Promise<AttachmentPage>((resolve) => { release = resolve; });
    let call = 0;
    const pager = new AttachmentPager(async () => (++call === 1 ? slow : {attachments: [row(9)], next_cursor: null, total_count: 1, total_bytes: "1"} as AttachmentPage), () => undefined);
    const first = pager.open();
    await pager.setOrder("newest");
    release({attachments: [row(1)], next_cursor: null, total_count: 1, total_bytes: "1"} as AttachmentPage);
    await first;
    expect(ids(pager)).toEqual(["att_9"]);
  });
  it("a change reported during a Next read does not swallow the Next", async () => {
    const world = room();
    const pager = new AttachmentPager(world.fetch, () => undefined);
    await pager.open();
    const next = pager.next();
    const refreshing = pager.refresh();
    await next; await refreshing;
    await vi.advanceTimersByTimeAsync(0);
    expect(pager.state.index).toBe(1);
    expect(pageRange(pager.state)).toBe("51–100 of 120");
  });
  it("applies a change made during a Next read once the read settles", async () => {
    const world = room();
    const pager = new AttachmentPager(async (request) => {
      const page = await world.fetch(request);
      if (request.cursor) world.remove(121);
      return page;
    }, () => undefined);
    await pager.open();
    const next = pager.next();
    await pager.refresh();
    await next;
    await vi.advanceTimersByTimeAsync(0);
    expect(pager.state.page!.total_count).toBe(121);
  });
});

describe("attachment page size and jumps (U-2)", () => {
  it("changes page size on page 1 with the same applied search and sort", async () => {
    const {fetch, calls} = room(200);
    const pager = new AttachmentPager(fetch, () => undefined);
    await pager.open();
    await pager.setOrder("newest");
    pager.setQuery("1");
    await vi.advanceTimersByTimeAsync(300);
    await pager.next();

    await pager.setSize(25);

    expect(pager.state).toMatchObject({index: 0, size: 25, q: "1", applied: "1", order: "newest"});
    expect(calls.at(-1)).toMatchObject({order: "newest", q: "1", limit: 25, cursor: undefined});
    expect(calls.at(-1)?.offset).toBeUndefined();
    expect(pager.state.page?.attachments).toHaveLength(25);
  });

  it("clamps both bounds and keeps the current page for bad input", async () => {
    const {fetch, calls} = room(130);
    const pager = new AttachmentPager(fetch, () => undefined);
    await pager.open();

    await pager.jump("99");
    expect(pager.state.index).toBe(2);
    expect(calls.at(-1)).toMatchObject({offset: 100, limit: 50});
    expect(calls.at(-1)?.cursor).toBeUndefined();
    const reads = calls.length;
    for (const value of ["x", "", "2.5"]) await pager.jump(value);
    expect(calls).toHaveLength(reads);
    expect(pager.state.index).toBe(2);

    await pager.jump("-5");
    expect(pager.state.index).toBe(0);
    expect(calls.at(-1)).toMatchObject({offset: 0, limit: 50});
  });

  it("steps to adjacent pages and reuses the locator for a visited jumped page", async () => {
    const {fetch, calls} = room(130);
    const pager = new AttachmentPager(fetch, () => undefined);
    await pager.open();
    await pager.setSize(25);
    await pager.jump("4");
    expect(calls.at(-1)).toMatchObject({offset: 75, limit: 25});
    expect(pageRange(pager.state)).toBe("76–100 of 130");

    await pager.next();
    expect(calls.at(-1)).toMatchObject({cursor: "c100", limit: 25});
    expect(pageRange(pager.state)).toBe("101–125 of 130");

    await pager.previous();
    expect(calls.at(-1)).toMatchObject({offset: 75, limit: 25});
    expect(pageRange(pager.state)).toBe("76–100 of 130");
    await pager.previous();
    expect(calls.at(-1)).toMatchObject({offset: 50, limit: 25});
    expect(pageRange(pager.state)).toBe("51–75 of 130");
    await pager.next();
    expect(calls.at(-1)).toMatchObject({cursor: "c75", limit: 25});
    expect(pageRange(pager.state)).toBe("76–100 of 130");
  });

  it("re-reads a jumped last page after removals and goes directly to the new last page", async () => {
    const world = room(130);
    const pager = new AttachmentPager(world.fetch, () => undefined);
    await pager.open();
    await pager.setSize(25);
    await pager.jump("6");
    world.remove(60);

    await pager.refresh();

    expect(world.calls.slice(-2).map(({offset, limit}) => ({offset, limit}))).toEqual([
      {offset: 125, limit: 25}, {offset: 50, limit: 25},
    ]);
    expect(pager.state.index).toBe(2);
    expect(pageRange(pager.state)).toBe("51–60 of 60");
  });
});
