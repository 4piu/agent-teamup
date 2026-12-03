// Merges `src/locales/parts/*.json` (one fragment per extraction area) into the flat English catalog `src/locales/en.json`.
// A key in two fragments, or a fragment key already in en.json with different text, is an error. Keys are written sorted.
import {existsSync, readdirSync, readFileSync, writeFileSync} from "node:fs";
import {join} from "node:path";
import {fileURLToPath} from "node:url";

const locales = fileURLToPath(new URL("../src/locales/", import.meta.url));
const target = join(locales, "en.json");
const merged = JSON.parse(readFileSync(target, "utf8"));
const origin = new Map(Object.keys(merged).map(key => [key, "en.json"]));
const parts = join(locales, "parts");
for (const name of existsSync(parts) ? readdirSync(parts).filter(file => file.endsWith(".json")).sort() : []) {
  for (const [key, text] of Object.entries(JSON.parse(readFileSync(join(parts, name), "utf8")))) {
    if (key in merged && merged[key] !== text) throw new Error(`Key ${key} is in ${origin.get(key)} and ${name} with different text.`);
    merged[key] = text; origin.set(key, name);
  }
}
const sorted = Object.fromEntries(Object.keys(merged).sort().map(key => [key, merged[key]]));
writeFileSync(target, JSON.stringify(sorted, null, 2) + "\n");
console.log(`en.json: ${Object.keys(sorted).length} keys`);
