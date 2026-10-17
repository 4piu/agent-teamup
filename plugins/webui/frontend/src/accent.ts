import {useCallback, useEffect, useState} from "react";
import {defaultAccent, isAccent, type AccentID} from "./accent-presets";

/** Per browser, like the theme (theme.ts); AT-45's scoped browser storage does not exist yet, so this uses the same plain key. */
export const accentStorageKey = "teamup.webui.accent";

/** A stored value to a preset: anything unknown or missing is the default. */
export function parseAccent(value: string | null | undefined): AccentID { return isAccent(value) ? value : defaultAccent; }

function read(): AccentID {
  try { return parseAccent(window.localStorage.getItem(accentStorageKey)); } catch { return defaultAccent; }
}

/**
 * The viewer's accent colour (AT-57 on the shadcn tokens): one of a few presets, remembered per browser. It applies
 * at once, as data-accent on <html>, which accent-presets.css reads, with no reload.
 */
export function useAccent(): {accent: AccentID; set: (accent: AccentID) => void} {
  const [accent, setAccent] = useState<AccentID>(() => typeof window === "undefined" ? defaultAccent : read());
  useEffect(() => {
    if (typeof document === "undefined") return;
    document.documentElement.dataset.accent = accent;
    try { window.localStorage.setItem(accentStorageKey, accent); } catch { /* the choice lasts for this tab */ }
  }, [accent]);
  const set = useCallback((next: AccentID) => setAccent(isAccent(next) ? next : defaultAccent), []);
  return {accent, set};
}
