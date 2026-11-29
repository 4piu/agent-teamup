import {useEffect, useState} from "react";
import type {SendKey} from "./preferences";

export function composerKeyText(choice: SendKey, apple: boolean, touchOnly: boolean): {hint?: string; tooltip: string} {
  if (touchOnly) return {tooltip: "Send message"};
  if (choice === "enter") return {hint: "Enter sends · Shift+Enter adds a line", tooltip: "Send message (Enter)"};
  const shortcut = apple ? "⌘+Enter" : "Ctrl+Enter";
  return {hint: `Enter adds a line · ${shortcut} sends`, tooltip: `Send message (${shortcut})`};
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
