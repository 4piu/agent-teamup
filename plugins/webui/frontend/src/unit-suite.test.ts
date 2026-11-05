import {mkdirSync, mkdtempSync, rmSync, writeFileSync} from "node:fs";
import {tmpdir} from "node:os";
import {join} from "node:path";
import {expect, test} from "vitest";
import {missingUnitTestDependency} from "../tools/unit-suite.mjs";

test("names the first missing suite dependency: runner, environment, then import (UNITLOUD L-1)", () => {
  const root = mkdtempSync(join(tmpdir(), "unitloud-preflight-"));
  try {
    mkdirSync(join(root, "frontend", "src"), {recursive: true});
    // A test file that needs jsdom and imports react-dom, plus app code it
    // exercises that imports markdown-it: all three must be checked. The
    // fixture strings deliberately name only real suite dependencies (jsdom,
    // vitest, react-dom, markdown-it), because the preflight scans source
    // text and a fake package named here would become a requirement of this
    // very suite; the environment directive is concatenated for the same
    // reason, so this file's own text never declares an environment.
    writeFileSync(join(root, "frontend", "src", "app.test.tsx"), "// @vitest-environment " + "jsdom\nimport {expect} from 'vitest';\nimport 'react-dom/server';\n");
    writeFileSync(join(root, "frontend", "src", "app.ts"), 'import MarkdownIt from "markdown-it";\n');
    const install = (name: string) => mkdirSync(join(root, "node_modules", name), {recursive: true});
    expect(missingUnitTestDependency(root)).toBe("vitest");
    install("vitest");
    expect(missingUnitTestDependency(root)).toBe("jsdom");
    install("jsdom");
    // Non-environment dependencies the suite's files import: app code first
    // (markdown-it sorts before react-dom), then the test file's own import.
    expect(missingUnitTestDependency(root)).toBe("markdown-it");
    install("markdown-it");
    expect(missingUnitTestDependency(root)).toBe("react-dom");
    install("react-dom");
    expect(missingUnitTestDependency(root)).toBe(null);
  } finally {
    rmSync(root, {recursive: true, force: true});
  }
});
