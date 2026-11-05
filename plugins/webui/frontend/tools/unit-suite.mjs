// The Web UI unit suite's shape, in one place (UNITLOUD, AT-283).
//
// vite.config.ts loads these values for vitest, and tools/run-unit-tests.mjs
// loads the same ones to prove that a run really ran every test file, so the
// two can never drift apart.

import {existsSync, readdirSync, readFileSync} from "node:fs";
import {join, relative, sep} from "node:path";

// vitest's own default exclude, pinned here so that "every test file found"
// means exactly the files vitest runs.
export const unitTestExclude = ["**/node_modules/**", "**/.git/**"];

// The environment test files run in, unless a file's @vitest-environment
// comment asks for another one.
export const unitTestEnvironment = "node";

export const unitTestInclude = ["**/*.test.ts", "**/*.test.tsx"];

// The suite's root inside the package (also the vite build root).
export const unitTestRoot = "frontend";

// An environment name maps to the package vitest needs to run it; any other
// name is a custom environment, which vitest loads from a package named
// vitest-environment-<name>.
const environmentPackages = {jsdom: "jsdom", "happy-dom": "happy-dom", "edge-runtime": "edge-runtime"};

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

// Every test file the suite's settings select, as absolute paths, sorted.
export function findUnitTestFiles(pkgRoot) {
  const root = join(pkgRoot, unitTestRoot);
  const files = [];
  const walk = (dir) => {
    for (const entry of readdirSync(dir, {withFileTypes: true})) {
      const full = join(dir, entry.name);
      if (entry.isDirectory()) {
        walk(full);
      } else if (entry.isFile()) {
        const path = relative(root, full).split(sep).join("/");
        if (includePatterns.some((pattern) => pattern.test(path)) && !excludePatterns.some((pattern) => pattern.test(path))) {
          files.push(full);
        }
      }
    }
  };
  walk(root);
  return files.sort();
}

// UNITLOUD L-1: the name of the first suite dependency that is not installed,
// or null when everything is in place. The runner itself first, then every
// environment some test file asks for (at least jsdom today).
export function missingUnitTestDependency(pkgRoot, testFiles) {
  const installed = (name) => existsSync(join(pkgRoot, "node_modules", name));
  if (!installed("vitest")) return "vitest";
  const environments = new Set([unitTestEnvironment]);
  for (const file of testFiles) {
    const asked = readFileSync(file, "utf8").match(/@vitest-environment\s+([^\s*]+)/);
    if (asked) environments.add(asked[1]);
  }
  for (const environment of environments) {
    if (environment === "node") continue;
    const name = environmentPackages[environment] ?? `vitest-environment-${environment}`;
    if (!installed(name)) return name;
  }
  return null;
}
