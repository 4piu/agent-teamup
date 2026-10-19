import {readFileSync} from "node:fs";
import {describe, expect, it} from "vitest";
import {generate} from "../tools/emoji-data.mjs";
import {emojiSections} from "./emoji-data";

const root = new URL("../../../../", import.meta.url);
const source = readFileSync(new URL("third_party/unicode/emoji-test.txt", root), "utf8");

/** The strings of the Go table's fullyQualified array, unescaped. */
function goTable(): string[] {
  const text = readFileSync(new URL("internal/emoji/table.go", root), "utf8");
  const body = text.slice(text.indexOf("var fullyQualified"));
  const entries = [...body.matchAll(/^\t"(.*)",$/gm)].map((match) => match[1]);
  return entries.map((entry) => entry.replace(/\\u([0-9a-fA-F]{4})|\\U([0-9a-fA-F]{8})/g, (_, short, long) => String.fromCodePoint(parseInt(short ?? long, 16))));
}

describe("the emoji data generator", () => {
  it("reproduces the committed emoji-data.ts from the vendored table", () => {
    expect(generate(source)).toBe(readFileSync(new URL("plugins/webui/frontend/src/emoji-data.ts", root), "utf8"));
  });
  it("keeps Unicode's groups in file order and drops Component", () => {
    expect(emojiSections.map(([group]) => group)).toEqual(["Smileys & Emotion", "People & Body", "Animals & Nature", "Food & Drink", "Travel & Places", "Activities", "Objects", "Symbols", "Flags"]);
  });
  it("offers exactly the emoji the server accepts, none twice", () => {
    const web = emojiSections.flatMap(([, items]) => items.map(([emoji]) => emoji));
    expect(new Set(web).size).toBe(web.length);
    expect(web).toHaveLength(3963);
    const go = goTable();
    expect(go.length).toBeGreaterThan(3900);
    expect([...web].sort()).toEqual([...go].sort());
  });
  it("refuses a table without a version or without fully-qualified emoji", () => {
    expect(() => generate("# group: Flags\n")).toThrow(/version/);
    expect(() => generate("# Version: 1.0\n# group: Flags\n")).toThrow(/no fully-qualified/);
    expect(() => generate("# Version: 1.0\n# group: Flags\n1F3C1 ; fully-qualified # nonsense")).toThrow(/malformed comment/);
  });
  it("skips unqualified forms and the Component group, and names each emoji", () => {
    const text = ["# Version: 9.9", "# group: Component", "1F3FB ; fully-qualified # 🏻 E1.0 light skin tone", "# group: Flags", "1F3C1 ; fully-qualified # 🏁 E1.0 chequered flag",
      "263A ; unqualified # ☺ E0.6 smiling face"].join("\n");
    expect(generate(text)).toContain('["Flags",[["🏁","chequered flag"]]]');
    expect(generate(text)).not.toContain("light skin tone");
  });
});
