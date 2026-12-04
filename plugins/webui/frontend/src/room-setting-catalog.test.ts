import {readFileSync} from "node:fs";
import {describe, expect, it} from "vitest";
import en from "./locales/en.json";
import {hasKey} from "./i18n";

// AT-460 L-6: every setting the room can send has a label and help in the catalog, and the English text is the room's own wording.
// The room's catalog is the Go table in internal/configprovider/keys.go; it is read from the repository so a new setting fails here.
const source = readFileSync(new URL("../../../../internal/configprovider/keys.go", import.meta.url), "utf8");
const labels = new Map([...source.matchAll(/\{"(\w+)", "\w+", "([^"]*)", "\w+"(?:, "\w*")?\},/g)].map(match => [match[1], match[2]] as const));
const meanings = new Map<string, string>();
for (const block of source.matchAll(/var (?:meanings|specialMeanings|settingMeanings) = map\[string\]string\{([\s\S]*?)\n\}/g))
  for (const match of block[1].matchAll(/"(\w+)":\s*"((?:[^"\\]|\\.)*)"/g)) meanings.set(match[1], match[2]);

describe("room setting texts in the catalog", () => {
  it("reads the room's settings from its source", () => { expect(labels.size).toBeGreaterThan(20); });
  it("has a label and help for every key the room can send, equal to the room's English", () => {
    const catalog = en as Record<string, string>;
    for (const [key, label] of labels) {
      expect(catalog[`room.setting.${key}.label`], key).toBe(label);
      expect(catalog[`room.setting.${key}.help`], key).toBe(meanings.get(key));
      expect(hasKey(`room.setting.${key}.label`), key).toBe(true);
    }
  });
  it("has no catalog entry for a setting the room no longer has", () => {
    const keys = Object.keys(en).filter(key => /^room\.setting\./.test(key)).map(key => key.split(".")[2]);
    for (const key of keys) expect(labels.has(key), key).toBe(true);
  });
});
