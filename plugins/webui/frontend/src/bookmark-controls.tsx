import {useSyncExternalStore, type ComponentProps} from "react";
import {IconButton} from "./icons";
import {useT} from "./i18n";
import {say} from "./words";
import type {BookmarkFailure, BookmarkMutations} from "./bookmark-mutations";

const emptySubscribe = () => () => {};

export function useBookmark(store: BookmarkMutations | undefined, id: string, bookmarked: boolean) {
  const pressed = useSyncExternalStore(store?.subscribe ?? emptySubscribe, () => store?.desired(id) ?? bookmarked, () => bookmarked);
  const failure = useSyncExternalStore(store?.subscribe ?? emptySubscribe, () => store?.failureFor(id), () => undefined);
  return {pressed, failure};
}

export function BookmarkButton({pressed, className, ...button}: {pressed: boolean} & Pick<ComponentProps<typeof IconButton>, "buttonRef" | "className" | "onClick">) {
  const t = useT();
  return <IconButton {...button} icon="bookmark" label={t(pressed ? "bookmarks.remove" : "bookmarks.add")} aria-pressed={pressed}
    className={[className, pressed && "bookmark-selected"].filter(Boolean).join(" ")} />;
}

export function bookmarkFailureKey(failure: BookmarkFailure) {
  if (failure.action === "unavailable") return "forYou.gone";
  return failure.action === "add" ? "bookmarks.addFailed" : "bookmarks.removeFailed";
}

export function BookmarkNotice({failure, onClick}: {failure: BookmarkFailure; onClick: () => void}) {
  const t = useT();
  return <span className="field-note" role="status" title={say(failure.reason)} onClick={onClick}>
    {t(bookmarkFailureKey(failure))}
  </span>;
}
