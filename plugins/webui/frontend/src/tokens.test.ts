import {describe, expect, it} from "vitest";
import {channels, contrast, parseColor, type RGB} from "./color";
import {declarations, tokenFiles, violations} from "./token-rules";
import {stylesheets as named, tokenBlock} from "./tokens-fixtures";

const tokens = named["tokens.css"];

describe("the static token check", () => {
  it("accepts tokens, the allowed literals and calc over tokens", () => {
    expect(violations(`.a { color: var(--foreground); background: transparent; border: 1px solid currentColor; border-radius: 50%; box-shadow: none; font-size: inherit; z-index: 0; }
      .b { border-radius: var(--radius-md) 0 0 var(--radius-xl); box-shadow: var(--shadow-sm), var(--shadow-halo); font-size: var(--text-sm); z-index: calc(var(--z-base) + 2); background: hsl(var(--limit-hue) var(--limit-saturation) var(--limit-l)); }
      .c { border-radius: 999px; font-size: calc(var(--text-sm) + var(--text-xs)); z-index: var(--z-overlay); outline: var(--ring-width) solid var(--ring); }`)).toEqual([]);
  });
  it("flags a raw colour, radius, shadow, font-size and z-index", () => {
    const flagged = violations(`.a { color: #19201d; } .b { background: rgb(0 0 0 / 10%); } .c { border: 1px solid oklch(0.5 0.1 200); } .d { color: white; }
      .e { border-radius: .4rem; } .f { box-shadow: 0 1px 2px #000; } .g { font-size: .8rem; } .h { z-index: 5; } .i { fill: red; }`);
    expect(flagged).toHaveLength(10);
    expect(flagged.join("\n")).toMatch(/raw hex colour[^\n]*\.a/);
    expect(flagged.join("\n")).toMatch(/raw colour function[^\n]*\.b/);
    expect(flagged.join("\n")).toMatch(/named colour[^\n]*\.d/);
    for (const kind of ["radius", "shadow", "font-size", "z-index"]) expect(flagged.join("\n")).toContain(`raw ${kind}`);
  });
  it("flags nested rules and ignores custom property definitions and keyframes", () => {
    expect(violations("@media (max-width: 40rem) { .a { border-radius: 12px; } }")).toHaveLength(1);
    expect(violations(":root { --x: #fff; } @keyframes spin { to { transform: rotate(1turn); } }")).toEqual([]);
  });
  it("finds no raw value in any stylesheet outside the token files", () => {
    const scanned = Object.entries(named).filter(([name]) => !tokenFiles.includes(name));
    expect(scanned.length).toBeGreaterThanOrEqual(7);
    expect(scanned.reduce((total, [, css]) => total + declarations(css).length, 0)).toBeGreaterThan(900);
    expect(scanned.flatMap(([name, css]) => violations(css, name))).toEqual([]);
  });
  it("covers every stylesheet in the source tree", () => {
    expect(Object.keys(named).sort()).toEqual(["accent-presets.css", "dialog-controls.css", "dialog-results.css", "member-card.css", "questions.css", "room-instructions.css", "sidebar-order.css", "styles.css", "tokens.css"]);
  });
});

const block = (selectorStart: string, nth = 0) => tokenBlock(tokens, selectorStart, nth);
const light = block(":root {"), dark = block(':root[data-theme="dark"]'), systemDark = block(':root:not([data-theme="light"]) {');

describe("tokens.css", () => {
  it("has two identical dark blocks, the system's and the manual choice", () => { expect(systemDark).toEqual(dark); });
  it("defines every role in both themes", () => {
    for (const role of ["background", "foreground", "card", "card-foreground", "popover", "popover-foreground", "secondary", "secondary-foreground", "muted", "muted-foreground", "accent", "accent-foreground", "destructive", "destructive-foreground", "border", "input"]) {
      expect(light[`--${role}`], `light --${role}`).toBeTruthy();
      expect(dark[`--${role}`], `dark --${role}`).toBeTruthy();
    }
  });
  it("defines the same semantic tokens for light and dark", () => {
    const names = (tokensOf: Record<string, string>) => Object.keys(tokensOf).filter((name) => !/^--(radius|space|text|leading|shadow|z|duration|ease|ring-|scrim|tooltip|viewer|on-deep|font)/.test(name) && name !== "--limit-saturation").sort();
    expect(names(dark)).toEqual(names(light).filter((name) => name in dark));
  });
});

const surface = (theme: Record<string, string>, name: string): RGB => parseColor(theme[name]);
const ratio = (theme: Record<string, string>, foreground: string, background: string) => contrast(surface(theme, foreground), surface(theme, background));
describe("neutral and semantic contrast, both themes", () => {
  for (const [themeName, theme] of [["light", light], ["dark", dark]] as const) {
    it(`text roles meet 4.5:1 on their surfaces in ${themeName}`, () => {
      for (const [foreground, background] of [["--foreground", "--background"], ["--card-foreground", "--card"], ["--popover-foreground", "--popover"], ["--secondary-foreground", "--secondary"], ["--accent-foreground", "--accent"],
        ["--muted-foreground", "--background"], ["--muted-foreground", "--card"], ["--muted-foreground", "--muted"], ["--muted-foreground", "--accent"], ["--destructive", "--card"], ["--destructive", "--background"], ["--destructive-foreground", "--destructive"],
        ["--success", "--card"], ["--success", "--background"], ["--warning", "--card"], ["--warning", "--warning-soft"],
        ["--error-ink", "--error-soft"], ["--notice-warning-ink", "--notice-warning-bg"], ["--connection-ink", "--connection-bg"],
        ["--badge-idle-ink", "--badge-idle-bg"], ["--badge-busy-ink", "--badge-busy-bg"], ["--badge-wait-ink", "--badge-wait-bg"], ["--badge-error-ink", "--badge-error-bg"]] as const) {
        expect(ratio(theme, foreground, background), `${themeName} ${foreground} on ${background}`).toBeGreaterThanOrEqual(4.5);
      }
    });
    it(`indicators meet 3:1 on the card in ${themeName}`, () => {
      for (const indicator of ["--presence-on", "--presence-off"]) expect(ratio(theme, indicator, "--card"), `${themeName} ${indicator}`).toBeGreaterThanOrEqual(3);
    });
  }
  it("the tooltip text meets 4.5:1 on the tooltip", () => {
    const shared = block(":root {");
    expect(contrast(parseColor(shared["--tooltip-foreground"]), parseColor(shared["--tooltip"]))).toBeGreaterThanOrEqual(4.5);
  });
});

describe("colour parsing", () => {
  it("reads what a browser reports for a computed style", () => {
    expect(channels("rgb(255, 255, 255)")).toEqual([255, 255, 255]);
    expect(channels("rgba(0, 0, 0, 0.5)")).toEqual([0, 0, 0]);
    expect(parseColor("rgba(0, 0, 0, 0.5)").a).toBe(0.5);
    expect(parseColor("rgb(0 0 0 / 25%)").a).toBe(0.25);
    expect(channels("color(srgb 1 0.5 0)").map(Math.round)).toEqual([255, 128, 0]);
    expect(channels("oklch(1 0 0)").map(Math.round)).toEqual([255, 255, 255]);
    expect(channels("oklch(0 0 0)").map(Math.round)).toEqual([0, 0, 0]);
    expect(channels("#fffef9").map(Math.round)).toEqual([255, 254, 249]);
    expect(() => parseColor("hsl(0 0% 0%)")).toThrow();
  });
  it("maps an out-of-gamut colour by reducing chroma, so lightness holds", () => {
    const [r, g, b] = channels("oklch(0.5 0.4 262)");
    expect(Math.max(r, g, b)).toBeLessThanOrEqual(255);
    expect(Math.min(r, g, b)).toBeGreaterThanOrEqual(0);
    expect(contrast(parseColor("oklch(0.5 0.4 262)"), parseColor("oklch(1 0 0)"))).toBeGreaterThan(4.5);
  });
});
