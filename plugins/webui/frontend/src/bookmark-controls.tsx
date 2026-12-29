import {useSyncExternalStore, type ComponentProps} from "react";
import {IconButton} from "./icons";
import {useT} from "./i18n";
import {say} from "./words";
import type {BookmarkFailure, BookmarkMutations} from "./bookmark-mutations";

const emptySubscribe = () => () => {};

export function useBookmark(store: BookmarkMutations | undefined, id: string, bookmarked: boolean) {
  const pressed = useSyncExternalStore(store?.subscribe ?? emptySubscribe, () => store?.desired(id) ?? bookmarked, () => bookmarked);
  const failure = useSyncExternalStore(store?.subscribe ?? emptySubscribe, () => store?.failure?.id === id ? store.failure : undefined, () => undefined);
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

export function BookmarkNotice({failure, className}: {failure?: BookmarkFailure; className?: string}) {
  const t = useT();
  return <span className={className} role="status" title={failure ? say(failure.reason) : undefined}>
    {failure && t(bookmarkFailureKey(failure))}
  </span>;
}
