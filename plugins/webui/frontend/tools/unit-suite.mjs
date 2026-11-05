// The Web UI unit suite's shape, in one place (UNITLOUD, AT-283).
//
// vite.config.ts loads these values for vitest, and tools/run-unit-tests.mjs
// loads the same ones to prove that a run really ran every test file, so the
// two can never drift apart.

import {existsSync, readdirSync, readFileSync} from "node:fs";
import {extname, join, relative, sep} from "node:path";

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

// Every code file the suite can load at run time — the test files plus the
// app and tool code they import — as absolute paths, sorted. Declaration
// files are left out: nothing imports them at run time.
const codeExtensions = new Set([".ts", ".tsx", ".js", ".jsx", ".mjs", ".cjs"]);
const declarationPattern = /\.d\.[cm]?ts$/;

function findSuiteCodeFiles(pkgRoot) {
  return walkFiles(join(pkgRoot, unitTestRoot), (path) => codeExtensions.has(extname(path)) && !declarationPattern.test(path));
}

// The packages those files import by bare module specifier, sorted: what must
// be in node_modules for the suite to load at all.
function importedPackages(files) {
  const packages = new Set();
  const imports = [
    /\bfrom\s*["']([^"']+)["']/g,
    /\bimport\s*\(\s*["']([^"']+)["']\s*\)/g,
    /\brequire\s*\(\s*["']([^"']+)["']\s*\)/g,
    /\bimport\s+["']([^"']+)["']/g,
  ];
  for (const file of files) {
    const source = readFileSync(file, "utf8");
    for (const pattern of imports) {
      for (const match of source.matchAll(pattern)) {
        const specifier = match[1];
        if (specifier.startsWith(".") || specifier.startsWith("/") || specifier.startsWith("#") || specifier.startsWith("node:")) continue;
        const parts = specifier.split("/");
        packages.add(specifier.startsWith("@") ? `${parts[0]}/${parts[1]}` : parts[0]);
      }
    }
  }
  return [...packages].sort();
}

// UNITLOUD L-1: the name of the first suite dependency that is not installed,
// or null when everything is in place: the runner itself, then every
// environment some test file asks for (at least jsdom today), then every
// package the suite's code imports (react, react-dom, ...).
export function missingUnitTestDependency(pkgRoot) {
  const installed = (name) => existsSync(join(pkgRoot, "node_modules", name));
  if (!installed("vitest")) return "vitest";
  const environments = new Set([unitTestEnvironment]);
  for (const file of findUnitTestFiles(pkgRoot)) {
    const asked = readFileSync(file, "utf8").match(/@vitest-environment\s+([A-Za-z0-9._-]+)/);
    if (asked) environments.add(asked[1]);
  }
  for (const environment of [...environments].sort()) {
    if (environment === "node") continue;
    const name = environmentPackages[environment] ?? `vitest-environment-${environment}`;
    if (!installed(name)) return name;
  }
  for (const name of importedPackages(findSuiteCodeFiles(pkgRoot))) {
    if (!installed(name)) return name;
  }
  return null;
}
