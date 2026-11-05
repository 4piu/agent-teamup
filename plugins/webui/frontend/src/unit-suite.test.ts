import {mkdirSync, mkdtempSync, rmSync, writeFileSync} from "node:fs";
import {tmpdir} from "node:os";
import {join} from "node:path";
import {expect, test} from "vitest";
import {missingUnitTestDependency} from "../tools/unit-suite.mjs";

// L-1 (spec change 50e0230) checks the packages package.json declares, in
// file order — dependencies before devDependencies — and nothing else: no
// test files are read, no imports parsed, no versions compared.

function install(root: string, name: string) {
  mkdirSync(join(root, "node_modules", name), {recursive: true});
  writeFileSync(join(root, "node_modules", name, "package.json"), "{}");
}

test("names the first declared package that is not installed, in package.json order (UNITLOUD L-1)", () => {
  const root = mkdtempSync(join(tmpdir(), "unitloud-preflight-"));
  try {
    install(root, "present");
    writeFileSync(join(root, "package.json"), JSON.stringify({
      dependencies: {"present": "1.0.0", "zz-first-missing": "1.0.0", "aa-also-missing": "1.0.0"},
      devDependencies: {"dev-also-missing": "1.0.0"},
    }));
    // file order wins over alphabetical order, and dependencies come before
    // devDependencies
    expect(missingUnitTestDependency(root)).toBe("zz-first-missing");
  } finally {
    rmSync(root, {recursive: true, force: true});
  }
});

test("a full install has nothing missing (UNITLOUD L-1)", () => {
  const root = mkdtempSync(join(tmpdir(), "unitloud-preflight-"));
  try {
    install(root, "present");
    install(root, "present-dev");
    writeFileSync(join(root, "package.json"), JSON.stringify({
      dependencies: {"present": "1.0.0"},
      devDependencies: {"present-dev": "1.0.0"},
    }));
    expect(missingUnitTestDependency(root)).toBe(null);
  } finally {
    rmSync(root, {recursive: true, force: true});
  }
});
