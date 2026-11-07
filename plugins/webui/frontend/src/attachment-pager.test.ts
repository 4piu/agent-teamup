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
    const start = request.cursor ? Number(request.cursor.slice(1)) : 0;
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
  it("shows 50 rows a page with the range, and Previous returns the same rows", async () => {
    const {fetch} = room();
    const pager = new AttachmentPager(fetch, () => undefined);
    await pager.open();
    expect(pageRange(pager.state)).toBe("1–50 of 120");
    const first = ids(pager);
    await pager.next();
    expect(pageRange(pager.state)).toBe("51–100 of 120");
    await pager.next();
    expect(pageRange(pager.state)).toBe("101–120 of 120");
    expect(pager.state.page!.next_cursor).toBeNull();
    await pager.previous(); await pager.previous();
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
    expect(pager.state.index).toBe(1);
    expect(pageRange(pager.state)).toBe("51–100 of 100");
    world.remove(60);
    await pager.refresh();
    expect(pageRange(pager.state)).toBe("51–60 of 60");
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
