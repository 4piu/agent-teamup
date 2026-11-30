/** MB-5a: how a search result row shows its excerpt. Offsets are code points, as the room's excerpt ranges are. */
export const EXCERPT_LEAD = 40;
/** At phone width (640 px or less) a row has fewer characters per line, so the lead is shorter. */
export const EXCERPT_LEAD_PHONE = 16;
/** The lead a row uses: shorter at phone width, where a line holds fewer characters. */
export const excerptLead = (phone: boolean) => phone ? EXCERPT_LEAD_PHONE : EXCERPT_LEAD;
export type Span = [number, number];
const isSpace = (point: string | undefined) => point !== undefined && /\s/u.test(point);

/**
 * Where the shown text starts: at most `lead` characters before (EXCERPT_LEAD, or EXCERPT_LEAD_PHONE on a phone) the first match, at a word start. A start that would fall inside
 * an atom (a mention's span, which is shown whole) moves back to that atom's start. With no word start in the window it starts at the
 * earliest allowed position, so the match always keeps its leading context.
 */
export function excerptStart(points: string[], firstMatch: number | undefined, atoms: Span[] = [], lead = EXCERPT_LEAD): number {
  if (firstMatch === undefined) return 0;
  const earliest = Math.max(0, firstMatch - lead);
  if (earliest === 0) return 0;
  let start = earliest;
  for (let at = earliest; at <= firstMatch; at++) {
    if (!isSpace(points[at]) && isSpace(points[at - 1])) { start = at; break; }
  }
  const atom = atoms.find(([from, to]) => from < start && start < to);
  return atom ? atom[0] : start;
}

/** Line breaks show as spaces, one for one, so every range keeps its place. */
const breaks = new Set(["\n", "\r", String.fromCharCode(8232), String.fromCharCode(8233)]);
export const flattenLines = (points: string[]): string[] => points.map((point) => breaks.has(point) ? " " : point);

export interface ShownExcerpt { text: string; ranges: Span[]; cut_before: boolean; start: number }

/** The text a row shows, its matched ranges moved to the new start, and whether `…` leads it. */
export function shownExcerpt(excerpt: {text: string; ranges: Span[]; cut_before?: boolean}, atoms: Span[] = [], lead = EXCERPT_LEAD): ShownExcerpt {
  const points = Array.from(excerpt.text);
  const start = excerptStart(points, excerpt.ranges[0]?.[0], atoms, lead);
  return {
    text: flattenLines(points.slice(start)).join(""),
    ranges: excerpt.ranges.map(([from, to]): Span => [from - start, to - start]).filter(([from]) => from >= 0),
    cut_before: Boolean(excerpt.cut_before) || start > 0,
    start,
  };
}
