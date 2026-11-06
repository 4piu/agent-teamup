import {readFileSync} from 'node:fs';
import {join} from 'node:path';

// The browser workers and runner share one capped cgroup v2 container.
// Use a fresh container for each full run: memory.peak is lifetime cumulative.
// Missing metrics or an uncapped container cannot produce a suite verdict.
export function memorySnapshot(root = '/sys/fs/cgroup') {
  const integer = name => {
    const raw = readFileSync(join(root, name), 'utf8').trim();
    const value = Number(raw);
    if (!/^\d+$/.test(raw) || !Number.isSafeInteger(value) || value < 0) throw new Error(`Invalid cgroup ${name}: ${raw}`);
    return value;
  };
  const capBytes = integer('memory.max');
  if (!capBytes) throw new Error('A positive browser-container memory cap is required.');
  const events = readFileSync(join(root, 'memory.events'), 'utf8');
  const match = /^oom_kill (\d+)$/m.exec(events);
  const oomKill = match && Number(match[1]);
  if (!match || !Number.isSafeInteger(oomKill)) throw new Error('Cgroup oom_kill is unavailable.');
  return {at: new Date().toISOString(), capBytes, peakBytes: integer('memory.peak'), oomKill};
}

export function memorySummary(before, after) {
  const oomKillDelta = after.oomKill - before.oomKill;
  const marginBytes = after.capBytes - after.peakBytes;
  const marginFraction = marginBytes / after.capBytes;
  const reasons = [];
  if (before.capBytes !== after.capBytes) reasons.push('Browser-container memory cap changed during the run.');
  if (after.peakBytes < before.peakBytes || oomKillDelta < 0) reasons.push('Cgroup memory counters reset during the run.');
  if (oomKillDelta > 0) reasons.push(`Browser-container oom_kill increased by ${oomKillDelta}.`);
  // Within 15% includes the boundary. Integer arithmetic avoids rounding it.
  if (after.peakBytes * 100 >= after.capBytes * 85) reasons.push('Browser-container peak is within 15% of its cap.');
  return {...after, before, oomKillDelta, marginBytes, marginFraction, setupFailure: reasons.length > 0, reasons};
}
