import {useCallback, useEffect} from "react";
import {usePreference} from "./browser-storage";

export type ThemeChoice = "system" | "light" | "dark";
const order: ThemeChoice[] = ["system", "light", "dark"];

/**
 * The viewer's theme (owner, 2026-10-13: "allow manual override of dark
 * mode"): the system's by default, or light or dark, remembered per browser.
 * The choice is data-theme on <html>, which the stylesheet reads.
 */
export function useTheme(): {theme: ThemeChoice; next: () => void; set: (theme: ThemeChoice) => void} {
  const [theme, setTheme] = usePreference("theme");
  useEffect(() => {
    if (typeof document === "undefined") return;
    if (theme === "system") delete document.documentElement.dataset.theme;
    else document.documentElement.dataset.theme = theme;
  }, [theme]);
  const next = useCallback(() => setTheme(order[(order.indexOf(theme) + 1) % order.length]), [theme, setTheme]);
  return {theme, next, set: setTheme};
}
