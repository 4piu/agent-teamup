import {describe, expect, it} from "vitest";
import {channels, contrast, parseColor, type RGB} from "./color";
import {declarations, namedColours, tokenFiles, viewportUnits, violations} from "./token-rules";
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
  it("flags nested rules, and ignores keyframes and custom properties that hold tokens", () => {
    expect(violations("@media (max-width: 40rem) { .a { border-radius: 12px; } }")).toHaveLength(1);
    expect(violations(".a { --x: var(--primary); --y: 12px; --z: calc(var(--space-2) * 2); } @keyframes spin { to { transform: rotate(1turn); } }")).toEqual([]);
  });
  it("flags a raw colour hidden in a custom property", () => {
    expect(violations(".a { --x: #fff; }")).toEqual([expect.stringMatching(/raw hex colour.*--x/)]);
    expect(violations(".a { --x: rgb(1 2 3); }")).toEqual([expect.stringMatching(/raw colour function.*--x/)]);
    expect(violations(".a { --y: rebeccapurple; }")).toEqual([expect.stringMatching(/named colour.*--y/)]);
    expect(violations(".a { --z: 1px solid 0 0 tomato; }")).toHaveLength(1);
  });
  it("detects every CSS named colour, in colour properties and gradients", () => {
    expect(namedColours).toHaveLength(148);
    for (const colour of ["rebeccapurple", "darkslategray", "lightgoldenrodyellow", "mediumvioletred", "yellowgreen"]) {
      expect(violations(`.a { color: ${colour}; }`), colour).toHaveLength(1);
      expect(violations(`.a { background: linear-gradient(to right, ${colour}, var(--card)); }`), colour).toHaveLength(1);
      expect(violations(`.a { filter: drop-shadow(0 0 2px ${colour}); }`), colour).toHaveLength(1);
    }
    expect(violations(".a { color: currentColor; background: transparent; font-family: monospace; }")).toEqual([]);
  });
  it("flags raw padding, margin and gap, and accepts tokens and relative values", () => {
    expect(violations(".a { padding: 0.5rem 12px; margin-top: -8px; gap: 4px; scroll-padding-top: 1rem; row-gap: 2px; }")).toHaveLength(5);
    expect(violations(".a { padding: 0 var(--space-2); margin: auto -1px; gap: calc(var(--space-2) * 2); padding-bottom: calc(var(--space-4) + env(safe-area-inset-bottom)); margin-left: 10%; width: 12px; }")).toEqual([]);
  });
  it("accepts every viewport unit, standalone and inside math functions, but still rejects absolute lengths", () => {
    const units = ["vw", "vh", "vmin", "vmax", "svw", "svh", "svmin", "svmax", "lvw", "lvh", "lvmin", "lvmax", "dvw", "dvh", "dvmin", "dvmax", "vi", "vb", "svi", "svb", "lvi", "lvb", "dvi", "dvb"];
    expect(viewportUnits.split("|").sort()).toEqual([...units].sort());
    for (const unit of units) {
      for (const value of [`2${unit}`, `-1.5${unit}`, `calc(100${unit} - var(--space-4))`, `min(4${unit}, var(--space-8))`, `max(2${unit}, 1%)`, `clamp(1${unit}, 2${unit}, 3${unit})`]) {
        expect(violations(`.a { padding: ${value}; }`), `padding: ${value}`).toEqual([]);
        expect(violations(`.a { margin-left: ${value}; gap: ${value}; }`), `margin/gap: ${value}`).toEqual([]);
      }
      for (const value of [`calc(100${unit} - 4px)`, `min(4${unit}, 2rem)`, `clamp(1${unit}, 2em, 3${unit})`, `calc(1${unit} + 3pt)`]) expect(violations(`.a { padding: ${value}; }`), value).toHaveLength(1);
    }
    for (const value of ["4px", "0.5rem", "2em", "3pt", "1ch", "2cqw", "5vx", "4dvz", "10svq"]) expect(violations(`.a { gap: ${value}; }`), value).toHaveLength(1);
  });
  it("flags raw transition and animation durations and easings", () => {
    expect(violations(".a { transition: opacity 0.2s; }")).toHaveLength(1);
    expect(violations(".a { transition: opacity var(--duration-fast) ease-out; }")).toHaveLength(1);
    expect(violations(".a { animation: spin 800ms linear infinite; }")).toHaveLength(1);
    expect(violations(".a { transition-timing-function: cubic-bezier(0.4, 0, 0.2, 1); animation-duration: .4s; }")).toHaveLength(2);
    expect(violations(".a { transition: transform var(--duration-normal) var(--ease), visibility 0s linear var(--duration-normal); animation: spin var(--duration-spin) linear infinite; }")).toEqual([]);
  });
  it("finds no raw value in any stylesheet outside the token files", () => {
    const scanned = Object.entries(named).filter(([name]) => !tokenFiles.includes(name));
    expect(scanned.length).toBeGreaterThanOrEqual(8);
    expect(scanned.reduce((total, [, css]) => total + declarations(css).length, 0)).toBeGreaterThan(900);
    expect(scanned.flatMap(([name, css]) => violations(css, name))).toEqual([]);
  });
  it("covers every stylesheet in the source tree", () => {
    expect(Object.keys(named).sort()).toEqual(["accent-presets.css", "app.css", "config-settings.css", "conversation.css", "dialog-controls.css", "dialog-results.css", "file-viewer.css", "member-card.css", "member-row.css", "phone.css", "questions.css", "room-instructions.css", "shadcn-variants.css", "shadcn.css", "sidebar-order.css", "styles.css", "tokens.css", "ui/ui.css", "usage.css", "worker-conversation.css"]);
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
        ["--badge-idle-ink", "--badge-idle-bg"], ["--badge-busy-ink", "--badge-busy-bg"], ["--badge-wait-ink", "--badge-wait-bg"], ["--error-ink", "--badge-danger-bg"]] as const) {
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
