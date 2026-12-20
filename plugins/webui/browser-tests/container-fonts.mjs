import {createHash} from 'node:crypto';
import {copyFileSync, mkdirSync, readFileSync, writeFileSync} from 'node:fs';
import {dirname, join, resolve} from 'node:path';
import {fileURLToPath} from 'node:url';

// The Inter faces and Arabic fallback are installed into the
// container's $XDG_DATA_HOME/fonts, each checked against its recorded SHA-256 before and after the copy.
export const faces = ['Inter-Regular.ttf', 'Inter-Medium.ttf', 'Inter-SemiBold.ttf', 'Inter-Bold.ttf'];
export const defaultSource = join(dirname(fileURLToPath(import.meta.url)), 'fonts/inter');
export const arabicFaces = ['NotoSansArabic-Regular.ttf'];
export const defaultArabicSource = join(dirname(fileURLToPath(import.meta.url)), 'fonts/noto-sans-arabic');
const sum = path => createHash('sha256').update(readFileSync(path)).digest('hex');

export function recordedSums(source) {
  const sums = new Map();
  for (const line of readFileSync(join(source, 'SOURCE'), 'utf8').split('\n')) {
    const match = /^([0-9a-f]{64})\s+(\S+\.ttf)$/.exec(line.trim());
    if (match) sums.set(match[2], match[1]);
  }
  return sums;
}

function installVerifiedFaces(destination, source, names, verified) {
  const recorded = recordedSums(source);
  for (const name of names) {
    const expected = recorded.get(name);
    if (!expected) throw new Error(`Font ${name} has no SHA-256 in ${join(source, 'SOURCE')}.`);
    const actual = sum(join(source, name));
    if (actual !== expected) throw new Error(`Font ${name} does not match its recorded SHA-256 (expected ${expected}, found ${actual}).`);
    copyFileSync(join(source, name), join(destination, name));
    const copied = sum(join(destination, name));
    if (copied !== expected) throw new Error(`Font ${name} changed while copying into the run (expected ${expected}, found ${copied}).`);
    verified[name] = expected;
  }
}

/** Copies the faces into `<destination>` and returns the verified sums; throws naming the first file that does not match. */
export function installFonts(destination, source = defaultSource, arabicSource = defaultArabicSource) {
  mkdirSync(destination, {recursive: true, mode: 0o700});
  const verified = {};
  installVerifiedFaces(destination, source, faces, verified);
  installVerifiedFaces(destination, arabicSource, arabicFaces, verified);
  return verified;
}

/** Maps the system stack and the default sans face to the pinned container fonts within a shard's config home. */
export function installSystemFontAlias(configHome) {
  const directory = join(configHome, 'fontconfig/conf.d');
  mkdirSync(directory, {recursive: true, mode: 0o700});
  writeFileSync(join(directory, '99-teamup-system-font.conf'), `<?xml version="1.0"?>
<!DOCTYPE fontconfig SYSTEM "urn:fontconfig:fonts.dtd">
<fontconfig>
  <match target="pattern">
    <test name="family"><string>system-ui</string></test>
    <edit name="family" mode="prepend_first" binding="strong"><string>Inter</string></edit>
    <edit name="family" mode="append" binding="strong"><string>Noto Sans Arabic</string></edit>
  </match>
  <match target="pattern">
    <test name="family"><string>ui-sans-serif</string></test>
    <edit name="family" mode="prepend_first" binding="strong"><string>Inter</string></edit>
    <edit name="family" mode="append" binding="strong"><string>Noto Sans Arabic</string></edit>
  </match>
  <!-- The default sans face (what system-ui and an unnamed sans-serif ask for)
       is Inter, then Liberation Sans: both have a real bold. Without this the
       container's default is WenQuanYi Zen Hei, which has no bold. CJK text
       still falls back to it, as no other installed face has those glyphs. -->
  <alias binding="strong">
    <family>sans-serif</family>
    <prefer><family>Inter</family><family>Liberation Sans</family></prefer>
  </alias>
  <alias binding="strong">
    <family>sans</family>
    <prefer><family>Inter</family><family>Liberation Sans</family></prefer>
  </alias>
  <match target="pattern">
    <test name="lang" compare="contains"><string>ar</string></test>
    <edit name="family" mode="prepend_first" binding="strong"><string>Noto Sans Arabic</string></edit>
  </match>
</fontconfig>
`);
}
