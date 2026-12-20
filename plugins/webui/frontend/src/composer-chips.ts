// The pure rules of mention chips in the message box: how a draft's text and spans become pieces to show, how the pieces become the
// draft again, which typed name becomes a chip, and where the mention list opens. Nothing here touches the editor or the page.
import {fold, pointLength, type DraftMention} from "./mentions";

export type MentionKind = DraftMention["kind"];
export const signOf = (kind: MentionKind): "@" | "#" => kind === "member" ? "@" : "#";

/** A line of the message box: plain text and chips, in order. */
export type Piece = {type: "text"; text: string} | {type: "chip"; kind: MentionKind; id: string; label: string};
export type Line = Piece[];

/**
 * The draft's text and spans as lines of pieces. A span whose characters start with its sign and lie inside the text becomes a chip over
 * exactly those characters; any other span is dropped and its characters stay plain text. Of overlapping spans the first by `start` wins.
 */
export function draftToLines(text: string, mentions: readonly DraftMention[]): Line[] {
  const points = Array.from(text), chips: DraftMention[] = [];
  let end = 0;
  for (const span of [...mentions].sort((a, b) => a.start - b.start)) {
    if (!Number.isInteger(span.start) || !Number.isInteger(span.length) || span.start < end || span.length < 1 || span.start + span.length > points.length) continue;
    if (points[span.start] !== signOf(span.kind)) continue;
    chips.push(span);
    end = span.start + span.length;
  }
  const lines: Line[] = [[]];
  let plain = "", at = 0;
  const flush = () => { if (plain) { lines[lines.length - 1].push({type: "text", text: plain}); plain = ""; } };
  for (const chip of chips) {
    for (; at < chip.start; at++) {
      if (points[at] === "\n") { flush(); lines.push([]); } else plain += points[at];
    }
    flush();
    lines[lines.length - 1].push({type: "chip", kind: chip.kind, id: chip.id, label: points.slice(chip.start, chip.start + chip.length).join("")});
    at = chip.start + chip.length;
  }
  for (; at < points.length; at++) {
    if (points[at] === "\n") { flush(); lines.push([]); } else plain += points[at];
  }
  flush();
  return lines;
}

/** The lines as the draft keeps them: the text with lines joined by a line break and chips as their labels, and one span per chip. */
export function linesToDraft(lines: readonly Line[]): {text: string; mentions: DraftMention[]} {
  let text = "", at = 0;
  const mentions: DraftMention[] = [];
  lines.forEach((line, index) => {
    if (index > 0) { text += "\n"; at += 1; }
    for (const piece of line) {
      const length = pointLength(piece.type === "chip" ? piece.label : piece.text);
      if (piece.type === "chip") { mentions.push({start: at, length, kind: piece.kind, id: piece.id}); text += piece.label; } else text += piece.text;
      at += length;
    }
  });
  return {text, mentions};
}

/** The characters that, typed, may turn the name before them into a chip */
export const nameEnders = " \n,.;:!?)]}";
/** Longest name read back, in bytes: display names and channel names are at most this long. */
export const nameReadBackBytes = 128;
const utf8Length = (char: string): number => { const code = char.codePointAt(0)!; return code < 0x80 ? 1 : code < 0x800 ? 2 : code < 0x10000 ? 3 : 4; };

export interface NameCandidate {id: string; name: string}
export interface NameTable {
  /** The only candidate whose name is `name` once case and accents are ignored, and that no other candidate's name begins with `name` and a space. */
  resolve(kind: MentionKind, name: string): NameCandidate | undefined;
}

/**
 * The names of the members and channels the list offers, keyed for one lookup per typed ender. Built when the lists change, not per key.
 * A name two candidates share is ambiguous, and so is one that begins another candidate's name followed by a space (the longer name may
 * still be coming).
 */
export function buildNameTable(candidates: Record<MentionKind, readonly NameCandidate[]>): NameTable {
  const exact = {member: new Map<string, NameCandidate[]>(), channel: new Map<string, NameCandidate[]>()};
  const longer = {member: new Map<string, Set<string>>(), channel: new Map<string, Set<string>>()};
  for (const kind of ["member", "channel"] as const) {
    for (const item of candidates[kind]) {
      const folded = fold(item.name);
      exact[kind].set(folded, [...(exact[kind].get(folded) ?? []), item]);
      for (let at = folded.indexOf(" "); at > 0; at = folded.indexOf(" ", at + 1)) {
        const prefix = folded.slice(0, at);
        longer[kind].set(prefix, (longer[kind].get(prefix) ?? new Set()).add(item.id));
      }
    }
  }
  return {
    resolve(kind, name) {
      const folded = fold(name), matches = exact[kind].get(folded);
      if (!matches || matches.length !== 1) return undefined;
      for (const id of longer[kind].get(folded) ?? []) if (id !== matches[0].id) return undefined;
      return matches[0];
    },
  };
}

/**
 * The name typed in front of an ender, read back from the end of `before` (the text of one plain run, up to the ender) over at most
 * `nameReadBackBytes` bytes to the nearest `@` or `#` that starts the run (`runStartsText`) or follows a space, a line break or `(`, `[`, `{`.
 * Returns the sign's offset in `before` and the name after it, or nothing.
 */
export function readBackName(before: string, runStartsText: boolean): {kind: MentionKind; signAt: number; name: string} | undefined {
  let bytes = 0, at = before.length;
  while (at > 0) {
    const low = before.charCodeAt(at - 1), high = at > 1 ? before.charCodeAt(at - 2) : 0;
    const step = low >= 0xDC00 && low <= 0xDFFF && high >= 0xD800 && high <= 0xDBFF ? 2 : 1;
    const char = before.slice(at - step, at);
    if (char === "@" || char === "#") {
      const signAt = at - step;
      // A sign inside a word is part of the name; the nearest sign that stands alone starts it.
      if (signAt === 0 ? runStartsText : " \n([{".includes(before[signAt - 1])) {
        const name = before.slice(at);
        return name === "" ? undefined : {kind: char === "@" ? "member" : "channel", signAt, name};
      }
    }
    bytes += utf8Length(char);
    if (bytes > nameReadBackBytes) return undefined;
    at -= step;
  }
  return undefined;
}

/**
 * The sign and query being typed at the end of `before`, the text of one plain run up to the caret, for the mention list. A sign at
 * the start of the run counts only when the run starts the text or a line (`runStartsText`); a run after a chip never starts one.
 */
export function triggerBefore(before: string, runStartsText: boolean): {signAt: number; kind: MentionKind; query: string} | undefined {
  const match = /(^|[\s([{])([@#])([^\s@#()[\]{}]*)$/u.exec(before);
  if (!match) return undefined;
  const signAt = before.length - match[2].length - match[3].length;
  if (signAt === 0 && !runStartsText) return undefined;
  return {signAt, kind: match[2] === "@" ? "member" : "channel", query: match[3]};
}

/**
 * The draft after dragging the characters [from, to) to `at` (offsets in code points), or copying them when `copy`. A range that cuts a
 * chip covers all of it, and a target inside a chip is moved to the chip's nearer edge, so chips stay whole and every span still points
 * at its label. Dropping a range onto itself changes nothing. `caret` is the offset after the dropped text.
 */
export function moveRange(draft: {text: string; mentions: readonly DraftMention[]}, from: number, to: number, at: number, copy: boolean): {text: string; mentions: DraftMention[]; caret: number} {
  const points = Array.from(draft.text), spans = [...draft.mentions].sort((a, b) => a.start - b.start);
  const clamp = (offset: number) => Math.max(0, Math.min(points.length, offset));
  let start = clamp(Math.min(from, to)), end = clamp(Math.max(from, to)), target = clamp(at);
  for (const span of spans) {
    const stop = span.start + span.length;
    if (span.start < start && start < stop) start = span.start;
    if (span.start < end && end < stop) end = stop;
    if (span.start < target && target < stop) target = target - span.start < stop - target ? span.start : stop;
  }
  const length = end - start;
  if (length === 0 || (!copy && target >= start && target <= end)) return {text: draft.text, mentions: [...spans], caret: target};
  const moved = spans.filter(span => span.start >= start && span.start + span.length <= end);
  const kept = copy ? spans : spans.filter(span => !moved.includes(span));
  const shift = (offset: number) => !copy && offset >= end ? offset - length : offset;
  const rest = copy ? points : [...points.slice(0, start), ...points.slice(end)];
  const place = shift(target);
  const text = [...rest.slice(0, place), ...points.slice(start, end), ...rest.slice(place)].join("");
  const mentions = [
    ...kept.map(span => ({...span, start: shift(span.start) >= place ? shift(span.start) + length : shift(span.start)})),
    ...moved.map(span => ({...span, start: place + span.start - start})),
  ].sort((a, b) => a.start - b.start);
  return {text, mentions, caret: place + length};
}
