import {readdirSync, readFileSync} from "node:fs";
import {describe, expect, it} from "vitest";

// AT-460 A-2: every catalog is valid JSON, has every English key (no extras), the same {{variables}}, and exactly the plural
// categories Intl.PluralRules gives its language. A missing catalog is itself a failure.
const directory = new URL("./locales/", import.meta.url);
const files = readdirSync(directory).filter(name => /^[a-z]{2}\.json$/.test(name)).sort();
const read = (name: string) => JSON.parse(readFileSync(new URL(name, directory), "utf8")) as Record<string, unknown>;
const english = read("en.json") as Record<string, string>;

const pluralSuffix = /_(zero|one|two|few|many|other)$/;
const variables = (text: string) => [...text.matchAll(/\{\{\s*([\w.]+)\s*(?:,[^}]*)?\}\}/g)].map(match => match[1]).sort();
/** Groups `key_one`, `key_other` into one entry per base key. */
function baseKeys(catalog: Record<string, unknown>) {
  const groups = new Map<string, Set<string>>();
  for (const key of Object.keys(catalog)) {
    const match = pluralSuffix.exec(key);
    const base = match ? key.slice(0, match.index) : key;
    (groups.get(base) ?? groups.set(base, new Set()).get(base)!).add(match ? match[1] : "");
  }
  return groups;
}

describe("the locale catalogs", () => {
  it("has exactly the six catalogs", () => { expect(files).toEqual(["ar.json", "en.json", "es.json", "fr.json", "ru.json", "zh.json"]); });
  it("English keys are <area>.<name> in lower camel case, and every value is a string", () => {
    for (const [key, text] of Object.entries(english)) {
      expect(key, key).toMatch(/^[a-z][A-Za-z0-9]*(\.[A-Za-z0-9<>_-]+)+$/);
      expect(typeof text, key).toBe("string");
    }
  });
  for (const name of files) {
    const language = name.replace(".json", "");
    describe(name, () => {
      const catalog = read(name) as Record<string, string>;
      it("is a flat object of strings", () => {
        for (const [key, value] of Object.entries(catalog)) expect(typeof value, key).toBe("string");
      });
      it("has exactly the plural categories its language uses", () => {
        const categories = new Intl.PluralRules(language).resolvedOptions().pluralCategories;
        for (const [base, suffixes] of baseKeys(catalog)) {
          if (!suffixes.has("") || suffixes.size > 1) {
            expect([...suffixes].sort(), base).toEqual(categories.filter(category => category !== "zero" || suffixes.has("zero")).sort().filter(category => suffixes.has(category)));
            expect(suffixes.has(""), `${base} mixes a plain key with plural forms`).toBe(false);
            for (const category of categories) expect(suffixes.has(category), `${base} lacks ${category}`).toBe(true);
          }
        }
      });
      if (language !== "en") {
        it("has every English key, no extra, and the same variables", () => {
          const wanted = baseKeys(english);
          const have = baseKeys(catalog);
          expect([...have.keys()].sort()).toEqual([...wanted.keys()].sort());
          for (const [base, englishForms] of wanted) {
            // The same shape as English: a plain text stays plain, a plural family stays a family (its categories are checked above).
            expect(have.get(base)!.has(""), `${base} must be ${englishForms.has("") ? "a plain key" : "a plural family"}`).toBe(englishForms.has(""));
            const englishVars = [...englishForms].map(form => new Set(variables(english[form ? `${base}_${form}` : base])));
            const allowed = new Set(englishVars.flatMap(set => [...set]));
            const required = [...allowed].filter(name => englishVars.every(set => set.has(name)));
            for (const form of have.get(base)!) {
              const found = new Set(variables(String(catalog[form ? `${base}_${form}` : base])));
              for (const name of required) expect(found.has(name), `${base}${form ? "_" + form : ""} lost {{${name}}}`).toBe(true);
              for (const name of found) expect(allowed.has(name), `${base}${form ? "_" + form : ""} adds {{${name}}}`).toBe(true);
            }
          }
        });
      }
    });
  }
});

// AT-500 B-13: no text the page shows says "wake", "wakes", "woken" or "waking", in any catalog.
describe("the page never says wake", () => {
  for (const name of files) it(name, () => {
    const found = Object.entries(read(name)).filter(([, text]) => /\bwak(e|es|ing)\b|\bwoken\b/i.test(String(text))).map(([key]) => key);
    expect(found).toEqual([]);
  });
});
