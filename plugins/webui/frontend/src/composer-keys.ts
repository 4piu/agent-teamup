import {useEffect, useState} from "react";
import type {SendKey} from "./preferences";
import {t} from "./i18n";

export function composerKeyText(choice: SendKey, apple: boolean, touchOnly: boolean): {hint?: string; tooltip: string} {
  if (touchOnly) return {tooltip: t("composerKeys.send")};
  if (choice === "enter") return {hint: t("composerKeys.hintEnter"), tooltip: t("composerKeys.sendEnter")};
  const shortcut = apple ? "⌘+Enter" : "Ctrl+Enter";
  return {hint: t("composerKeys.hintShortcut", {shortcut}), tooltip: t("composerKeys.sendShortcut", {shortcut})};
}

const touchOnlyQuery = "(not (any-pointer: fine)) and (any-hover: none)";

export function useComposerKeyboard(): {apple: boolean; touchOnly: boolean} {
  const [touchOnly, setTouchOnly] = useState(() => typeof window !== "undefined" && (window.matchMedia?.(touchOnlyQuery).matches ?? false));
  useEffect(() => {
    const query = window.matchMedia?.(touchOnlyQuery);
    if (!query) return;
    const update = () => setTouchOnly(query.matches);
    update();
    query.addEventListener("change", update);
    return () => query.removeEventListener("change", update);
  }, []);
  return {apple: /^(Mac|iPhone|iPad|iPod)/i.test(globalThis.navigator?.platform ?? ""), touchOnly};
}
