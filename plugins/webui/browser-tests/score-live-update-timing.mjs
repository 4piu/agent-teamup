import {readFileSync} from "node:fs";

// Collect desktop runs of input-keeps-up.spec.ts --grep 'updates while typing'
// in alternating main/candidate pairs. Keep each live-arrivals-typing.json and
// the start/end load and foreign-process records for both runs. Each JSONL row
// is {attempt, loads: [four one-minute loads], failures: [], record, compare}.
// The main arm (record) and candidate arm (compare) each contain errors (all
// functional/runner failures) and longest_task_ms (max of the two by_kind
// values in the attachment). Stop at 10 qualified pairs or 20 attempts.
const minimumPairs = 10;
const maximumAttempts = 20;
const longTaskMs = 50;
const maximumMedianRatio = 1.10;

function median(values) {
  const sorted = values.toSorted((left, right) => left - right);
  const middle = Math.floor(sorted.length / 2);
  return sorted.length % 2 ? sorted[middle] : (sorted[middle - 1] + sorted[middle]) / 2;
}

function validatePair(pair, index) {
  if (pair.attempt !== index + 1 || !Array.isArray(pair.loads) || pair.loads.length !== 4 ||
      !pair.loads.every(load => Number.isFinite(load) && load >= 0)) {
    throw new Error(`Pair ${index + 1} needs an ordered attempt number and four valid load readings`);
  }
  if (!Array.isArray(pair.failures) || pair.failures.length) {
    throw new Error(`Pair ${pair.attempt} has runner or functional failures`);
  }
  for (const arm of ["record", "compare"]) {
    const result = pair[arm];
    if (!Array.isArray(result?.errors) || result.errors.length ||
        !Number.isFinite(result.longest_task_ms) || result.longest_task_ms < 0) {
      throw new Error(`Pair ${pair.attempt} has invalid or failing ${arm} evidence`);
    }
  }
}

try {
  if (process.argv.length !== 3) throw new Error("Usage: node score-live-update-timing.mjs <pairs.jsonl>");
  const pairs = readFileSync(process.argv[2], "utf8").trim().split(/\r?\n/).map(line => JSON.parse(line));
  if (pairs.length > maximumAttempts) throw new Error(`At most ${maximumAttempts} pairs may be collected`);
  pairs.forEach(validatePair);

  const counted = pairs.filter(pair => pair.loads.every(load => load < 2));
  if (counted.length < minimumPairs) {
    throw new Error(`Only ${counted.length} of ${pairs.length} pairs qualify by load (need ${minimumPairs})`);
  }

  const main = counted.map(pair => pair.record.longest_task_ms);
  const candidate = counted.map(pair => pair.compare.longest_task_ms);
  const mainLong = main.filter(task => task > longTaskMs).length;
  const candidateLong = candidate.filter(task => task > longTaskMs).length;
  const mainMedian = median(main);
  const candidateMedian = median(candidate);
  const pass = candidateLong <= mainLong + 1 && candidateMedian <= maximumMedianRatio * mainMedian;

  console.log(`${pass ? "PASS" : "FAIL"}: ${counted.length}/${pairs.length} load-qualified pairs`);
  console.log(`Runs over ${longTaskMs} ms: main ${mainLong}, candidate ${candidateLong} (limit ${mainLong + 1})`);
  console.log(`Median longest task: main ${mainMedian} ms, candidate ${candidateMedian} ms (limit ${maximumMedianRatio}× main)`);
  process.exitCode = pass ? 0 : 1;
} catch (error) {
  console.error(error.message);
  process.exitCode = 1;
}
