// AT-472 (LW-2): a keystroke restyles only the message box. Chrome restyles the whole subtree of an ancestor named by a `:has()` rule whenever
// the DOM under it changes (every caret mirror write, every typed character); the page's own state attributes replace those rules.
import {readdirSync, readFileSync, statSync} from "node:fs";
import {describe, expect, it} from "vitest";

const here = new URL("./", import.meta.url);
const cssIn = (directory: URL): string[] => readdirSync(directory).flatMap((name: string) =>
  statSync(new URL(name, directory)).isDirectory() ? cssIn(new URL(`${name}/`, directory)).map(inner => `${name}/${inner}`) : name.endsWith(".css") ? [name] : []);

// These four are the subjects the page's state used to be read through; the guard is a list of known offenders, not a ban on `:has()`
// (a rule on a small widget, such as a list row or a form field, restyles only that widget).
describe("LW-2 no page-wide :has() rule", () => {
  // The subjects whose subtree is the page, the top bar, a message row or a settings form: a `:has()` on one of them is re-evaluated for every
  // DOM change below it. State that these rules read is an attribute the owning component sets on the subject instead.
  const subjects = /(^|[\s,>+~])(\.app-shell|header\.topbar|\.message-row|\.config-entry-form)(\[[^\]]*\])*:(not\(:?)?has\(/;
  const sheets = cssIn(here);
  it("finds the style sheets", () => expect(sheets.length).toBeGreaterThan(5));
  for (const sheet of sheets) {
    it(`${sheet} has none`, () => {
      const css = readFileSync(new URL(sheet, here), "utf8").replace(/\/\*[\s\S]*?\*\//g, "");
      const offenders = css.split("{").map(part => part.split("}").pop()!.trim()).filter(selector => selector.split(",").some(part => subjects.test(part.trim())));
      expect(offenders).toEqual([]);
    });
  }
});
