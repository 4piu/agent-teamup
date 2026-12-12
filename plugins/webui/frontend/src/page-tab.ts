import type {AccentID} from "./accent-presets";
import type {AccessState} from "./browser-session";
import {pageIcon} from "./page-icon";
import type {RoomView} from "./types";

export function pageTab(document: Document, readAccent: () => AccentID) {
  const iconLink = document.head.querySelector<HTMLLinkElement>('link[rel="icon"]');
  const updateIcon = iconLink && pageIcon(iconLink);
  let currentTitle = document.title;
  return (view: RoomView, accessState: AccessState, displayName: string | null) => {
    const signedIn = view.snapshot && accessState !== "denied" && view.blocked !== "replaced";
    const unreadTotal = signedIn ? view.inbox?.unreadTotal ?? 0 : 0;

    const roomTitle = displayName ? `${displayName} · Teamup` : "Teamup";
    const count = unreadTotal > 99 ? "99+" : unreadTotal;
    const title = unreadTotal > 0 ? `(${count}) ${roomTitle}` : roomTitle;
    if (currentTitle !== title) {
      document.title = title;
      currentTitle = title;
    }
    updateIcon?.(signedIn ? readAccent() : undefined, unreadTotal);
  };
}
