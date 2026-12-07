#!/usr/bin/env node
import {execFileSync, spawn} from 'node:child_process';
import {randomUUID} from 'node:crypto';
import {existsSync, mkdirSync, mkdtempSync, readFileSync, readdirSync, realpathSync, rmSync, statfsSync, writeFileSync} from 'node:fs';
import {loadavg} from 'node:os';
import {dirname, join, resolve} from 'node:path';
import {fileURLToPath} from 'node:url';
import {defaultSource as fontSource, installFonts} from './container-fonts.mjs';

const plugin = resolve(dirname(fileURLToPath(import.meta.url)), '..');
const repo = resolve(plugin, '../..');
const output = join(plugin, 'test-results');
const delay = ms => new Promise(done => setTimeout(done, ms));
const settingError = 'TEAMUP_BROWSER_SHARDS must be a whole number from 1 to 16.';
const raw = process.env.TEAMUP_BROWSER_SHARDS ?? '2';
if (!/^\d+$/.test(raw) || Number(raw) < 1 || Number(raw) > 16) {console.error(settingError); process.exit(2);}
const [suite = 'browser', ...extra] = process.argv.slice(2);
if (!['browser', 'catalog', 'readme', 'viewer-touch', 'viewer-touch-touch', 'history-focus-webkit', 'phone-zoom-density-webkit'].includes(suite)) throw new Error(`Unknown browser suite: ${suite}`);
if (extra.some(arg => /^--(?:shard|output|reporter|config)(?:=|$)/.test(arg))) throw new Error('Shard, config, output and reporter options are owned by the browser runner.');
process.umask(0o077);
mkdirSync(output, {recursive: true});
const samples = [];
function resources() {
  const disk = statfsSync(output);
  const match = /^MemAvailable:\s+(\d+)\s+kB$/m.exec(readFileSync('/proc/meminfo', 'utf8'));
  if (!match) throw new Error('MemAvailable is unavailable.');
  const value = {at: new Date().toISOString(), disk: disk.bavail * disk.bsize, load: loadavg()[0], memory: Number(match[1]) * 1024};
  samples.push(value);
  return value;
}
const loadLimit = suite.startsWith('viewer-touch') || suite === 'phone-zoom-density-webkit' ? 8 : 12;
const enough = (value, limit = loadLimit) => value.disk >= 5_000_000_000 && value.load < limit && value.memory >= 4_000_000_000;
let stopped = false, child, scratch, container, floorFailure, timer, stoppingHosts;
const owned = new Map();
function processRecord(pid) {
  try {
    const raw = readFileSync(`/proc/${pid}/stat`, 'utf8');
    const fields = raw.slice(raw.lastIndexOf(')') + 2).split(' ');
    return {pid: Number(pid), ppid: Number(fields[1]), group: Number(fields[2]), start: fields[19], state: fields[0]};
  } catch {return undefined;}
}
const sameIdentity = record => processRecord(record.pid)?.start === record.start;
const alive = record => {const now = processRecord(record.pid); return now?.start === record.start && now.state !== 'Z';};
function rememberOwned() {
  const records = readdirSync('/proc').filter(name => /^\d+$/.test(name)).map(processRecord).filter(Boolean);
  // An identified group member anchors the detached group even if another
  // descendant has been reparented. A recycled PID never anchors ownership.
  const anchors = [...owned.values()].filter(sameIdentity);
  const parents = new Set(anchors.map(record => record.pid));
  const groups = new Set(anchors.map(record => record.group));
  let changed;
  do {
    changed = false;
    for (const record of records) if ((parents.has(record.ppid) || groups.has(record.group)) && owned.get(record.pid)?.start !== record.start) {
      owned.set(record.pid, record); parents.add(record.pid); changed = true;
    }
  } while (changed);
}
function signalOwned(signal) {
  for (const record of [...owned.values()].reverse()) if (alive(record)) {
    try {process.kill(record.pid, signal);} catch (error) {if (error.code !== 'ESRCH') throw error;}
  }
}
async function joinOwned() {
  rememberOwned(); signalOwned('SIGTERM');
  for (let tick = 0; tick < 20 && [...owned.values()].some(alive); tick++) {await delay(100); rememberOwned(); signalOwned('SIGTERM');}
  signalOwned('SIGKILL');
  for (let tick = 0; tick < 20 && [...owned.values()].some(alive); tick++) {await delay(100); rememberOwned(); signalOwned('SIGKILL');}
  return [...owned.values()].filter(alive).map(record => record.pid);
}
const ownershipTimer = setInterval(rememberOwned, 100);
const stop = () => {
  stopped = true;
  // Snapshot before terminating Python, while ancestry is still observable.
  rememberOwned(); signalOwned('SIGTERM');
  stoppingHosts ??= joinOwned();
  if (container) {try {execFileSync('docker', ['stop', '--time', '10', container], {stdio: 'ignore', timeout: 15000});} catch {}}
};
process.on('SIGINT', stop); process.on('SIGTERM', stop);
const run = (command, args, options = {}) => new Promise((done, reject) => {
  if (stopped) return reject(new Error('Runner interrupted.'));
  child = spawn(command, args, {cwd: plugin, stdio: 'inherit', ...options, detached: true});
  const record = child.pid && processRecord(child.pid);
  if (record) owned.set(record.pid, record);
  rememberOwned();
  child.once('error', reject);
  child.once('close', (code, signal) => done({code, signal}));
});
let code = 1, failure, command, imageID, head, fonts;
try {
  const previous = new Map();
  for (;;) {
    const value = resources();
    console.log(`Resources: disk=${value.disk} bytes free; load=${value.load}; memory=${value.memory} bytes available.`);
    if (enough(value)) break;
    const waits = [['disk', value.disk, value.disk >= 5_000_000_000], ['load', value.load, value.load < loadLimit], ['memory', value.memory, value.memory >= 4_000_000_000]];
    for (const [name, amount, okay] of waits) if (!okay && previous.get(name) !== amount) {console.log(`Waiting for ${name}: ${amount}.`); previous.set(name, amount);}
    for (let tick = 0; tick < 30 && !stopped; tick++) await delay(1000);
    if (stopped) throw new Error('Interrupted before starting.');
  }
  rmSync(join(output, 'merged'), {recursive: true, force: true});
  const version = JSON.parse(readFileSync(join(plugin, 'node_modules/@playwright/test/package.json'), 'utf8')).version;
  if (!/^\d+\.\d+\.\d+$/.test(version)) throw new Error(`Unpinned Playwright version: ${version}`);
  imageID = execFileSync('docker', ['image', 'inspect', '--format', '{{.Id}}', `mcr.microsoft.com/playwright:v${version}-noble`], {encoding: 'utf8'}).trim();
  head = execFileSync('git', ['rev-parse', 'HEAD'], {cwd: repo, encoding: 'utf8'}).trim();
  scratch = mkdtempSync('/var/tmp/teamup-browser-');
  for (const folder of ['inputs', 'inputs/session-manager', 'home', 'tmp', 'config', 'cache', 'data', 'state', 'runtime', 'rooms']) mkdirSync(join(scratch, folder), {recursive: true, mode: 0o700});
  // TEAMUP_FONT_SOURCE is for the planted-checksum case on a scratch copy only.
  fonts = installFonts(join(scratch, 'data/fonts'), process.env.TEAMUP_FONT_SOURCE ?? fontSource);
  timer = setInterval(() => {
    // viewer-touch's <8 load rule is a start gate. Once admitted, retain the
    // shared runner's ordinary <12 protection while this owned run is active.
    try {const value = resources(); if (!enough(value, 12)) {floorFailure = value; stop();}}
    catch (error) {failure = `Resource recording failed: ${error.message}`; stop();}
  }, 5000);
  if (!['catalog', 'readme'].includes(suite)) {
    const result = await run('python3', [join(plugin, 'browser-tests/prepare-browser-inputs.py'), repo, scratch]);
    if (result.code !== 0) throw new Error(`Fixture build failed: ${result.code ?? result.signal}.`);
  }
  const env = {HOME: '/s/home', TMPDIR: '/s/tmp', XDG_CONFIG_HOME: '/s/config', XDG_CACHE_HOME: '/s/cache', XDG_DATA_HOME: '/s/data', XDG_STATE_HOME: '/s/state', XDG_RUNTIME_DIR: '/s/runtime', PLAYWRIGHT_BROWSERS_PATH: '/ms-playwright', TEAMUP_BROWSER_SHARDS: raw,
    TEAMUP_REAL_BROWSER_MANAGER_BIN: '/inputs/teamup', TEAMUP_REAL_BROWSER_CORE_BIN: '/inputs/teamup-core', TEAMUP_REAL_BROWSER_WEBUI_BIN: '/inputs/teamup-webui', TEAMUP_BROWSER_HOST_BIN: '/inputs/teamup-fu-fixture-service', TEAMUP_REAL_BROWSER_SESSION_MANAGER_BUNDLE: '/inputs/session-manager', TEAMUP_REAL_BROWSER_PRODUCT_PLUGIN_ROOT: '/w/plugins/webui', TEAMUP_REAL_BROWSER_PRODUCT_HEAD: head, TEAMUP_REAL_BROWSER_SCRATCH_ROOT: '/s/rooms',
    WORKERVIEW_HOST_BIN: '/inputs/session-manager/teamup-session-manager', WORKERVIEW_FAKE_CLAUDE: '/inputs/fake-claude', PLAINWORDS_CLOCK_BIN: '/inputs/clock-webui', PLAINWORDS_MISSING_BIN: '/inputs/missing-webui', PLAINWORDS_HOST_DRIVER: '/inputs/plainwords-host-test'};
  if (process.env.TEAMUP_MOCK_PORT !== undefined) env.TEAMUP_MOCK_PORT = process.env.TEAMUP_MOCK_PORT;
  if (process.env.TEAMUP_MOCK_HOST !== undefined) env.TEAMUP_MOCK_HOST = process.env.TEAMUP_MOCK_HOST;
  const readmeImages = join(repo, 'docs/images');
  if (suite === 'readme') {mkdirSync(readmeImages, {recursive: true}); env.TEAMUP_README_IMAGES = '/screenshots';}
  container = `teamup-browser-${randomUUID()}`;
  command = ['run', '--rm', '--init', '--name', container, '--network', 'host', '--cpus', '4', '--memory', process.env.TEAMUP_BROWSER_MEMORY ?? '10g', '--shm-size', '1g', '--user', `${process.getuid()}:${process.getgid()}`,
    '-v', `${repo}:/w:ro`, '-v', `${realpathSync(join(plugin, 'node_modules'))}:/w/plugins/webui/node_modules:ro`, '-v', `${output}:/w/plugins/webui/test-results`, '-v', `${scratch}/inputs:/inputs:ro`, '-v', `${scratch}:/s`,
    ...(suite === 'readme' ? ['-v', `${readmeImages}:/screenshots`] : []), '-w', '/w/plugins/webui',
    ...Object.entries(env).flatMap(([name, value]) => ['-e', `${name}=${value}`]), imageID, 'node', 'browser-tests/run-browser-shards.mjs', suite, ...extra];
  const result = await run('docker', command);
  code = result.code ?? 1;
  const report = join(output, 'merged/manifest.json');
  if (!existsSync(report) || !JSON.parse(readFileSync(report, 'utf8')).memory) failure = 'Browser-container memory summary is missing; no verdict.';
} catch (error) {failure ??= error.message; console.error(failure);}
finally {
  clearInterval(timer);
  const remainingPIDs = await (stoppingHosts ?? joinOwned());
  clearInterval(ownershipTimer);
  if (remainingPIDs.length) failure = `Cleanup could not stop PIDs ${remainingPIDs.join(', ')}.`;
  let remainingContainer = false;
  if (container) {
    try {execFileSync('docker', ['rm', '-f', container], {stdio: 'ignore', timeout: 15000});} catch {}
    try {remainingContainer = !!execFileSync('docker', ['ps', '-aq', '--filter', `name=^/${container}$`], {encoding: 'utf8'}).trim();} catch {remainingContainer = true;}
  }
  if (remainingContainer) failure = `Cleanup could not remove ${container}.`;
  if (scratch && !remainingContainer && !remainingPIDs.length) rmSync(scratch, {recursive: true, force: true});
  if (floorFailure || failure) {
    code = 2;
    const manifest = join(output, 'merged/manifest.json');
    const summary = existsSync(manifest) ? JSON.parse(readFileSync(manifest, 'utf8')) : {};
    Object.assign(summary, {status: 'setup-failure', verdict: null, setupFailure: failure ?? 'Host resource floor failed.', hostFloorFailure: floorFailure});
    mkdirSync(dirname(manifest), {recursive: true}); writeFileSync(manifest, JSON.stringify(summary, null, 2));
    console.error(`Browser suite setup-failure: ${summary.setupFailure}; no verdict.`);
  }
  writeFileSync(join(output, 'container-run.json'), JSON.stringify({head, suite, imageID, fonts, command, code, failure, floorFailure, stopped, resources: samples, cleanup: {remainingContainer, remainingPIDs, scratchRetained: remainingContainer || remainingPIDs.length ? scratch : null}}, null, 2));
  process.off('SIGINT', stop); process.off('SIGTERM', stop);
}
process.exitCode = code;
