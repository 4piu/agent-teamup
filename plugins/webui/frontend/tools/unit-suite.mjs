// The Web UI unit suite's shape, in one place (UNITLOUD, AT-283).
//
// vite.config.ts loads these values for vitest, and tools/run-unit-tests.mjs
// loads the same ones to prove that a run really ran every test file, so the
// two can never drift apart.

import {existsSync, readdirSync, readFileSync} from "node:fs";
import {createRequire, isBuiltin} from "node:module";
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

// The vitest/vite config files at the package root are part of what the
// suite loads at startup: vitest reads one of them, and its imports — vite
// itself today — must be installed. Setup files resolve against the vite
// root (frontend/) and are therefore already part of the scan below it.
const configPattern = /^(vite|vitest)\.config\.[cm]?[jt]s$/;

// Every code file the suite can load at run time, except declaration files
// (nothing imports those at run time).
const codeExtensions = new Set([".ts", ".tsx", ".js", ".jsx", ".mjs", ".cjs"]);
const declarationPattern = /\.d\.[cm]?ts$/;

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

// Every code file the suite can load at run time — the code under its root
// plus the vitest/vite config files at the package root — as absolute paths,
// sorted.
function findSuiteCodeFiles(pkgRoot) {
  const files = walkFiles(join(pkgRoot, unitTestRoot), (path) => codeExtensions.has(extname(path)) && !declarationPattern.test(path));
  for (const entry of readdirSync(pkgRoot)) {
    if (configPattern.test(entry)) files.push(join(pkgRoot, entry));
  }
  return files.sort();
}

// The TypeScript parser, from this package's own install: it tells real
// runtime imports from comments, string and template literals, and type-only
// (erased) imports. It is loaded lazily, so vite.config.ts, which imports
// only the constants above, never loads it; null means the package itself is
// missing, which the preflight reports like any other missing dependency.
const requireParser = createRequire(import.meta.url);
let parser;
function typescript() {
  if (parser === undefined) {
    try {
      parser = requireParser("typescript");
    } catch {
      parser = null;
    }
  }
  return parser;
}

// The packages those files really import at run time, sorted, or null when
// the parser is unavailable.
function importedPackages(files) {
  const ts = typescript();
  if (!ts) return null;
  const packages = new Set();
  const add = (specifier) => {
    if (!specifier || specifier.startsWith(".") || specifier.startsWith("/") || specifier.startsWith("#") || specifier.startsWith("node:") || isBuiltin(specifier)) return;
    const parts = specifier.split("/");
    packages.add(specifier.startsWith("@") ? `${parts[0]}/${parts[1]}` : parts[0]);
  };
  // import "x" with no clause is a side-effect import and runs at load;
  // `import type` is erased. Otherwise a default or namespace binding is a
  // runtime binding, and a named list is erased only when every binding in
  // it is `type`-only. The classifier is declaration-level: an import with a
  // runtime shape counts even if the binding goes unused, which is the safe
  // side — a package a file imports is either a declared dependency or a
  // build error anyway.
  const isTypeOnlyImport = (clause) => {
    if (!clause) return false;
    if (clause.isTypeOnly) return true;
    if (clause.name) return false;
    if (clause.namedBindings && ts.isNamespaceImport(clause.namedBindings)) return false;
    const elements = clause.namedBindings && ts.isNamedImports(clause.namedBindings) ? clause.namedBindings.elements : [];
    return elements.length > 0 && elements.every((element) => element.isTypeOnly);
  };
  // `export * from "x"` re-exports values at runtime; `export {type T} from
  // "x"` is erased along with its binding.
  const hasRuntimeExport = (clause) => {
    if (!clause || !ts.isNamedExports(clause)) return true;
    const elements = clause.elements;
    return elements.length > 0 && elements.some((element) => !element.isTypeOnly);
  };
  for (const file of files) {
    const sourceFile = ts.createSourceFile(file, readFileSync(file, "utf8"), ts.ScriptTarget.ESNext);
    const visit = (node) => {
      if (ts.isImportDeclaration(node)) {
        if (!isTypeOnlyImport(node.importClause)) add(node.moduleSpecifier.text);
      } else if (ts.isExportDeclaration(node) && node.moduleSpecifier) {
        if (!node.isTypeOnly && hasRuntimeExport(node.exportClause)) add(node.moduleSpecifier.text);
      } else if (ts.isCallExpression(node)) {
        // dynamic import(...) has an ImportKeyword callee, not an Identifier
        const callee = node.expression;
        const name = ts.isIdentifier(callee) ? callee.text : callee.kind === ts.SyntaxKind.ImportKeyword ? "import" : undefined;
        if ((name === "import" || name === "require") && node.arguments.length === 1) {
          const argument = node.arguments[0];
          if (ts.isStringLiteral(argument) || ts.isNoSubstitutionTemplateLiteral(argument)) add(argument.text);
        }
      }
      ts.forEachChild(node, visit);
    };
    visit(sourceFile);
  }
  return [...packages].sort();
}

// UNITLOUD L-1: the name of the first suite dependency that is not installed,
// or null when everything is in place: the runner, the parser this check
// itself uses, every environment some test file asks for (at least jsdom
// today), then every package the suite's code really imports.
//
// The environment scan deliberately reads raw file text: vitest itself reads
// the @vitest-environment directive from raw text — a directive in a leading
// comment, a later comment, or even a string literal all switch a file's
// environment (verified against vitest 5.0.1) — so a narrower scan here would
// miss environments vitest applies and let the silent partial run back in.
export function missingUnitTestDependency(pkgRoot) {
  const installed = (name) => existsSync(join(pkgRoot, "node_modules", name));
  if (!installed("vitest")) return "vitest";
  if (!typescript()) return "typescript";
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
  const imports = importedPackages(findSuiteCodeFiles(pkgRoot));
  if (imports === null) return "typescript";
  for (const name of imports) {
    if (!installed(name)) return name;
  }
  return null;
}
