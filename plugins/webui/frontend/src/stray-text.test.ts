import {readFileSync} from "node:fs";
import {fileURLToPath} from "node:url";
import {describe, expect, it} from "vitest";
import {scanSource, sourceFiles, textModules} from "../tools/scan-text.mjs";

// AT-460 A-3: no user-visible literal in the page source outside the catalog, except the reviewed allowlist (L-5 items: names, code,
// key names, the product name). An entry is {file, text, reason}, or {file, all: true, reason} for a file that is not a product screen.
type Allowed = {file: string; text?: string; all?: boolean; reason: string};
const root = fileURLToPath(new URL("./", import.meta.url)).replace(/\/$/, "");
const allowlist = JSON.parse(readFileSync(new URL("./stray-text-allowlist.json", import.meta.url), "utf8")) as Allowed[];

describe("stray texts", () => {
  it("finds wrappers built in local constants and passed to text props", () => {
    const source = '() => { const name = warning ? `Why ${label} is unavailable` : "About " + label; return <button aria-label={name} />; }';
    expect(scanSource("probe.tsx", source).map(item => item.text)).toEqual(["Why {} is unavailable", "About"]);
  });
  it("every allowlist entry says why", () => { for (const entry of allowlist) expect(entry.reason.length, JSON.stringify(entry)).toBeGreaterThan(8); });
  it("no user-visible literal outside the catalog", () => {
    const used = new Set<Allowed>();
    const stray: string[] = [];
    for (const path of sourceFiles(root)) {
      const file = path.slice(root.length + 1);
      for (const item of scanSource(file, readFileSync(path, "utf8"), {textModule: textModules.has(file)})) {
        const entry = allowlist.find(candidate => candidate.file === file && (candidate.all || candidate.text === item.text));
        if (entry) used.add(entry); else stray.push(`${file}:${item.line} [${item.kind}] ${item.text.slice(0, 100)}`);
      }
    }
    expect(stray).toEqual([]);
    expect(allowlist.filter(entry => !used.has(entry)).map(entry => `${entry.file}: ${entry.text ?? "(all)"}`), "allowlist entries that match nothing").toEqual([]);
  });
});
