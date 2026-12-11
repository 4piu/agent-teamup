// The draft file chip has even padding, and its hover underline sits under the file name only.
import {readFileSync} from "node:fs";
import {expect, it} from "vitest";

const css = readFileSync(new URL("./styles.css", import.meta.url), "utf8").replace(/\/\*[\s\S]*?\*\//g, "");
const rule = (selector: string) => new RegExp(`(?:^|\\})\\s*${selector.replace(/[.[\]()]/g, "\\$&")}\\s*\\{([^}]*)\\}`).exec(css)?.[1] ?? "";

it("pads the chip's link evenly top and bottom", () => {
  expect(rule(".draft-file")).toMatch(/padding:\s*var\(--space-1\)\s+var\(--space-1_5\)\s*;/);
});
it("underlines the name, not the whole link or the size line", () => {
  expect(css).toMatch(/\.draft-file:is\(:hover, :focus-visible\) :is\(\.ui-truncated, \.ui-truncated \*\)\s*\{\s*text-decoration:\s*underline/);
  expect(css).toMatch(/\.draft-file:is\(:hover, :focus-visible\)\s*\{\s*text-decoration:\s*none\s*!important/);
  expect(rule(".draft-file-label small")).toMatch(/text-decoration:\s*none/);
});
