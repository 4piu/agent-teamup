import {spawnSync} from "node:child_process";
import {resolve} from "node:path";
import {fileURLToPath} from "node:url";
import {expect, test} from "vitest";

const pkgRoot = resolve(fileURLToPath(import.meta.url), "../../..");

test("an option value in the spaced form never waives the completeness check (UNITLOUD L-2)", () => {
  // "--maxWorkers 2": the value 2 must not be mistaken for a file filter.
  // The filtered child runs one test file; the run must still fail, name the
  // files that did not run, and say how to run a subset.
  const run = spawnSync(process.execPath, [
    resolve(pkgRoot, "frontend", "tools", "run-unit-tests.mjs"),
    "--maxWorkers", "2", "src/tokens.test.ts",
  ], {cwd: pkgRoot, encoding: "utf8", timeout: 90000});
  expect(run.status).toBe(1);
  const output = `${run.stdout ?? ""}${run.stderr ?? ""}`;
  expect(output).toContain("did not run");
  expect(output).toContain("complete run");
}, 90000);
