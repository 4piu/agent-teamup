import {describe, expect, it, vi} from "vitest";
import {BookmarkMutations} from "./bookmark-mutations";
import {readBookmarkWindow, type BookmarkWindow} from "./bookmark-window";
import {message} from "./paths-fixture";
import {HTTPError, type RoomTransport} from "./transport";

const page = (ids: number[], cursor: string | null = null): BookmarkWindow => ({
  bookmarks: ids.map(id => ({bookmarked_at: new Date(id * 1000).toISOString(), message: {...message(id), bookmarked: true}})),
  next_before: cursor,
  afterRow: new Map(),
});

describe("bookmark writes", () => {
  it("shows each press at once and only writes the last outstanding intent", async () => {
    let answer!: () => void;
    const first = new Promise<void>(resolve => { answer = resolve; });
    const fetchJSON = vi.fn().mockReturnValueOnce(first).mockResolvedValue(undefined);
    const confirm = vi.fn();
    const store = new BookmarkMutations({fetchJSON} as unknown as RoomTransport, confirm);
    const item = message(1);
    const drain = store.toggle("member", item);
    expect(store.desired(item.id)).toBe(true);
    await store.toggle("member", item);
    expect(store.desired(item.id)).toBe(false);
    await store.toggle("member", item);
    expect(store.desired(item.id)).toBe(true);
    expect(fetchJSON).toHaveBeenCalledTimes(1);
    answer();
    await drain;
    expect(confirm.mock.calls).toEqual([[item.id, true]]);
    expect(fetchJSON.mock.calls.map(([, options]) => options.method)).toEqual(["PUT"]);
  });

  it("waits for the pending PUT response before writing a final removal", async () => {
    let answer!: () => void;
    const first = new Promise<void>(resolve => { answer = resolve; });
    const fetchJSON = vi.fn().mockReturnValueOnce(first).mockResolvedValue(undefined);
    const confirm = vi.fn();
    const store = new BookmarkMutations({fetchJSON} as unknown as RoomTransport, confirm);
    const item = message(2);
    const drain = store.toggle("member", item);
    await store.toggle("member", item);
    expect(fetchJSON).toHaveBeenCalledTimes(1);
    answer();
    await drain;
    expect(fetchJSON.mock.calls).toEqual([
      [`/api/v1/members/member/bookmarks/${item.id}`, {method: "PUT"}],
      [`/api/v1/members/member/bookmarks/${item.id}`, {method: "DELETE"}],
    ]);
    expect(confirm.mock.calls).toEqual([[item.id, true], [item.id, false]]);
  });

  it.each([[500, "add"], [404, "unavailable"]] as const)("rolls back a refused bookmark (%s)", async (status, action) => {
    const warning = vi.spyOn(console, "warn").mockImplementation(() => {});
    try {
      const fetchJSON = vi.fn().mockRejectedValue(new HTTPError(status));
      const confirm = vi.fn();
      const store = new BookmarkMutations({fetchJSON} as unknown as RoomTransport, confirm);
      const item = message(1);
      await store.toggle("member", item);
      expect(store.desired(item.id)).toBeUndefined();
      expect(store.failureFor(item.id)).toMatchObject({id: item.id, action});
      expect(confirm).not.toHaveBeenCalled();
    } finally { warning.mockRestore(); }
  });
});

describe("bookmark pages", () => {
  it("keeps the returned order and retains older rows if the second read reaches the loaded window", async () => {
    const base = page([6, 5, 4, 3, 2], "oldest+cursor");
    const read = vi.fn().mockResolvedValueOnce(page([10, 9, 8], "next/cursor")).mockResolvedValueOnce(page([7, 6, 4], "other"));
    const next = await readBookmarkWindow(read, base, false);
    expect(read.mock.calls).toEqual([[undefined], ["next/cursor"]]);
    expect(next).toMatchObject({...page([10, 9, 8, 7, 6, 4, 3, 2], "oldest+cursor"), afterRow: expect.any(Map)});
  });

  it("replaces the view after two pages when neither reaches a loaded row", async () => {
    const read = vi.fn().mockResolvedValueOnce(page([12, 11], "page-2")).mockResolvedValueOnce(page([10, 9], "page-3"));
    expect(await readBookmarkWindow(read, page([3, 2], "previous"), false)).toMatchObject({...page([12, 11, 10, 9], "page-3"), afterRow: expect.any(Map)});
    expect(read).toHaveBeenCalledTimes(2);
  });

  it("keeps new rows at the cap and pages from an observed boundary", async () => {
    const base = page(Array.from({length: 300}, (_, index) => 300 - index), "oldest");
    const boundary = base.bookmarks[279];
    base.afterRow.set(`${boundary.message.id}:${boundary.bookmarked_at}`, "boundary-before-oldest");
    const read = vi.fn().mockResolvedValue(page([301, 300, 299], "first-page"));
    const next = await readBookmarkWindow(read, base, false);
    expect(next.bookmarks).toHaveLength(281);
    expect(next.bookmarks[0]).toEqual(page([301]).bookmarks[0]);
    expect(next.bookmarks.at(-1)).toEqual(boundary);
    expect(next.next_before).toBe("boundary-before-oldest");
  });

  it("uses the opaque older cursor, bounds the window, and keeps the new end cursor", async () => {
    const base = page(Array.from({length: 300}, (_, index) => 321 - index), "opaque/+= before");
    const extra = page([21, 20, 19], "next");
    const read = vi.fn().mockResolvedValue(extra);
    const next = await readBookmarkWindow(read, base, true);
    expect(read).toHaveBeenCalledWith("opaque/+= before");
    expect(next.bookmarks).toHaveLength(300);
    expect(next.bookmarks.slice(-3)).toEqual(extra.bookmarks);
    expect(next.next_before).toBe("next");
  });
});
