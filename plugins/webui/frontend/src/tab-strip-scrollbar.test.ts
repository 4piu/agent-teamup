// A tab strip with scroll arrows draws no scrollbar over its tab names (every other scrolling area keeps the thin one).
import {readFileSync} from "node:fs";
import {expect, it} from "vitest";

it("the arrowed tab strip hides its scrollbar", () => {
  const css = readFileSync(new URL("./styles.css", import.meta.url), "utf8").replace(/\/\*[\s\S]*?\*\//g, "");
  const rule = /(?:^|\})\s*\.settings-tabs\s*\{([^}]*)\}/.exec(css)?.[1] ?? "";
  expect(rule).toMatch(/scrollbar-width:\s*none\s*!important/);
  expect(css).toMatch(/\.settings-tabs::-webkit-scrollbar\s*\{\s*display:\s*none/);
});
