// The scroll arrows of a tab strip are the design system's chevron icons in round outline icon buttons, with no fade over the strip.
import {readFileSync} from "node:fs";
import {renderToStaticMarkup} from "react-dom/server";
import {expect, it} from "vitest";
import {TabCue} from "./icons";

it("draws the arrows as chevron icons, not text glyphs", () => {
  expect(renderToStaticMarkup(<TabCue previous />)).toContain('data-icon="chevron-left"');
  expect(renderToStaticMarkup(<TabCue />)).toContain('data-icon="chevron-right"');
  expect(renderToStaticMarkup(<TabCue />)).not.toMatch(/[‹›]/);
});

it("covers the strip end with a solid fill and no gradient", () => {
  const css = readFileSync(new URL("./styles.css", import.meta.url), "utf8").replace(/\/\*[\s\S]*?\*\//g, "");
  expect(css).not.toMatch(/settings-tab-cue[^{]*\{[^}]*gradient/);
  expect(css).not.toContain("--settings-tab-cue-fade");
  expect(css).toMatch(/\.settings-tabs-wrap:has\(> \.settings-tab-cue\[data-side="right"\]\)::after\s*\{[^}]*background:\s*var\(--surface-raised\)/);
});

it("keeps at least --space-3 of cover between the arrow's ring and a cut tab", () => {
  const css = readFileSync(new URL("./styles.css", import.meta.url), "utf8").replace(/\/\*[\s\S]*?\*\//g, "");
  // The cover is the button, its inset from the outer edge (--space-1) and the clear gap (--space-3): --space-4 beyond the button.
  expect(css).toMatch(/--settings-tab-cue-width:\s*calc\(var\(--settings-tab-cue-size\)\s*\+\s*var\(--space-4\)\)/);
  expect(css).toMatch(/\.settings-tab-cue\[data-side="right"\]\s*\{\s*inset-inline-end:\s*var\(--space-1\)/);
});
