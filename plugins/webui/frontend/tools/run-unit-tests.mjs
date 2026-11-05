#!/usr/bin/env node
// The Web UI unit suite entry point (UNITLOUD, AT-283).
//
// L-1  Before any test file runs, every dependency the suite needs must be
//      installed. A missing one stops the run with exit code 2 and one line
//      naming it and the command that installs it.
// L-2  A complete run reports how many test files ran. If that is not every
//      test file found, the run fails with exit code 1 and names the files
//      that did not run, so a partial run never looks like ordinary test
//      failures.
//
// Extra command-line arguments reach vitest unchanged (for example
// `npm test -- --maxWorkers=2`). A run with file filters is a partial run by
// request: it still reports its count, but the difference is not a failure.
import {spawnSync} from "node:child_process";
import {mkdtempSync, readFileSync, rmSync} from "node:fs";
import {tmpdir} from "node:os";
import {join, relative, resolve} from "node:path";
import {fileURLToPath} from "node:url";
import {findUnitTestFiles, missingUnitTestDependency} from "./unit-suite.mjs";

// The script sits at plugins/webui/frontend/tools/, so the package root is
// three levels up.
const pkgRoot = resolve(fileURLToPath(import.meta.url), "../../..");
const vitestArgs = process.argv.slice(2);
const fileFilters = vitestArgs.filter((arg) => !arg.startsWith("-"));

// L-1: nothing runs unless the suite's dependencies are installed.
const testFiles = findUnitTestFiles(pkgRoot);
const missing = missingUnitTestDependency(pkgRoot, testFiles);
if (missing) {
  console.error(`The web UI test dependencies are not installed (${missing} is missing). Run "npm ci" in plugins/webui, then run the tests again.`);
  process.exit(2);
}

// L-2: run the suite with its usual output plus a JSON report of what ran.
const reportDir = mkdtempSync(join(tmpdir(), "webui-unit-"));
const reportFile = join(reportDir, "results.json");
const vitest = join(pkgRoot, "node_modules", "vitest", "vitest.mjs");
const run = spawnSync(process.execPath, [
  vitest, "run",
  "--reporter=default",
  "--reporter=json",
  `--outputFile.json=${reportFile}`,
  ...vitestArgs,
], {cwd: pkgRoot, stdio: "inherit"});

let ran = null;
try {
  ran = new Set(JSON.parse(readFileSync(reportFile, "utf8")).testResults.map((result) => resolve(result.name)));
} catch {
  // vitest failed before writing its report; the count cannot be verified.
} finally {
  rmSync(reportDir, {recursive: true, force: true});
}

if (ran === null) {
  console.error("vitest did not report which test files ran, so the run cannot be counted as complete.");
  process.exit(1);
}

const notRun = testFiles.filter((file) => !ran.has(file));
console.log(`Unit suite: ${testFiles.length - notRun.length} of ${testFiles.length} test files ran.`);

if (notRun.length > 0 && fileFilters.length > 0) {
  console.log(`File filters were given, so this was a partial run by request; ${notRun.length} found test files did not run.`);
} else if (notRun.length > 0) {
  console.error(`The unit suite did not run every test file (UNITLOUD L-2). Test files that did not run:`);
  for (const file of notRun) console.error(`  ${relative(pkgRoot, file)}`);
}

// The run's own failure code stands, a silent partial run fails with 1, and
// exit code 2 stays reserved for missing dependencies (L-1).
let code = run.status ?? 1;
if (code === 2) code = 1;
if (notRun.length > 0 && fileFilters.length === 0 && code === 0) code = 1;
process.exit(code);
