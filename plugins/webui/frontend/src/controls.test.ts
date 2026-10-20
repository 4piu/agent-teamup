import {readdirSync, readFileSync, statSync} from "node:fs";
import {describe, expect, it} from "vitest";
import {findBareVariants, findRawControls, isBareChecked, isChecked, rawControls} from "./control-rules";

const dir = new URL("./", import.meta.url);
/** Every file under src/, as a path relative to it. */
const walk = (folder = ""): string[] => readdirSync(new URL(folder, dir)).flatMap((name) => statSync(new URL(`${folder}${name}`, dir)).isDirectory() ? walk(`${folder}${name}/`) : [`${folder}${name}`]);
const sources = () => walk().filter(isChecked);

describe("the raw-control check", () => {
  it("finds each of the five elements, with its line, open or self-closing", () => {
    for (const element of rawControls) {
      expect(findRawControls("x.tsx", `const a = 1;\nexport const A = () => <div>\n  <${element} type="x">y</${element}>\n</div>;`)).toEqual([{file: "x.tsx", line: 3, element}]);
      expect(findRawControls("x.tsx", `export const A = () => <${element} />;`)).toEqual([{file: "x.tsx", line: 1, element}]);
    }
  });
  it("ignores components that share a name's prefix, comments, strings and text", () => {
    const source = `// <button> in a comment\n/* <input /> */\nconst s = "<select>";\nconst t = \`<textarea>\`;\nexport const A = () => <div><Button/><IconButton/><Select/><TextField/><Dialog/>a &lt;button&gt;</div>;`;
    expect(findRawControls("x.tsx", source)).toEqual([]);
  });
  it("reports every occurrence in file order", () => {
    expect(findRawControls("x.tsx", "export const A = () => <><button/><input/>\n<button>\n</button></>;").map((item) => [item.element, item.line])).toEqual([["button", 1], ["input", 1], ["button", 2]]);
  });
  it("applies to .tsx files outside src/ui/ and not to tests", () => {
    expect(isChecked("app.tsx")).toBe(true);
    expect(isChecked("sub/app.tsx")).toBe(true);
    expect(isChecked("ui/button.tsx")).toBe(false);
    expect(isChecked("ui/deep/x.tsx")).toBe(false);
    expect(isChecked("app.test.tsx")).toBe(false);
    expect(isChecked("control-rules.ts")).toBe(false);
  });
  it("finds no raw control outside src/ui/ in the Web UI source", () => {
    const findings = sources().flatMap((file) => findRawControls(file, readFileSync(new URL(file, dir), "utf8")));
    expect(findings.map((item) => `${item.file}:${item.line} <${item.element}>`)).toEqual([]);
  });
});

describe("the retired bare Button variant", () => {
  it("finds a variant or data-variant attribute or property set to bare, with its line", () => {
    expect(findBareVariants("x.tsx", 'export const A = () => <div>\n<Button variant="bare">a</Button></div>;')).toEqual([{file: "x.tsx", line: 2}]);
    expect(findBareVariants("x.tsx", "export const A = () => <Button variant={'bare'} />;")).toEqual([{file: "x.tsx", line: 1}]);
    expect(findBareVariants("x.tsx", 'export const A = () => <button data-variant="bare" />;')).toEqual([{file: "x.tsx", line: 1}]);
    expect(findBareVariants("x.ts", 'export const props = {variant: "bare"};')).toEqual([{file: "x.ts", line: 1}]);
  });
  it("ignores the other variants, other attributes and the word in text", () => {
    expect(findBareVariants("x.tsx", 'export const A = () => <div><Button variant="ghost"/><Button variant={v}/><Radio name="bare" label="bare"/>bare</div>;')).toEqual([]);
  });
  it("finds no bare variant in the Web UI source, and its stylesheet has no rule for one", () => {
    const findings = walk().filter(isBareChecked).flatMap((file) => findBareVariants(file, readFileSync(new URL(file, dir), "utf8")));
    expect(findings.map((item) => `${item.file}:${item.line}`)).toEqual([]);
    const css = walk().filter((file) => file.endsWith(".css")).filter((file) => /data-variant=["']?bare/.test(readFileSync(new URL(file, dir), "utf8")));
    expect(css).toEqual([]);
  });
});
