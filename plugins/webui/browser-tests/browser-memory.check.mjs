import {test} from 'node:test';
import assert from 'node:assert/strict';
import {mkdtempSync, writeFileSync, rmSync} from 'node:fs';
import {tmpdir} from 'node:os';
import {join} from 'node:path';
import {memorySnapshot, memorySummary} from './browser-memory.mjs';

const before = {capBytes: 10000, peakBytes: 100, oomKill: 3};
test('15% boundary and a peak above the cap with zero OOM kills reject a verdict', () => {
  for (const peakBytes of [8500, 10001]) assert.equal(memorySummary(before, {...before, peakBytes}).setupFailure, true);
  const safe = memorySummary(before, {...before, peakBytes: 8499});
  assert.equal(safe.setupFailure, false);
  assert.equal(safe.marginBytes, 1501);
  assert.equal(safe.oomKillDelta, 0);
});
test('a new OOM kill rejects a verdict even when the peak has enough margin', () => {
  const result = memorySummary(before, {...before, peakBytes: 500, oomKill: 4});
  assert.equal(result.setupFailure, true);
  assert.equal(result.oomKillDelta, 1);
});
test('counter resets and cap changes reject comparison', () => {
  for (const change of [{oomKill: 2}, {peakBytes: 99}, {capBytes: 20000}]) {
    assert.equal(memorySummary(before, {...before, ...change}).setupFailure, true);
  }
});
test('read real-format cgroup metrics; missing, unlimited and malformed values fail visibly', () => {
  const root = mkdtempSync(join(tmpdir(), 'browser-memory-'));
  try {
    const put = (name, value) => writeFileSync(join(root, name), value);
    put('memory.max', '8589934592\n'); put('memory.peak', '123456\n'); put('memory.events', 'low 0\noom 2\noom_kill 1\n');
    assert.deepEqual(Object.fromEntries(Object.entries(memorySnapshot(root)).filter(([key]) => key !== 'at')), {capBytes: 8589934592, peakBytes: 123456, oomKill: 1});
    for (const value of ['max', '0', '-1', 'bad', '9007199254740992']) {
      put('memory.max', value); assert.throws(() => memorySnapshot(root));
    }
    put('memory.max', '8589934592'); put('memory.events', 'oom 0\n'); assert.throws(() => memorySnapshot(root));
    put('memory.events', 'oom_kill 0\n'); rmSync(join(root, 'memory.peak')); assert.throws(() => memorySnapshot(root));
  } finally {rmSync(root, {recursive: true, force: true});}
});
