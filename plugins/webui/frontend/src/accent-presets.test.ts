import {describe, expect, it} from "vitest";
import {accentPresets, accentTokens, defaultAccent, isAccent, renderAccentCSS, type ThemeName} from "./accent-presets";
import {parseAccent} from "./accent";
import {contrast, parseColor} from "./color";
import {stylesheets, tokenBlock} from "./tokens-fixtures";

describe("the accent presets", () => {
  it("are Teal (the default), Blue, Violet, Rose, Amber and Slate, each from a Tailwind family", () => {
    expect(accentPresets.map((preset) => preset.id)).toEqual(["teal", "blue", "violet", "rose", "amber", "slate"]);
    expect(accentPresets.map((preset) => preset.label)).toEqual(["Teal", "Blue", "Violet", "Rose", "Amber", "Slate"]);
    expect(defaultAccent).toBe("teal");
    for (const preset of accentPresets) expect(preset.family).toMatch(/^[a-z]+-600$/);
  });
  it("accept only a preset: anything else is Teal", () => {
    expect(isAccent("blue")).toBe(true);
    expect(isAccent("teal ")).toBe(false);
    expect(parseAccent("rose")).toBe("rose");
    for (const bad of [null, undefined, "", "pink", "BLUE", "constructor", "__proto__"]) expect(parseAccent(bad as string | null)).toBe("teal");
  });
  it("resolve every token of the family in both themes", () => {
    const names = ["--primary", "--primary-foreground", "--primary-ink", "--primary-soft", "--primary-deep", "--primary-deep-foreground", "--primary-deep-muted", "--primary-bright", "--primary-bright-foreground", "--ring"];
    for (const preset of accentPresets) for (const theme of ["light", "dark"] as const) {
      const tokens = accentTokens(preset, theme);
      expect(Object.keys(tokens)).toEqual(names);
      for (const value of Object.values(tokens)) expect(value).toMatch(/^oklch\([\d.]+ [\d.]+ [\d.]+\)$/);
    }
  });
  it("are in accent-presets.css, which is exactly what the generator writes", () => {
    expect(stylesheets["accent-presets.css"]).toBe(renderAccentCSS());
  });
  it("select by data-accent, with Teal on :root and each preset in light, system-dark and forced-dark", () => {
    const css = stylesheets["accent-presets.css"];
    for (const preset of accentPresets.filter((item) => item.id !== defaultAccent)) {
      expect(tokenBlock(css, `:root[data-accent="${preset.id}"] {`)["--primary"]).toBe(accentTokens(preset, "light")["--primary"]);
      expect(tokenBlock(css, `:root[data-accent="${preset.id}"]:not([data-theme="light"])`)["--primary"]).toBe(accentTokens(preset, "dark")["--primary"]);
      expect(tokenBlock(css, `:root[data-theme="dark"][data-accent="${preset.id}"]`)["--primary"]).toBe(accentTokens(preset, "dark")["--primary"]);
    }
    expect(tokenBlock(css, ":root {")["--primary"]).toBe(accentTokens(accentPresets[0], "light")["--primary"]);
  });
});

const tokensCSS = stylesheets["tokens.css"];
const neutrals: Record<ThemeName, Record<string, string>> = {light: tokenBlock(tokensCSS, ":root {"), dark: tokenBlock(tokensCSS, ':root[data-theme="dark"]')};

/** Every pair a preset is used in, with its threshold (spec09 §3.1: 4.5:1 for text, 3:1 for borders and indicators). */
const pairs: Array<{name: string; foreground: string; background: string; minimum: number; theme?: ThemeName}> = [
  {name: "text on a filled button", foreground: "--primary-foreground", background: "--primary", minimum: 4.5},
  {name: "accent text on the page", foreground: "--primary-ink", background: "--background", minimum: 4.5},
  {name: "accent text on a card", foreground: "--primary-ink", background: "--card", minimum: 4.5},
  {name: "accent text on its tint (current channel, selected row)", foreground: "--primary-ink", background: "--primary-soft", minimum: 4.5},
  {name: "accent fill as text or an indicator on the page", foreground: "--primary", background: "--background", minimum: 4.5},
  {name: "accent fill as text or an indicator on a card", foreground: "--primary", background: "--card", minimum: 4.5},
  {name: "focus ring on the page", foreground: "--ring", background: "--background", minimum: 3},
  {name: "focus ring on a card", foreground: "--ring", background: "--card", minimum: 3},
  // The top bar is the deep accent in the dark theme and the accent's light tint in the light one (AT-455).
  {name: "text on the top bar", foreground: "--primary-deep-foreground", background: "--primary-deep", minimum: 4.5, theme: "dark"},
  {name: "quiet text on the top bar", foreground: "--primary-deep-muted", background: "--primary-deep", minimum: 4.5, theme: "dark"},
  {name: "text on the unread badge in the top bar", foreground: "--primary-bright-foreground", background: "--primary-bright", minimum: 4.5, theme: "dark"},
  {name: "unread badge against the top bar", foreground: "--primary-bright", background: "--primary-deep", minimum: 3, theme: "dark"},
  {name: "text and icons on the top bar", foreground: "--foreground", background: "--primary-soft", minimum: 4.5, theme: "light"},
  {name: "quiet text on the top bar", foreground: "--muted-foreground", background: "--primary-soft", minimum: 4.5, theme: "light"}
];
const appliesTo = (pair: (typeof pairs)[number], theme: ThemeName) => pair.theme === undefined || pair.theme === theme;
const resolved = (preset: (typeof accentPresets)[number], theme: ThemeName) => ({...neutrals[theme], ...accentTokens(preset, theme)});

describe("preset × theme × pair contrast", () => {
  for (const preset of accentPresets) for (const theme of ["light", "dark"] as const) {
    it(`${preset.label} in ${theme} meets every threshold`, () => {
      const tokens = resolved(preset, theme);
      for (const pair of pairs.filter(pair => appliesTo(pair, theme))) {
        expect(contrast(parseColor(tokens[pair.foreground]), parseColor(tokens[pair.background])), `${preset.label} ${theme}: ${pair.name}`).toBeGreaterThanOrEqual(pair.minimum);
      }
    });
  }
  it("records every ratio for the handoff (the minimum across all presets per pair)", () => {
    const worst = pairs.map((pair) => {
      let lowest = Infinity;
      for (const preset of accentPresets) for (const theme of ["light", "dark"] as const) {
        if (!appliesTo(pair, theme)) continue;
        const tokens = resolved(preset, theme);
        lowest = Math.min(lowest, contrast(parseColor(tokens[pair.foreground]), parseColor(tokens[pair.background])));
      }
      return {pair: pair.name, lowest, minimum: pair.minimum};
    });
    expect(worst.every((entry) => entry.lowest >= entry.minimum)).toBe(true);
  });
});
