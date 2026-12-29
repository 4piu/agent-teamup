// @vitest-environment jsdom
import {act} from "react";
import {createRoot, type Root} from "react-dom/client";
import {afterEach, beforeEach, expect, it, vi} from "vitest";
import {BookmarkMutations} from "./bookmark-mutations";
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
  const readBookmarks = vi.fn().mockResolvedValueOnce(rows(items, "opaque")).mockResolvedValueOnce(rows([message(1)]));
  const fetchJSON = vi.fn().mockResolvedValue(undefined);
  let announce!: (channel?: string) => void;
  const bookmarks = new BookmarkMutations({fetchJSON} as unknown as RoomTransport, (id, bookmarked) => {
    known.set(id, {...known.get(id)!, bookmarked});
  });
  const controller = {
    bookmarks, readBookmarks, knownMessage: (id: string) => known.get(id),
    acceptBookmarkMessages: (messages: Message[]) => { for (const message of messages) known.set(message.id, message); },
    subscribeBookmarkEvents: (fn: typeof announce) => { announce = fn; return () => {}; },
    retainMessageWindow() {}, releaseMessageWindow() {},
  } as unknown as RoomController;
  const open = vi.fn().mockResolvedValue(true);
  await act(async () => root.render(<BookmarksView controller={controller} snapshot={snapshot} memberID={snapshot.caller.member_id!}
    memberByID={new Map()} open={open} onChannel={() => {}} />));
  return {items, open, readBookmarks, fetchJSON, announce};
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

it("drops a deleted channel without reading a page", async () => {
  const {announce, readBookmarks} = await mount();
  await act(async () => announce(channelA));
  expect(primary()).toHaveLength(0);
  expect(readBookmarks).toHaveBeenCalledTimes(1);
});
