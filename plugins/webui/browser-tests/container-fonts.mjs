import {createHash} from 'node:crypto';
import {copyFileSync, mkdirSync, readFileSync} from 'node:fs';
import {dirname, join, resolve} from 'node:path';
import {fileURLToPath} from 'node:url';

// FONTFACE FF-1/FF-2: the four Inter faces the page's own font stack names, installed into the container's
// $XDG_DATA_HOME/fonts, each checked against the SHA-256 recorded in fonts/inter/SOURCE before and after the copy.
export const faces = ['Inter-Regular.ttf', 'Inter-Medium.ttf', 'Inter-SemiBold.ttf', 'Inter-Bold.ttf'];
export const defaultSource = join(dirname(fileURLToPath(import.meta.url)), 'fonts/inter');
const sum = path => createHash('sha256').update(readFileSync(path)).digest('hex');

export function recordedSums(source) {
  const sums = new Map();
  for (const line of readFileSync(join(source, 'SOURCE'), 'utf8').split('\n')) {
    const match = /^([0-9a-f]{64})\s+(\S+\.ttf)$/.exec(line.trim());
    if (match) sums.set(match[2], match[1]);
  }
  return sums;
}

/** Copies the faces into `<destination>` and returns the verified sums; throws naming the first file that does not match. */
export function installFonts(destination, source = defaultSource) {
  const recorded = recordedSums(source);
  mkdirSync(destination, {recursive: true, mode: 0o700});
  const verified = {};
  for (const name of faces) {
    const expected = recorded.get(name);
    if (!expected) throw new Error(`Font ${name} has no SHA-256 in ${join(source, 'SOURCE')}.`);
    const actual = sum(join(source, name));
    if (actual !== expected) throw new Error(`Font ${name} does not match its recorded SHA-256 (expected ${expected}, found ${actual}).`);
    copyFileSync(join(source, name), join(destination, name));
    const copied = sum(join(destination, name));
    if (copied !== expected) throw new Error(`Font ${name} changed while copying into the run (expected ${expected}, found ${copied}).`);
    verified[name] = expected;
  }
  return verified;
}
