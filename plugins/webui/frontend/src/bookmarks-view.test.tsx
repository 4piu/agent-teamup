// @vitest-environment jsdom
import {act} from "react";
import {createRoot, type Root} from "react-dom/client";
import {afterEach, beforeEach, expect, it, vi} from "vitest";
import {BookmarkMutations} from "./bookmark-mutations";
import {MessageRow} from "./message-row";
import {TooltipLayer} from "./tooltip";
import {BookmarksView} from "./bookmarks-view";
import {channelA, message, PathsRoom} from "./paths-fixture";
import type {RoomController} from "./state";
import {HTTPError, type RoomTransport} from "./transport";
import type {Message} from "./types";

let host: HTMLDivElement;
let root: Root;
beforeEach(() => {
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});
afterEach(async () => {
  await act(async () => root.unmount());
  host.remove();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

async function mount() {
  const items = [message(3), message(2)].map(item => ({...item, bookmarked: true}));
  const rows = (messages: Message[], next_before: string | null = null) =>
    ({bookmarks: messages.map(message => ({message, bookmarked_at: message.created_at})), next_before});
  const snapshot = new PathsRoom({[channelA]: items}).snapshot();
  const known = new Map<string, Message>();
  const acceptBookmarkMessages = vi.fn((messages: Message[]) => {
    for (const message of messages) known.set(message.id, message);
  });
  const readBookmarks = vi.fn().mockResolvedValueOnce(rows(items, "opaque")).mockResolvedValueOnce(rows([message(1)]));
  const fetchJSON = vi.fn().mockResolvedValue(undefined);
  let announce!: (channel?: string) => void;
  const bookmarks = new BookmarkMutations({fetchJSON} as unknown as RoomTransport, (id, bookmarked) => {
    known.set(id, {...known.get(id)!, bookmarked});
  });
  const controller = {
    bookmarks, readBookmarks, knownMessage: (id: string) => known.get(id),
    acceptBookmarkMessages,
    subscribeBookmarkEvents: (fn: typeof announce) => { announce = fn; return () => {}; },
    retainMessageWindow() {}, releaseMessageWindow() {},
  } as unknown as RoomController;
  const open = vi.fn().mockResolvedValue(true);
  await act(async () => root.render(<BookmarksView controller={controller} snapshot={snapshot} memberID={snapshot.caller.member_id!}
    memberByID={new Map()} open={open} onChannel={() => {}} />));
  return {items, rows, open, readBookmarks, fetchJSON, announce, known, acceptBookmarkMessages};
}

const primary = () => [...host.querySelectorAll<HTMLButtonElement>(".ui-list-primary")];
const remove = () => [...host.querySelectorAll<HTMLButtonElement>('button[aria-label="Remove bookmark"]')];
const click = (button: HTMLElement) => act(async () => button.click());

it("loads older bookmarks by cursor and opens a row through the shared navigation path", async () => {
  const {items, open, readBookmarks} = await mount();
  expect(primary()).toHaveLength(2);
  await click(host.querySelector<HTMLButtonElement>(".load-older")!);
  expect(readBookmarks.mock.calls.map(([, cursor]) => cursor)).toEqual([undefined, "opaque"]);
  expect(primary()).toHaveLength(3);
  await click(primary()[0]);
  expect(open).toHaveBeenCalledWith(items[0]);
});

it("removes immediately, focuses the next row, and restores a refused removal", async () => {
  const {fetchJSON} = await mount();
  vi.spyOn(console, "warn").mockImplementation(() => {});
  let reject!: (error: Error) => void;
  fetchJSON.mockReturnValueOnce(new Promise<void>((_, fail) => { reject = fail; }));
  await click(remove()[0]);
  expect(primary()).toHaveLength(1);
  expect(document.activeElement).toBe(primary()[0]);
  await act(async () => reject(new HTTPError(403)));
  expect(primary()).toHaveLength(2);
  expect(host.querySelector('[role="status"][title]')?.textContent?.trim()).toBe("Couldn't remove the bookmark.");
  await click(remove()[1]);
  expect(document.activeElement).toBe(primary()[0]);
  await click(remove()[0]);
  expect(primary()).toHaveLength(0);
  expect(document.activeElement?.textContent).toBe("No bookmarks yet.");
});

it("discards a list read started before a confirmed removal and accepts a later re-bookmark", async () => {
  const {items, rows, readBookmarks, announce, known, acceptBookmarkMessages} = await mount();
  vi.spyOn(console, "warn").mockImplementation(() => {});
  const [removed, kept] = items;
  const oldPage = rows(items);
  let releaseOld!: (page: typeof oldPage) => void;
  let rejectNew!: (error: Error) => void;
  readBookmarks.mockReset()
    .mockReturnValueOnce(new Promise(resolve => { releaseOld = resolve; }))
    .mockReturnValueOnce(new Promise((_, reject) => { rejectNew = reject; }));
  acceptBookmarkMessages.mockClear();
  await act(async () => announce());
  await click(remove()[0]);
  expect(primary()).toHaveLength(1);
  expect(known.get(removed.id)?.bookmarked).toBe(false);

  await act(async () => announce());
  await act(async () => releaseOld(oldPage));
  expect(primary()).toHaveLength(1);
  expect(acceptBookmarkMessages).not.toHaveBeenCalled();
  expect(known.get(removed.id)?.bookmarked).toBe(false);
  expect(readBookmarks).toHaveBeenCalledTimes(2);

  await act(async () => rejectNew(new HTTPError(500)));
  expect(primary()).toHaveLength(1);
  expect(host.querySelector('[role="alert"]')?.textContent).toContain("Couldn't load bookmarks.");

  readBookmarks.mockResolvedValueOnce(rows([removed, kept]));
  await act(async () => announce());
  expect(primary()).toHaveLength(2);
  expect(known.get(removed.id)?.bookmarked).toBe(true);
});

it("reports both overlapping refusals and clears only the one retried", async () => {
  const {items, fetchJSON, open} = await mount();
  vi.spyOn(console, "warn").mockImplementation(() => {});
  let refuseFirst!: (error: Error) => void;
  let refuseSecond!: (error: Error) => void;
  fetchJSON.mockReturnValueOnce(new Promise((_, reject) => { refuseFirst = reject; }))
    .mockReturnValueOnce(new Promise((_, reject) => { refuseSecond = reject; }));
  await click(remove()[0]);
  await click(remove()[0]);
  expect(primary()).toHaveLength(0);

  await act(async () => {
    refuseFirst(new HTTPError(403));
    refuseSecond(new HTTPError(500));
  });
  expect(primary()).toHaveLength(2);
  const notices = () => [...host.querySelectorAll('[role="status"][title]')].map(node => ({
    row: node.closest(".ui-list-footer")?.closest("[data-bookmark-id]")?.getAttribute("data-bookmark-id"),
    text: node.textContent?.trim(),
    reason: node.getAttribute("title"),
  }));
  const secondNotice = {row: items[1].id, text: "Couldn't remove the bookmark.", reason: "Something went wrong. Try again."};
  expect(notices()).toEqual([
    {row: items[0].id, text: "Couldn't remove the bookmark.", reason: "The room didn't accept this from this browser. Reload the page."},
    secondNotice,
  ]);
  await click(host.querySelector<HTMLElement>(".ui-list-footer [role=status]")!);
  expect(open).toHaveBeenCalledExactlyOnceWith(items[0]);

  await click(remove()[0]);
  expect(primary()).toHaveLength(1);
  expect(notices()).toEqual([secondNotice]);
});

it("drops a deleted channel without reading a page", async () => {
  const {announce, readBookmarks} = await mount();
  await act(async () => announce(channelA));
  expect(primary()).toHaveLength(0);
  expect(readBookmarks).toHaveBeenCalledTimes(1);
});

it.each([
  {bookmarked: false, label: "Bookmark", method: "PUT", feedback: "Couldn't bookmark the message."},
  {bookmarked: true, label: "Remove bookmark", method: "DELETE", feedback: "Couldn't remove the bookmark."},
])("shows a refused $method at the message action and announces the reason", async ({bookmarked, label, method, feedback}) => {
  vi.stubGlobal("IntersectionObserver", class { observe() {} disconnect() {} });
  vi.spyOn(console, "warn").mockImplementation(() => {});
  const item = {...message(3), bookmarked};
  const fetchJSON = vi.fn().mockRejectedValue(new HTTPError(403));
  const bookmarks = new BookmarkMutations({fetchJSON} as unknown as RoomTransport, () => {});
  const controller = {bookmarks} as RoomController;

  await act(async () => root.render(<><TooltipLayer /><MessageRow message={item} senderName="Sender" recipientNames=""
    continued={false} receipts={null} composeLocked={false} onReply={() => {}}
    reactionController={controller} bookmarkMemberID="mem_reader" /></>));
  const button = host.querySelector<HTMLButtonElement>(`button[aria-label="${label}"]`)!;
  await click(button);

  expect(fetchJSON).toHaveBeenCalledWith(`/api/v1/members/mem_reader/bookmarks/${item.id}`, {method});
  expect(button.getAttribute("aria-pressed")).toBe(String(bookmarked));
  const refusalText = `${feedback} The room didn't accept this from this browser. Reload the page.`;
  expect(host.querySelector(".tooltip-layer")?.textContent).toBe(refusalText);
  expect(host.querySelector('[role="status"].visually-hidden')?.textContent).toBe(refusalText);
});
