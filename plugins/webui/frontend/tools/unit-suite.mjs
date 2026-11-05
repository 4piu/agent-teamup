// The Web UI unit suite's shape, in one place (UNITLOUD, AT-283).
//
// vite.config.ts loads these values for vitest, and tools/run-unit-tests.mjs
// loads the same ones to prove that a run really ran every test file, so the
// two can never drift apart.

import {existsSync, readdirSync, readFileSync} from "node:fs";
import {dirname, join, relative, sep} from "node:path";

// vitest's own default exclude, pinned here so that "every test file found"
// means exactly the files vitest runs.
export const unitTestExclude = ["**/node_modules/**", "**/.git/**"];

// The environment test files run in, unless a file's @vitest-environment
// comment asks for another one.
export const unitTestEnvironment = "node";

export const unitTestInclude = ["**/*.test.ts", "**/*.test.tsx"];

// The suite's root inside the package (also the vite build root).
export const unitTestRoot = "frontend";

// A small glob matcher for this suite's own patterns: `**/` crosses directory
// levels, `*` stays inside one, `?` is one character. Anything it does not
// support fails loudly instead of counting files wrong.
function globToRegExp(pattern) {
  let source = "";
  for (let i = 0; i < pattern.length;) {
    const char = pattern[i];
    if (char === "*") {
      if (pattern[i + 1] === "*") {
        if (pattern[i + 2] === "/") {
          source += "(?:[^/]+/)*";
          i += 3;
        } else {
          source += ".*";
          i += 2;
        }
      } else {
        source += "[^/]*";
        i += 1;
      }
    } else if (char === "?") {
      source += "[^/]";
      i += 1;
    } else if (char === "{" || char === "[" || char === "!") {
      throw new Error(`the unit test glob "${pattern}" uses "${char}", which this matcher does not support`);
    } else {
      source += char.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
      i += 1;
    }
  }
  return new RegExp(`^${source}$`);
}

const includePatterns = unitTestInclude.map(globToRegExp);
const excludePatterns = unitTestExclude.map(globToRegExp);

function walkFiles(root, keep) {
  const files = [];
  const walk = (dir) => {
    for (const entry of readdirSync(dir, {withFileTypes: true})) {
      const full = join(dir, entry.name);
      if (entry.isDirectory()) {
        walk(full);
      } else if (entry.isFile()) {
        const path = relative(root, full).split(sep).join("/");
        if (!excludePatterns.some((pattern) => pattern.test(path)) && keep(path)) files.push(full);
      }
    }
  };
  walk(root);
  return files.sort();
}

// Every test file the suite's settings select, as absolute paths, sorted.
export function findUnitTestFiles(pkgRoot) {
  return walkFiles(join(pkgRoot, unitTestRoot), (path) => includePatterns.some((pattern) => pattern.test(path)));
}

// A declared package counts as installed when its package.json is reachable
// by Node's node_modules lookup starting from the package root (npm ci
// places every declared dependency there; the walk also covers layouts that
// keep dependencies in an ancestor's node_modules).
function resolvesFrom(pkgRoot, name) {
  let directory = pkgRoot;
  for (;;) {
    if (existsSync(join(directory, "node_modules", name, "package.json"))) return true;
    const parent = dirname(directory);
    if (parent === directory) return false;
    directory = parent;
  }
}

// UNITLOUD L-1 (spec change 50e0230, 2026-11-05): the name of the first
// package from package.json — dependencies, then devDependencies, each in
// file order — whose package.json does not resolve from the package root,
// or null when the install is complete. The test files' imports are not
// read or parsed and versions are not compared: a file that imports
// something undeclared and fails to load is L-2's failure to report.
// An unreadable manifest gets the same interface rather than a crash.
export function missingUnitTestDependency(pkgRoot) {
  let manifest;
  try {
    manifest = JSON.parse(readFileSync(join(pkgRoot, "package.json"), "utf8"));
  } catch {
    return "package.json";
  }
  const declared = [...Object.keys(manifest.dependencies ?? {}), ...Object.keys(manifest.devDependencies ?? {})];
  for (const name of declared) {
    if (!resolvesFrom(pkgRoot, name)) return name;
  }
  return null;
}
