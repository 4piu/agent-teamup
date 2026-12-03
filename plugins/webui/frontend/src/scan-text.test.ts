import {describe, expect, it} from "vitest";
import {scanSource} from "../tools/scan-text.mjs";

// AT-460 A-3: the scanner itself finds what it must (a text that is only visible, whatever its shape) and leaves catalog keys alone.
const found = (source: string) => scanSource("probe.tsx", `export const X = () => ${source};`, {}).map(item => item.text);

describe("the stray-text scanner", () => {
  it("finds JSX text, one word or several, in a child or an expression child", () => {
    expect(found("<p>retry</p>")).toEqual(["retry"]);
    expect(found('<p>{"retry"}</p>')).toEqual(["retry"]);
    expect(found('<p>{"try again"}</p>')).toEqual(["try again"]);
    expect(found('<p>{ok ? "yes" : "no"}</p>')).toEqual(["yes", "no"]);
    expect(found('<p>{ok && "Oops"}</p>')).toEqual(["Oops"]);
  });
  it("finds a literal fallback after a catalog key and a literal title", () => {
    expect(found('<Alert title={t("probe.title", "Visible fallback")} />')).toEqual(["Visible fallback"]);
    expect(found('<Alert title="Visible title" />')).toEqual(["Visible title"]);
  });
  it("respects local shadowing and leaves catalog keys and non-text props alone", () => {
    const source = '() => { const name = "Outer label"; return (() => { const name = t("probe.label"); const skin = "technical class"; return <button aria-label={name} className={skin} />; })(); }';
    expect(found(source)).toEqual([]);
  });
  it("finds a text kept in an object or a table (the accent names)", () => {
    expect(scanSource("probe.ts", 'export const presets = [{id: "teal", label: "Teal"}];', {}).map(item => item.text)).toEqual(["Teal"]);
    expect(scanSource("probe.ts", 'export const note = {text: "Saved", other: "x"};', {}).map(item => item.text)).toEqual(["Saved"]);
    expect(scanSource("probe.ts", 'export const note = {text: words("a.b")};', {}).map(item => item.text)).toEqual([]);
  });
  it("finds an object label written inside JSX, and leaves catalog keys there alone", () => {
    expect(found('<Radio {...{label: "Teal"}} />')).toEqual(["Teal"]);
    expect(found('<Picker choice={{label: "Teal"}} />')).toEqual(["Teal"]);
    expect(found('<Picker choice={{label: t("accent.teal")}} />')).toEqual([]);
    expect(found('<Picker choice={{id: "teal", label: words("accent.teal")}} />')).toEqual([]);
  });
  it("leaves catalog keys, class names and comparisons alone", () => {
    expect(found('<p>{t("probe.title")}</p>')).toEqual([]);
    expect(found('<p>{ok ? t("probe.a") : valueText("probe.b", x)}</p>')).toEqual([]);
    expect(found('<p className={on ? "a b" : "c"}>{t("x.y")}</p>')).toEqual([]);
    expect(found('<p>{kind === "retry" ? t("x.y") : null}</p>')).toEqual([]);
  });
});
