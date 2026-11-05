import {mkdirSync, mkdtempSync, rmSync, writeFileSync} from "node:fs";
import {tmpdir} from "node:os";
import {join} from "node:path";
import {expect, test} from "vitest";
import {missingUnitTestDependency} from "../tools/unit-suite.mjs";

// The fixtures below name fake packages freely: the preflight tells real
// imports from source text, so a package mentioned only in a fixture string
// is never a requirement. Only the environment directive (the one vitest
// reads from raw file text) stays split across two string pieces: a whole
// directive written here would switch this file's own environment and add a
// suite requirement.

test("names the first missing suite dependency: runner, environment, then imports (UNITLOUD L-1)", () => {
  const root = mkdtempSync(join(tmpdir(), "unitloud-preflight-"));
  try {
    mkdirSync(join(root, "frontend", "src"), {recursive: true});
    // A test file that needs jsdom and imports react-dom, plus app code
    // importing a package that exists only in source.
    writeFileSync(join(root, "frontend", "src", "app.test.tsx"), "// @vitest-environment " + "jsdom\nimport {expect} from 'vitest';\nimport 'react-dom/server';\n");
    writeFileSync(join(root, "frontend", "src", "app.ts"), "import Widget from 'missing-example-package';\nexport {Widget};\n");
    const install = (name: string) => mkdirSync(join(root, "node_modules", name), {recursive: true});
    expect(missingUnitTestDependency(root)).toBe("vitest");
    install("vitest");
    expect(missingUnitTestDependency(root)).toBe("jsdom");
    install("jsdom");
    // Non-environment imports, sorted: the app code's package first, then
    // the test file's own react-dom.
    expect(missingUnitTestDependency(root)).toBe("missing-example-package");
    install("missing-example-package");
    expect(missingUnitTestDependency(root)).toBe("react-dom");
    install("react-dom");
    expect(missingUnitTestDependency(root)).toBe(null);
  } finally {
    rmSync(root, {recursive: true, force: true});
  }
});

function preflightOf(files: Array<[string, string]>, packages: string[]): string | null {
  const root = mkdtempSync(join(tmpdir(), "unitloud-preflight-"));
  try {
    mkdirSync(join(root, "frontend", "src"), {recursive: true});
    for (const [name, source] of files) writeFileSync(join(root, name), source);
    for (const name of packages) mkdirSync(join(root, "node_modules", name), {recursive: true});
    return missingUnitTestDependency(root);
  } finally {
    rmSync(root, {recursive: true, force: true});
  }
}

test("a config import at the package root is a suite dependency (UNITLOUD L-1, review P2-1)", () => {
  expect(preflightOf([
    ["vite.config.ts", "import {defineConfig} from 'vite';\nexport default defineConfig({});\n"],
    ["frontend/src/example.test.ts", "export {};\n"],
  ], ["vitest"])).toBe("vite");
});

test("comments, strings, templates and type-only imports are not dependencies (UNITLOUD L-1, review P2-2)", () => {
  for (const source of [
    "// import 'missing-comment-package';\nexport {};\n",
    "const source = \"import 'missing-example-package';\";\nexport {source};\n",
    "const source = `import 'missing-template-package';`;\nexport {source};\n",
    "import type {Example} from 'missing-types-package';\nexport {};\n",
  ]) {
    expect(preflightOf([["frontend/src/example.test.ts", source]], ["vitest"])).toBe(null);
  }
});

test("dynamic imports and require calls are dependencies (UNITLOUD L-1)", () => {
  expect(preflightOf([
    ["frontend/src/example.test.ts", "const p = import('missing-dynamic-package');\nconst q = require('missing-require-package');\nexport {p, q};\n"],
  ], ["vitest"])).toBe("missing-dynamic-package");
});
