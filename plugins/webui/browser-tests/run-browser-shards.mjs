#!/usr/bin/env node
import {spawn} from 'node:child_process';
import {memorySnapshot, memorySummary} from './browser-memory.mjs';
import {createServer} from 'node:net';
import {availableParallelism, homedir, loadavg} from 'node:os';
import {existsSync, mkdirSync, readFileSync, readdirSync, rmSync, statfsSync, writeFileSync} from 'node:fs';
import {dirname, join, resolve} from 'node:path';
import {fileURLToPath} from 'node:url';

const script = fileURLToPath(import.meta.url);
const plugin = resolve(dirname(script), '..');
const playwright = join(plugin, 'node_modules/@playwright/test/cli.js');
const settingError = 'TEAMUP_BROWSER_SHARDS must be a whole number from 1 to 16.';
const delay = ms => new Promise(done => setTimeout(done, ms));

// Loaded as a Playwright reporter as well as a CLI. The annotation survives
// blob merging into both HTML and JSON, including skipped/expected failures.
export default class ShardReporter {
  onBegin(_config, suite) {
    this.tests = suite.allTests();
    for (const test of this.tests) test.annotations.push({type: 'shard', description: `${process.env.TEAMUP_BROWSER_SHARD_INDEX}/${process.env.TEAMUP_BROWSER_SHARDS}`});
  }
  onTestEnd(test) {
    // Runtime skip/fail annotations replace the onBegin list. Restore the
    // shard before the following blob reporter records the final test state.
    if (!test.annotations.some(annotation => annotation.type === 'shard')) {
      test.annotations.push({type: 'shard', description: `${process.env.TEAMUP_BROWSER_SHARD_INDEX}/${process.env.TEAMUP_BROWSER_SHARDS}`});
    }
  }
  onEnd(result) {
    const cases = (this.tests ?? []).map(test => ({
      id: test.id, file: test.location.file, line: test.location.line,
      title: test.titlePath(), project: test.parent.project()?.name,
      shard: Number(process.env.TEAMUP_BROWSER_SHARD_INDEX),
      expectedStatus: test.expectedStatus, outcome: test.outcome(),
      results: test.results.map(value => ({status: value.status, retry: value.retry, duration: value.duration, errors: value.errors.map(error => error.message ?? String(error))}))
    }));
    writeFileSync(join(process.env.TEAMUP_BROWSER_OUTPUT_DIR, 'cases.json'), JSON.stringify({status: result.status, duration: result.duration, cases}, null, 2));
  }
}

function resourceValues() {
  const disk = statfsSync(plugin);
  const memory = /^MemAvailable:\s+(\d+)\s+kB$/m.exec(readFileSync('/proc/meminfo', 'utf8'));
  if (!memory) throw new Error('MemAvailable is unavailable.');
  return {disk: disk.bavail * disk.bsize, load: loadavg()[0], memory: Number(memory[1]) * 1024};
}

async function waitForResources(stopping) {
  const previous = new Map();
  for (;;) {
    if (stopping()) throw new Error('interrupted before starting');
    const values = resourceValues();
    console.log(`Resources: disk=${values.disk} bytes free; load=${values.load}; memory=${values.memory} bytes available; CPUs=${availableParallelism()}.`);
    const waits = [
      ['disk', values.disk, values.disk >= 5_000_000_000],
      ['load', values.load, values.load < 12],
      ['memory', values.memory, values.memory >= 4_000_000_000]
    ].filter(([, , passed]) => !passed);
    if (!waits.length) return values;
    for (const [name, value] of waits) {
      if (previous.get(name) !== value) console.log(`Waiting for ${name}: ${value}.`);
      previous.set(name, value);
    }
    // Keep signal handling responsive while retaining the specified 30 s poll.
    for (let tick = 0; tick < 30 && !stopping(); tick++) await delay(1000);
  }
}

function processRecord(pid) {
  try {
    const raw = readFileSync(`/proc/${pid}/stat`, 'utf8');
    const fields = raw.slice(raw.lastIndexOf(')') + 2).split(' ');
    return {pid: Number(pid), ppid: Number(fields[1]), group: Number(fields[2]), start: fields[19], state: fields[0]};
  } catch { return undefined; }
}
const sameProcess = record => {
  const now = processRecord(record.pid);
  return now?.start === record.start && now.state !== 'Z';
};

// Remember descendants before an unexpected parent exit can orphan them.
// Start ticks prevent a recycled PID from receiving a cleanup signal.
function rememberProcesses(shards) {
  const records = readdirSync('/proc').filter(name => /^\d+$/.test(name)).map(processRecord).filter(Boolean);
  for (const shard of shards) {
    const parents = new Set([...shard.owned.values()].filter(sameProcess).map(value => value.pid));
    if (shard.child?.pid) parents.add(shard.child.pid);
    let changed;
    do {
      changed = false;
      for (const record of records) if (parents.has(record.ppid) && !parents.has(record.pid)) {
        parents.add(record.pid); shard.owned.set(record.pid, record); changed = true;
      }
    } while (changed);
    if (shard.child?.pid) {
      const record = processRecord(shard.child.pid);
      if (record) shard.owned.set(record.pid, record);
    }
  }
}

function signalOwned(shard, signal) {
  for (const record of [...shard.owned.values()].reverse()) if (sameProcess(record)) {
    try { process.kill(record.pid, signal); } catch (error) { if (error.code !== 'ESRCH') throw error; }
  }
}

async function cleanProcesses(shards) {
  rememberProcesses(shards);
  for (const shard of shards) signalOwned(shard, 'SIGTERM');
  for (let tick = 0; tick < 20 && shards.some(s => [...s.owned.values()].some(sameProcess)); tick++) await delay(100);
  for (const shard of shards) signalOwned(shard, 'SIGKILL');
  for (let tick = 0; tick < 20 && shards.some(s => [...s.owned.values()].some(sameProcess)); tick++) await delay(100);
  return shards.flatMap(shard => [...shard.owned.values()].filter(sameProcess));
}

async function reservePort(port = 0) {
  const server = createServer();
  await new Promise((done, reject) => {server.once('error', reject); server.listen({host: '127.0.0.1', port}, done);});
  return {port: server.address().port, release: () => new Promise(done => server.close(done))};
}

async function launch(shard, count, config, extra, blobs, stopping) {
  await shard.reservation.release();
  shard.reservation = undefined;
  if (stopping()) {shard.stopped = 'interrupted before starting'; return;}
  const browserPath = process.env.PLAYWRIGHT_BROWSERS_PATH ?? join(homedir(), '.cache/ms-playwright');
  const home = join(shard.output, 'home');
  const folders = {HOME: home, XDG_CONFIG_HOME: join(home, 'config'), XDG_CACHE_HOME: join(home, 'cache'), XDG_DATA_HOME: join(home, 'data'), XDG_STATE_HOME: join(home, 'state'), XDG_RUNTIME_DIR: join(home, 'runtime'), TMPDIR: join(home, 'tmp')};
  for (const path of Object.values(folders)) mkdirSync(path, {recursive: true, mode: 0o700});
  const args = [playwright, 'test', '--config', config, ...extra, `--shard=${shard.index}/${count}`, '--reporter', `${script},blob`];
  const env = {...process.env, ...folders, PLAYWRIGHT_BROWSERS_PATH: browserPath,
    TEAMUP_MOCK_PORT: String(shard.port), TEAMUP_BROWSER_SHARDS: String(count),
    TEAMUP_BROWSER_SHARD_INDEX: String(shard.index), TEAMUP_BROWSER_OUTPUT_DIR: shard.output,
    PLAYWRIGHT_BLOB_OUTPUT_FILE: join(blobs, `shard-${shard.index}.zip`)};
  shard.child = spawn(process.execPath, args, {cwd: plugin, env, detached: true, stdio: ['ignore', 'pipe', 'pipe']});
  const prefix = chunk => process.stdout.write(`[shard ${shard.index}] ${chunk}`);
  shard.child.stdout.on('data', prefix); shard.child.stderr.on('data', prefix);
  writeFileSync(join(shard.output, 'process.json'), JSON.stringify({pid: shard.child.pid, port: shard.port, home, command: [process.execPath, ...args]}, null, 2));
  await new Promise(done => {
    shard.child.once('error', error => {shard.stopped = error.message; done();});
    shard.child.once('close', (code, signal) => {shard.code = code; shard.signal = signal; done();});
  });
  if (shard.signal) shard.stopped = `signal ${shard.signal}`;
  const manifest = join(shard.output, 'cases.json');
  if (existsSync(manifest)) {
    shard.report = JSON.parse(readFileSync(manifest, 'utf8'));
    if (shard.report.status === 'timedout') shard.stopped = 'timed out';
    else if (shard.report.status === 'interrupted') shard.stopped ??= 'interrupted';
    else if (shard.code !== 0 && shard.report.status !== 'failed') shard.stopped ??= `exit code ${shard.code}`;
  } else shard.stopped ??= `exit code ${shard.code ?? 'unknown'} without a complete report`;
}

async function mergeReports(blobs, output, stopping, running) {
  if (!readdirSync(blobs).some(name => name.endsWith('.zip'))) throw new Error('No shard reports were produced.');
  if (stopping()) return false;
  const child = spawn(process.execPath, [playwright, 'merge-reports', '--reporter=html,json', blobs], {
    cwd: plugin, stdio: 'inherit', env: {...process.env, PLAYWRIGHT_HTML_OUTPUT_DIR: output, PLAYWRIGHT_HTML_OPEN: 'never', PLAYWRIGHT_JSON_OUTPUT_NAME: join(output, 'results.json')}
  });
  running.child = child;
  return await new Promise((done, reject) => {child.once('error', reject);child.once('close', code => done(code === 0));});
}

async function main() {
  const raw = process.env.TEAMUP_BROWSER_SHARDS ?? '4';
  if (!/^\d+$/.test(raw) || Number(raw) < 1 || Number(raw) > 16) {console.error(settingError); return 2;}
  const count = Number(raw), [suite = 'browser', ...extra] = process.argv.slice(2);
  const config = suite === 'catalog' ? 'playwright.catalog.config.ts' : 'playwright.config.ts';
  if (!['browser', 'catalog'].includes(suite)) throw new Error(`Unknown browser suite: ${suite}`);
  // Distribution, output and reporter switches belong to the runner. Other
  // Playwright filters/options pass through to every shard without rewriting.
  if (extra.some(arg => /^--(?:shard|output|reporter|config)(?:=|$)/.test(arg))) throw new Error('Shard, config, output and reporter options are owned by the browser runner.');
  let interrupted = false;
  const shards = [], merging = {owned: new Map()};
  const stop = () => {
    interrupted = true; rememberProcesses([...shards, merging]);
    for (const shard of [...shards, merging]) signalOwned(shard, 'SIGTERM');
  };
  process.on('SIGINT', stop); process.on('SIGTERM', stop);
  const started = Date.now();
  let resources, merged = false, failure, output, memoryBefore, memory, setupFailure;
  let sampler;
  try {
    resources = await waitForResources(() => interrupted);
    const root = join(plugin, 'test-results');
    output = join(root, 'merged');
    const blobs = join(root, 'shard-blobs');
    rmSync(output, {recursive: true, force: true}); rmSync(blobs, {recursive: true, force: true});
    mkdirSync(output, {recursive: true}); mkdirSync(blobs, {recursive: true});
    memoryBefore = memorySnapshot();
    const requestedPort = process.env.TEAMUP_MOCK_PORT;
    if (requestedPort !== undefined && (!/^\d+$/.test(requestedPort) || Number(requestedPort) < 1 || Number(requestedPort) + count - 1 > 65535)) throw new Error('TEAMUP_MOCK_PORT must provide a valid consecutive port range.');
    for (let index = 1; index <= count; index++) {
      const shard = {index, output: join(root, `shard-${index}`), owned: new Map()}; shards.push(shard);
      rmSync(shard.output, {recursive: true, force: true}); mkdirSync(shard.output, {recursive: true});
      const port = requestedPort === undefined ? 0 : Number(requestedPort) + index - 1;
      if (port === 4179) throw new Error('Port 4179 is reserved and cannot be used by browser shards.');
      do {shard.reservation = await reservePort(port);if (shard.reservation.port === 4179) {await shard.reservation.release();shard.reservation = undefined;}} while (!shard.reservation);
      shard.port = shard.reservation.port;
    }
    console.log(`Starting ${count} ${suite} shard(s): ${shards.map(s => `${s.index}=127.0.0.1:${s.port}`).join(', ')}.`);
    sampler = setInterval(() => rememberProcesses(shards), 500);
    await Promise.all(shards.map(shard => launch(shard, count, config, extra, blobs, () => interrupted)));
    merged = await mergeReports(blobs, output, () => interrupted, merging);
  } catch (error) {failure = error.message; console.error(failure);}
  finally {
    clearInterval(sampler);
    for (const shard of shards) if (shard.reservation) await shard.reservation.release();
    const leftovers = await cleanProcesses([...shards, merging]);
    if (leftovers.length) failure = `Cleanup could not stop PIDs ${leftovers.map(p => p.pid).join(', ')}.`;
    try {
      if (!memoryBefore) throw new Error('No before-case browser-container memory snapshot.');
      memory = memorySummary(memoryBefore, memorySnapshot());
      if (memory.setupFailure) setupFailure = memory.reasons.join(' ');
    } catch (error) {setupFailure = `Memory recording failed: ${error.message}`;}
    const cases = shards.flatMap(shard => shard.report?.cases ?? []);
    const duplicates = cases.filter((test, index) => cases.findIndex(other => other.id === test.id) !== index);
    if (duplicates.length) failure = 'Duplicate case IDs in shard reports.';
    const failed = cases.filter(test => test.outcome === 'unexpected');
    const passed = !interrupted && !failure && merged && shards.length === count && shards.every(s => s.code === 0 && !s.stopped) && !failed.length;
    const status = setupFailure ? 'setup-failure' : passed ? 'passed' : 'failed';
    const summary = {status, verdict: setupFailure ? null : status, setupFailure, memory, suite, shards: count, startedAt: new Date(started).toISOString(), wallMilliseconds: Date.now() - started, resources, interrupted, merged, failure,
      shardResults: shards.map(s => ({shard: s.index, port: s.port, pid: s.child?.pid, code: s.code, signal: s.signal, stopped: s.stopped, trackedPIDs: [...s.owned.values()]})), cases, cleanup: {remainingPIDs: leftovers.map(p => p.pid)}};
    if (output) {mkdirSync(output, {recursive: true}); writeFileSync(join(output, 'manifest.json'), JSON.stringify(summary, null, 2));}
    process.off('SIGINT', stop); process.off('SIGTERM', stop);
    console.log(`Browser suite status: ${status}${setupFailure ? ` (no verdict: ${setupFailure})` : ''}.`);
    if (memory) console.log(`Browser-container memory: peak=${memory.peakBytes} bytes; cap=${memory.capBytes} bytes; oom_kill delta=${memory.oomKillDelta}; margin=${(memory.marginFraction * 100).toFixed(2)}%.`);
    console.log(`Browser suite wall time: ${(summary.wallMilliseconds / 1000).toFixed(2)}s.`);
    for (const test of failed) console.error(`Failed: ${test.title.filter(Boolean).join(' › ')} [shard ${test.shard}].`);
    for (const shard of shards) if (shard.stopped || failure || interrupted) console.error(`Shard ${shard.index} stopped: ${shard.stopped ?? failure ?? 'runner interrupted'}.`);
    return setupFailure ? 2 : passed ? 0 : 1;
  }
}

if (process.argv[1] && resolve(process.argv[1]) === script) {
  main().then(code => {process.exitCode = code;}).catch(error => {console.error(error.message);process.exitCode = 1;});
}
