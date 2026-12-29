import {useCallback, useEffect, useLayoutEffect, useRef, useState, useSyncExternalStore} from "react";
import {BookmarkButton, BookmarkNotice} from "./bookmark-controls";
import {readBookmarkWindow, type BookmarkWindow} from "./bookmark-window";
import {failureShown} from "./failure";
import {PersonalMessageRow, usePersonalMessageOpen} from "./for-you";
import {useT} from "./i18n";
import type {RoomController} from "./state";
import type {Member, Message, RoomSnapshot} from "./types";
import {Alert, Button} from "./ui";
import {say, type Text} from "./words";

function useBookmarkWindow(controller: RoomController, memberID: string, refresh?: number) {
  const [page, setPage] = useState<BookmarkWindow>();
  const [busy, setBusy] = useState(true);
  const [error, setError] = useState<{reason: Text; older: boolean}>();
  const current = useRef<BookmarkWindow>(undefined);
  const generation = useRef(0);
  const reading = useRef<"first" | "older">(undefined);
  const again = useRef(false);
  const hiddenChannels = useRef(new Set<string>());
  const gone = useRef(new Set<string>());
  const scope = useRef(Symbol());
  const publish = useCallback((result: BookmarkWindow) => {
    const next = {...result, bookmarks: result.bookmarks.filter(({message}) => !hiddenChannels.current.has(message.channel_id) && !gone.current.has(message.id))};
    current.current = next;
    controller.retainMessageWindow(scope.current, next.bookmarks.map(row => row.message));
    setPage(next);
  }, [controller]);

  const read = useCallback(async function run(older = false) {
    const base = current.current;
    if (older && (reading.current || !base?.next_before)) return;
    if (!older && reading.current === "first") { again.current = true; return; }
    const request = ++generation.current;
    const confirmedRevision = controller.bookmarks.confirmedRevision();
    const supersededByWrite = () => controller.bookmarks.confirmedRevision() !== confirmedRevision;
    reading.current = older ? "older" : "first";
    setBusy(true);
    setError(undefined);
    try {
      const fetched: Message[] = [];
      const result = await readBookmarkWindow(async before => {
        const answer = await controller.readBookmarks(memberID, before);
        fetched.push(...answer.bookmarks.map(row => row.message));
        // An obsolete read cannot supply a second cursor or update the message cache.
        return generation.current === request && !supersededByWrite() ? answer : {...answer, next_before: null};
      }, base, older);
      if (request !== generation.current || supersededByWrite()) return;
      publish(result);
      controller.acceptBookmarkMessages(fetched);
    } catch (cause) {
      if (request === generation.current && !supersededByWrite()) setError({reason: failureShown(cause), older});
    } finally {
      if (generation.current === request) {
        reading.current = undefined;
        setBusy(false);
        if (again.current) { again.current = false; void run(); }
        else if (supersededByWrite()) void run(older);
      }
    }
  }, [controller, memberID, publish]);

  useEffect(() => {
    const unsubscribe = controller.subscribeBookmarkEvents(channelID => {
      if (!channelID) { void read(); return; }
      hiddenChannels.current.add(channelID);
      if (current.current) publish(current.current);
    });
    return () => {
      unsubscribe();
      generation.current++;
      reading.current = undefined;
      again.current = false;
      controller.releaseMessageWindow(scope.current);
    };
  }, [controller, publish, read]);

  useEffect(() => { void read(); }, [read, refresh]);

  return {page, busy, error, read, removeGone(id: string) {
    gone.current.add(id);
    if (current.current) publish(current.current);
  }};
}

interface BookmarksViewProps {
  snapshot: RoomSnapshot; memberID: string; controller: RoomController; memberByID: Map<string, Member>;
  refresh?: number; open: (message: Message) => Promise<boolean | undefined>; onChannel: (id: string) => void;
}

export function BookmarksView({snapshot, memberID, controller, memberByID, refresh, open, onChannel}: BookmarksViewProps) {
  const t = useT();
  const {page, busy, error, read, removeGone} = useBookmarkWindow(controller, memberID, refresh);
  const mutations = controller.bookmarks;
  useSyncExternalStore(mutations.subscribe, mutations.revision, mutations.revision);
  const {activate, goneNotice, footer} = usePersonalMessageOpen(open, removeGone);
  const status = useRef<HTMLParagraphElement>(null);
  const rowButtons = useRef(new Map<string, HTMLButtonElement>());
  const focusAfterRemoval = useRef<string[]>(undefined);
  const rows = (page?.bookmarks ?? []).filter(({message}) => {
    const known = controller.knownMessage(message.id);
    return known !== null && (mutations.desired(message.id) ?? known?.bookmarked ?? message.bookmarked ?? true);
  });

  useLayoutEffect(() => {
    const candidates = focusAfterRemoval.current;
    if (!candidates) return;
    focusAfterRemoval.current = undefined;
    const next = candidates.map(id => rowButtons.current.get(id)).find(Boolean);
    (next ?? status.current)?.focus();
  });

  return <section className="for-you bookmarks-view messages-region" aria-label={t("bookmarks.label")} tabIndex={0} aria-busy={busy}>
    <ol className="search-results ui-list">
      {rows.map(({message}, index) => {
        const failure = mutations.failureFor(message.id);
        const openNotice = footer(message);
        const openRow = () => void activate(message);
        return <PersonalMessageRow key={message.id} message={message} snapshot={snapshot} controller={controller} memberByID={memberByID}
          onChannel={onChannel} onActivate={openRow} dataAttributes={{"data-bookmark-id": message.id}}
          primaryButtonRef={button => { if (button) rowButtons.current.set(message.id, button); else rowButtons.current.delete(message.id); }}
          footer={failure ? <>{openNotice}<BookmarkNotice failure={failure} onClick={openRow} /></> : openNotice}
          trailing={<BookmarkButton pressed onClick={() => {
            focusAfterRemoval.current = [...rows.slice(index + 1), ...rows.slice(0, index).reverse()].map(row => row.message.id);
            void mutations.toggle(memberID, {...message, bookmarked: true});
          }} />} />;
      })}
    </ol>
    <p className="field-note" role="status" tabIndex={-1} ref={status}>{busy ? t("forYou.loading") : page && rows.length === 0 ? t("bookmarks.empty") : ""}</p>
    {goneNotice && <p className="field-note" role="alert">{t("forYou.gone")}</p>}
    {error && <Alert tone="error" title={t("bookmarks.loadFailed")} detail={say(error.reason)} action={{label: t("forYou.retry"), onClick: () => void read(error.older)}} />}
    {page?.next_before && <Button variant="outline" type="button" className="load-older" disabled={busy} onClick={() => void read(true)}>
      {busy ? t("forYou.loading") : t("bookmarks.older")}
    </Button>}
  </section>;
}
