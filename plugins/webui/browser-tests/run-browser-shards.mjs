#!/usr/bin/env node
import {spawn} from 'node:child_process';
import {memorySnapshot, memorySummary} from './browser-memory.mjs';
import {createServer} from 'node:net';
import {availableParallelism, homedir, loadavg} from 'node:os';
import {existsSync, mkdirSync, readFileSync, readdirSync, rmSync, statfsSync, symlinkSync, writeFileSync} from 'node:fs';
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

async function waitForResources(stopping, loadLimit = 12) {
  const previous = new Map();
  for (;;) {
    if (stopping()) throw new Error('interrupted before starting');
    const values = resourceValues();
    console.log(`Resources: disk=${values.disk} bytes free; load=${values.load}; memory=${values.memory} bytes available; CPUs=${availableParallelism()}.`);
    const waits = [
      ['disk', values.disk, values.disk >= 5_000_000_000],
      ['load', values.load, values.load < loadLimit],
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
    const activeChild = shard.child?.pid && shard.child.exitCode === null && shard.child.signalCode === null;
    if (activeChild) parents.add(shard.child.pid);
    let changed;
    do {
      changed = false;
      for (const record of records) if (parents.has(record.ppid) && !parents.has(record.pid)) {
        parents.add(record.pid); shard.owned.set(record.pid, record); changed = true;
      }
    } while (changed);
    if (activeChild) {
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

async function launch(shard, count, steps, extra, blobs, stopping) {
  if (shard.reservation) {await shard.reservation.release(); shard.reservation = undefined;}
  if (stopping()) {shard.stopped = 'interrupted before starting'; if (!shard.phase && shard.index === 1) proofResolved(false); return;}
  const browserPath = process.env.PLAYWRIGHT_BROWSERS_PATH ?? join(homedir(), '.cache/ms-playwright');
  const home = join(shard.output, 'home');
  const folders = {HOME: home, XDG_CONFIG_HOME: join(home, 'config'), XDG_CACHE_HOME: join(home, 'cache'), XDG_DATA_HOME: join(home, 'data'), XDG_STATE_HOME: join(home, 'state'), XDG_RUNTIME_DIR: join(home, 'runtime'), TMPDIR: join(home, 'tmp')};
  for (const path of Object.values(folders)) mkdirSync(path, {recursive: true, mode: 0o700});
  // FONTFACE FF-2: the launcher installed the faces into the container's data home; each shard's own data home sees them.
  const fonts = join(process.env.XDG_DATA_HOME ?? '', 'fonts');
  if (process.env.XDG_DATA_HOME && existsSync(fonts) && !existsSync(join(folders.XDG_DATA_HOME, 'fonts'))) symlinkSync(fonts, join(folders.XDG_DATA_HOME, 'fonts'));
  const real = {TEAMUP_W6_SCRATCH_ROOT: join(process.env.TEAMUP_W6_SCRATCH_ROOT, `${shard.phase ?? 'default'}-s${shard.index}`), TEAMUP_W6_EVIDENCE_ROOT: join(shard.output, 'real-evidence')};
  for (const path of [real.TEAMUP_W6_SCRATCH_ROOT, real.TEAMUP_W6_EVIDENCE_ROOT].filter(Boolean)) mkdirSync(path, {recursive: true, mode: 0o700});
  const baseEnv = {...process.env, ...folders, ...real, PLAYWRIGHT_BROWSERS_PATH: browserPath,
    TEAMUP_MOCK_PORT: String(shard.port), TEAMUP_BROWSER_SHARDS: String(count),
    TEAMUP_BROWSER_SHARD_INDEX: String(shard.index)};
  shard.code = 0;
  shard.report = {status: 'passed', duration: 0, cases: []};
  shard.configResults = [];
  if (!shard.phase) {
    // The other shards wait for the proof, so a wrong font stops the run before any case.
    if (shard.index === 1) {try {await runFontProof(shard, baseEnv);} finally {proofResolved(shard.fontProof?.ok === true);}}
    else if (!await proofDone) shard.stopped = 'font proof failed on shard 1';
  }
  for (const [index, step] of steps.entries()) {
    if (shard.stopped) break;
    if (stopping()) {shard.stopped ??= 'runner interrupted'; break;}
    const output = index === 0 ? shard.output : join(shard.output, step.name);
    mkdirSync(output, {recursive: true});
    // A filter may select only the other config; reject a globally empty
    // selection after all shard reports are collected instead of per config.
    const args = [playwright, 'test', '--config', step.config, ...extra, ...(step.filters ?? []), '--pass-with-no-tests', `--shard=${shard.index}/${count}`, '--reporter', `${script},blob`];
    const env = {...baseEnv, TEAMUP_BROWSER_OUTPUT_DIR: output, PLAYWRIGHT_BLOB_OUTPUT_FILE: join(blobs, `shard-${shard.index}-${step.name}.zip`)};
    let command = process.execPath, commandArgs = args, container;
    // Native focus cases opt into headed Chromium. A display per shard keeps
    // their real windows independent of the other shards' focus.
    if (step.name === 'browser') {command = 'xvfb-run'; commandArgs = ['-a', process.execPath, ...args];}
    shard.child = spawn(command, commandArgs, {cwd: plugin, env, detached: true, stdio: ['ignore', 'pipe', 'pipe']});
    const prefix = chunk => process.stdout.write(`[shard ${shard.index}/${step.name}] ${chunk}`);
    shard.child.stdout.on('data', prefix); shard.child.stderr.on('data', prefix);
    const processInfo = {pid: shard.child.pid, port: shard.port, home, config: step.config, container, command: [command, ...commandArgs]};
    shard.configResults.push(processInfo);
    writeFileSync(join(shard.output, 'process.json'), JSON.stringify({...processInfo, configs: shard.configResults}, null, 2));
    let code, signal;
    await new Promise(done => {
      shard.child.once('error', error => {shard.stopped = error.message; done();});
      shard.child.once('close', (value, stoppedBy) => {code = value; signal = stoppedBy; done();});
    });
    Object.assign(processInfo, {code, signal});
    if (code !== 0) shard.code = 1;
    if (signal) {shard.signal = signal; shard.stopped = `signal ${signal}`;}
    const manifest = join(output, 'cases.json');
    if (existsSync(manifest)) {
      const report = JSON.parse(readFileSync(manifest, 'utf8'));
      shard.report.cases.push(...report.cases); shard.report.duration += report.duration;
      if (report.status === 'timedout') shard.stopped = 'timed out';
      else if (report.status === 'interrupted') shard.stopped ??= 'interrupted';
      else if (code !== 0 && report.status !== 'failed') shard.stopped ??= `exit code ${code}`;
    } else shard.stopped ??= `exit code ${code ?? 'unknown'} without a complete report`;
    if (shard.stopped) break;
  }
  shard.report.status = shard.stopped ? 'interrupted' : shard.code ? 'failed' : 'passed';
  writeFileSync(join(shard.output, 'cases.json'), JSON.stringify(shard.report, null, 2));
}


// FONTFACE FF-3: shard 1 runs one case before its cases that records which font Chromium renders at 400, 600 and 700. Inter at each
// weight is required, or the shard stops and the run fails.
let proofResolved;
const proofDone = new Promise(done => {proofResolved = done;});
const requiredFaces = {400: 'Inter-Regular', 600: 'Inter-SemiBold', 700: 'Inter-Bold'};
function fontProofResult(path) {
  if (!existsSync(path)) return {ok: false, reason: 'the font proof case produced no result'};
  const {nodes} = JSON.parse(readFileSync(path, 'utf8'));
  const rendered = {};
  for (const [weight, face] of Object.entries(requiredFaces)) {
    const fonts = nodes?.[weight]?.fonts ?? [];
    rendered[weight] = {text: nodes?.[weight]?.text, fonts: fonts.map(font => ({family: font.familyName, face: font.postScriptName, glyphs: font.glyphCount, custom: font.isCustomFont}))};
    if (!fonts.length || !fonts.every(font => /^Inter( |$)/.test(font.familyName) && font.postScriptName === face)) {
      return {ok: false, rendered, reason: `weight ${weight} renders ${fonts.map(font => `${font.familyName}/${font.postScriptName}`).join(', ') || 'nothing'}, not Inter/${face}`};
    }
  }
  return {ok: true, rendered};
}
async function runFontProof(shard, baseEnv) {
  const output = join(shard.output, 'fontface');
  mkdirSync(output, {recursive: true});
  const args = [playwright, 'test', '--config', 'browser-tests/playwright.fontface.config.ts'];
  // An acceptance case may opt the normal shard into a non-loopback host.
  // The independent font proof keeps its fixed 127.0.0.1 fixture origin.
  const {TEAMUP_MOCK_HOST: _mockHost, ...proofEnv} = baseEnv;
  const child = spawn(process.execPath, args, {cwd: plugin, env: {...proofEnv, TEAMUP_BROWSER_OUTPUT_DIR: output}, detached: true, stdio: ['ignore', 'pipe', 'pipe']});
  shard.child = child;
  const prefix = chunk => process.stdout.write(`[shard ${shard.index}/fontface] ${chunk}`);
  child.stdout.on('data', prefix); child.stderr.on('data', prefix);
  const code = await new Promise(done => {child.once('error', () => done(1)); child.once('close', value => done(value ?? 1));});
  const result = fontProofResult(join(output, 'fontface.json'));
  shard.fontProof = {...result, ok: result.ok && code === 0, exitCode: code};
  if (!shard.fontProof.ok) shard.stopped = `font proof failed: ${result.reason ?? `exit code ${code}`}`;
}

function selectsDesktop(extra) {
  const projects = [];
  for (let index = 0; index < extra.length; index++) {
    if (extra[index].startsWith('--project=')) projects.push(extra[index].slice('--project='.length));
    else if (extra[index] === '--project') projects.push(extra[++index] ?? '');
  }
  return !projects.length || projects.some(pattern => new RegExp(`^${pattern.replace(/[.+?^${}()|[\]\\]/g, '\\$&').replace(/\*/g, '.*')}$`).test('desktop'));
}

export function scalediskPlan(suite, extra) {
  if (suite !== 'browser') return {required: false, project: 'desktop', args: [], status: 'not-applicable', reason: `the ${suite} suite does not own the scaled-disk check`};
  if (!selectsDesktop(extra)) return {required: false, project: 'desktop', args: [], status: 'skipped', reason: 'the run selects no desktop tests'};
  // The check owns its three cases and desktop-only config. Focused file,
  // grep and project filters belong to the selected browser cases, not here.
  return {required: true, project: 'desktop', args: ['--project=desktop'], status: 'pending'};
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
  const raw = process.env.TEAMUP_BROWSER_SHARDS ?? '2';
  if (!/^\d+$/.test(raw) || Number(raw) < 1 || Number(raw) > 16) {console.error(settingError); return 2;}
  const count = Number(raw), [suite = 'browser', ...extra] = process.argv.slice(2);
  const at367Existing = 'image overlay owns page touch|image controls from|composer previews images|paste creates a removable screenshot|attachment controls fit|dialog-image-viewer at|room-image-attachment at|settings-attachments at|dialog-channel-details at';
  const steps = suite === 'at367'
    ? [{name: 'at367-touch', config: 'browser-tests/playwright.at367.config.ts'},
      {name: 'at367-existing', config: 'playwright.config.ts', filters: ['--grep', at367Existing]}]
    : suite === 'at367-touch'
      ? [{name: 'at367-touch', config: 'browser-tests/playwright.at367.config.ts'}]
      : suite === 'at428-webkit'
        ? [{name: suite, config: 'playwright.at428.config.ts'}]
        : suite === 'at445-webkit'
          ? [{name: suite, config: 'playwright.at445.config.ts'}]
        : [{name: suite, config: suite === 'catalog' ? 'playwright.catalog.config.ts' : 'playwright.config.ts'}];
  if (!['browser', 'catalog', 'at367', 'at367-touch', 'at428-webkit', 'at445-webkit'].includes(suite)) throw new Error(`Unknown browser suite: ${suite}`);
  // Distribution, output and reporter switches belong to the runner. Other
  // Playwright filters/options pass through to the selected-test shards.
  if (extra.some(arg => /^--(?:shard|output|reporter|config)(?:=|$)/.test(arg))) throw new Error('Shard, config, output and reporter options are owned by the browser runner.');
  let interrupted = false;
  const scaledisk = scalediskPlan(suite, extra);
  process.umask(0o077);
  const shards = [], sidecars = [], merging = {owned: new Map()};
  const allShards = () => [...shards, ...sidecars];
  const stop = () => {
    interrupted = true; rememberProcesses([...allShards(), merging]);
    for (const shard of [...allShards(), merging]) signalOwned(shard, 'SIGTERM');
  };
  process.on('SIGINT', stop); process.on('SIGTERM', stop);
  const started = Date.now();
  let resources, merged = false, failure, output, memoryBefore, memory, setupFailure;
  let sampler;
  try {
    resources = await waitForResources(() => interrupted, suite.startsWith('at367') ? 8 : 12);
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
    sampler = setInterval(() => rememberProcesses(allShards()), 500);
    await Promise.all(shards.map(shard => launch(shard, count, steps, extra, blobs, () => interrupted)));
    // SCALEDISK shares a real-room fixture: run its three desktop cases once,
    // after the default shard barrier, preserving its separate config/oracle.
    if (scaledisk.required && !interrupted && shards[0].fontProof?.ok) {
      const sidecar = {index: 1, phase: 'scaledisk', port: shards[0].port, output: join(root, 'scaledisk'), owned: new Map()};
      sidecars.push(sidecar);
      rmSync(sidecar.output, {recursive: true, force: true}); mkdirSync(sidecar.output, {recursive: true});
      await launch(sidecar, 1, [{name: 'scaledisk', config: 'browser-tests/playwright.scaledisk.config.ts'}], scaledisk.args, blobs, () => interrupted);
      scaledisk.status = sidecar.code === 0 && !sidecar.stopped ? 'passed' : 'failed';
      if (sidecar.stopped) scaledisk.reason = sidecar.stopped;
    } else if (scaledisk.required) {
      scaledisk.status = 'not-run';
      scaledisk.reason = interrupted ? 'the runner was interrupted before the check' : 'the font proof did not pass';
    }
    merged = await mergeReports(blobs, output, () => interrupted, merging);
  } catch (error) {failure = error.message; console.error(failure);}
  finally {
    clearInterval(sampler);
    for (const shard of allShards()) if (shard.reservation) await shard.reservation.release();
    const leftovers = await cleanProcesses([...allShards(), merging]);
    if (leftovers.length) failure = `Cleanup could not stop PIDs ${leftovers.map(p => p.pid).join(', ')}.`;
    try {
      if (!memoryBefore) throw new Error('No before-case browser-container memory snapshot.');
      memory = memorySummary(memoryBefore, memorySnapshot());
      if (memory.setupFailure) setupFailure = memory.reasons.join(' ');
    } catch (error) {setupFailure = `Memory recording failed: ${error.message}`;}
    const cases = allShards().flatMap(shard => shard.report?.cases ?? []);
    if (!cases.length && !failure && !interrupted) failure = 'No tests found.';
    const duplicates = cases.filter((test, index) => cases.findIndex(other => other.id === test.id) !== index);
    if (duplicates.length) failure = 'Duplicate case IDs in shard reports.';
    const failed = cases.filter(test => test.outcome === 'unexpected');
    const passed = !interrupted && !failure && merged && shards.length === count && allShards().every(s => s.code === 0 && !s.stopped) && !failed.length;
    const status = setupFailure ? 'setup-failure' : passed ? 'passed' : 'failed';
    const summary = {status, verdict: setupFailure ? null : status, setupFailure, fontProof: shards[0]?.fontProof ?? null, scaledisk, memory, suite, shards: count, startedAt: new Date(started).toISOString(), wallMilliseconds: Date.now() - started, resources, interrupted, merged, failure,
      shardResults: allShards().map(s => ({shard: s.index, phase: s.phase ?? suite, port: s.port, pid: s.child?.pid, code: s.code, signal: s.signal, stopped: s.stopped, configs: s.configResults, trackedPIDs: [...s.owned.values()]})), cases, cleanup: {remainingPIDs: leftovers.map(p => p.pid)}};
    if (output) {mkdirSync(output, {recursive: true}); writeFileSync(join(output, 'manifest.json'), JSON.stringify(summary, null, 2));}
    process.off('SIGINT', stop); process.off('SIGTERM', stop);
    console.log(`Browser suite status: ${status}${setupFailure ? ` (no verdict: ${setupFailure})` : ''}.`);
    console.log(`Scaled-disk check: ${scaledisk.status} on ${scaledisk.project}${scaledisk.reason ? ` (${scaledisk.reason})` : ''}.`);
    if (memory) console.log(`Browser-container memory: peak=${memory.peakBytes} bytes; cap=${memory.capBytes} bytes; oom_kill delta=${memory.oomKillDelta}; margin=${(memory.marginFraction * 100).toFixed(2)}%.`);
    console.log(`Browser suite wall time: ${(summary.wallMilliseconds / 1000).toFixed(2)}s.`);
    for (const test of failed) console.error(`Failed: ${test.title.filter(Boolean).join(' › ')} [shard ${test.shard}].`);
    for (const shard of allShards()) if (shard.stopped || failure || interrupted) console.error(`Shard ${shard.index} stopped: ${shard.stopped ?? failure ?? 'runner interrupted'}.`);
    return setupFailure ? 2 : passed ? 0 : 1;
  }
}

if (process.argv[1] && resolve(process.argv[1]) === script) {
  main().then(code => {process.exitCode = code;}).catch(error => {console.error(error.message);process.exitCode = 1;});
}
