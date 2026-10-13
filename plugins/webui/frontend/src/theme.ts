import {useCallback, useEffect, useState} from "react";

export type ThemeChoice = "system" | "light" | "dark";
const storageKey = "teamup.webui.theme";
const order: ThemeChoice[] = ["system", "light", "dark"];

function read(): ThemeChoice {
  try {
    const value = window.localStorage.getItem(storageKey);
    return value === "light" || value === "dark" ? value : "system";
  } catch { return "system"; }
}

/**
 * The viewer's theme (owner, 2026-10-13: "allow manual override of dark
 * mode"): the system's by default, or light or dark, remembered per browser.
 * The choice is data-theme on <html>, which the stylesheet reads.
 */
export function useTheme(): {theme: ThemeChoice; next: () => void; set: (theme: ThemeChoice) => void} {
  const [theme, setTheme] = useState<ThemeChoice>(() => typeof window === "undefined" ? "system" : read());
  useEffect(() => {
    if (typeof document === "undefined") return;
    if (theme === "system") delete document.documentElement.dataset.theme;
    else document.documentElement.dataset.theme = theme;
    try { window.localStorage.setItem(storageKey, theme); } catch { /* the choice lasts for this tab */ }
  }, [theme]);
  const next = useCallback(() => setTheme((current) => order[(order.indexOf(current) + 1) % order.length]), []);
  return {theme, next, set: setTheme};
}
