import {emojiSections} from "./emoji-data";
import {baseEmoji, sectionName, sectionNames} from "./emoji-sections";

/** What the check needs from a drawing surface; the page supplies a canvas, tests supply a stand-in. */
export interface Surface {
  width(text: string): number;
  /** The text drawn in `fillColor` as RGBA pixels, or all-zero when nothing is drawn. */
  pixels(text: string): Uint8ClampedArray;
}

/**
 * The colour text is drawn in for the check: a colour emoji brings its own colours, while a replacement box (with its hex digits) or
 * a text glyph is drawn in the fill colour.
 */
export const fillColor = "#ff00ff";
const fill = [255, 0, 255];
const nearFill = (data: Uint8ClampedArray, at: number) => Math.abs(data[at] - fill[0]) < 24 && data[at + 1] < 24 && Math.abs(data[at + 2] - fill[2]) < 24;
/** True when something is drawn and at least one drawn pixel is not the fill colour. */
function drawnInOwnColours(data: Uint8ClampedArray): boolean {
  for (let at = 0; at < data.length; at += 4) if (data[at + 3] > 0 && !nearFill(data, at)) return true;
  return false;
}

const joiners = new Set([0x200d, 0xfe0f, 0x20e3]);
const isTag = (code: number) => code >= 0xe0020 && code <= 0xe007f;
/** Two or more parts wider than this many times the first part have fallen apart into separate pictures. */
const splitRatio = 1.5;

/**
 * Whether `surface` draws `emoji` as one picture: not blank, not a replacement box (drawn in the fill colour, whatever digits it
 * shows), and a joined sequence not split.
 */
export function drawsAsOne(emoji: string, surface: Surface): boolean {
  if (!drawnInOwnColours(surface.pixels(emoji))) return false;
  const parts = Array.from(emoji).filter((part) => { const code = part.codePointAt(0)!; return !joiners.has(code) && !isTag(code); });
  if (parts.length < 2) return true;
  const first = surface.width(parts[0]);
  return !(first > 0 && surface.width(emoji) > first * splitRatio);
}

/** A 2D canvas as a surface, or undefined where the page has none (the check is then skipped and everything is listed). */
export function canvasSurface(): Surface | undefined {
  if (typeof document === "undefined") return undefined;
  const size = 40;
  const canvas = document.createElement("canvas");
  canvas.width = canvas.height = size;
  const context = canvas.getContext("2d", {willReadFrequently: true});
  if (!context) return undefined;
  context.font = "28px sans-serif";
  context.fillStyle = fillColor;
  context.textBaseline = "top";
  return {
    width: (text) => context.measureText(text).width,
    pixels: (text) => { context.clearRect(0, 0, size, size); context.fillText(text, 0, 4); return context.getImageData(0, 0, size, size).data; },
  };
}

/**
 * Checks every emoji once, in section order and in short slices so the page stays responsive. Answers for an emoji are
 * memoised and available at once (the picker's Recent, a search); `readySections` counts the leading sections fully checked.
 */
export class DrawableChecker {
  private readonly known = new Map<string, boolean>();
  private readonly queue: {name: string; emoji: string[]}[];
  private index = 0;
  private started = false;
  private listeners = new Set<() => void>();
  ready = 0;
  version = 0;
  constructor(private readonly surface: Surface | undefined, private readonly now: () => number = () => performance.now(),
    private readonly schedule: (run: () => void) => void = (run) => void setTimeout(run, 0)) {
    this.queue = sectionNames.map((name) => ({name, emoji: emojiSections.filter(([group]) => sectionName(group) === name).flatMap(([, items]) => items.map(([emoji]) => emoji)).filter(baseEmoji)}));
    if (!surface) this.ready = this.queue.length;
  }
  get finished(): boolean { return this.ready >= this.queue.length; }
  drawable = (emoji: string): boolean => {
    if (!this.surface) return true;
    let value = this.known.get(emoji);
    if (value === undefined) { value = drawsAsOne(emoji, this.surface); this.known.set(emoji, value); }
    return value;
  };
  subscribe = (listener: () => void): (() => void) => { this.listeners.add(listener); return () => void this.listeners.delete(listener); };
  /** Checks for up to `budget` ms; true while work remains. */
  step(budget = 8): boolean {
    const end = this.now() + budget;
    while (!this.finished) {
      const section = this.queue[this.ready];
      while (this.index < section.emoji.length) {
        this.drawable(section.emoji[this.index++]);
        if (this.now() >= end) return true;
      }
      this.index = 0; this.ready++; this.version++;
      for (const listener of this.listeners) listener();
    }
    return false;
  }
  start(): void {
    if (this.started || this.finished) return;
    this.started = true;
    const run = () => { if (this.step()) this.schedule(run); };
    this.schedule(run);
  }
}

export const pageDrawable = new DrawableChecker(canvasSurface());
// The check runs once per page load, when the page is idle, so it is done before the picker is first opened.
if (typeof window !== "undefined") {
  const idle = (window as {requestIdleCallback?: (run: () => void, options?: {timeout: number}) => void}).requestIdleCallback;
  if (idle) idle.call(window, () => pageDrawable.start(), {timeout: 2000}); else setTimeout(() => pageDrawable.start(), 500);
}
