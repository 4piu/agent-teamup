import {describe, expect, it} from "vitest";
import {EXCERPT_LEAD, EXCERPT_LEAD_PHONE, excerptLead, excerptStart, flattenLines, shownExcerpt} from "./search-excerpt";

const words = "alpha beta gamma delta epsilon zeta eta theta iota kappa lambda mu nu xi omicron pi rho sigma tau upsilon";
const at = (text: string, word: string): [number, number] => { const from = Array.from(text.slice(0, text.indexOf(word))).length; return [from, from + Array.from(word).length]; };

describe("search excerpt window (MB-5a)", () => {
  it("keeps a text whose first match is near the start whole", () => {
    const shown = shownExcerpt({text: words, ranges: [at(words, "gamma")], cut_before: false});
    expect(shown.text).toBe(words);
    expect(shown.cut_before).toBe(false);
    expect(shown.ranges).toEqual([at(words, "gamma")]);
  });
  it("starts at most 40 characters before the first match, at a word start, with a leading ellipsis", () => {
    const range = at(words, "sigma");
    const shown = shownExcerpt({text: words, ranges: [range], cut_before: false});
    const lead = range[0] - shown.start;
    expect(lead).toBeLessThanOrEqual(EXCERPT_LEAD);
    expect(shown.start).toBeGreaterThan(0);
    expect(words[shown.start - 1]).toBe(" ");
    expect(words[shown.start]).not.toBe(" ");
    expect(shown.cut_before).toBe(true);
    expect(shown.text.slice(shown.ranges[0][0], shown.ranges[0][1])).toBe("sigma");
  });
  it("starts at most 16 characters before the match at phone width", () => {
    const range = at(words, "sigma");
    const shown = shownExcerpt({text: words, ranges: [range]}, [], EXCERPT_LEAD_PHONE);
    expect(range[0] - shown.start).toBeLessThanOrEqual(EXCERPT_LEAD_PHONE);
    expect(words[shown.start - 1]).toBe(" ");
    expect(shown.text.slice(shown.ranges[0][0], shown.ranges[0][1])).toBe("sigma");
  });
  it("keeps a core-supplied leading cut", () => {
    expect(shownExcerpt({text: "abc def", ranges: [[4, 7]], cut_before: true}).cut_before).toBe(true);
  });
  it("starts at the earliest allowed position when the lead has no word start", () => {
    const text = "x".repeat(100) + "match";
    expect(excerptStart(Array.from(text), 100)).toBe(100 - EXCERPT_LEAD);
  });
  it("counts code points, not UTF-16 units", () => {
    const text = "😀".repeat(60) + " hit";
    const range = at(text, "hit");
    const shown = shownExcerpt({text, ranges: [range], cut_before: false});
    expect(range[0] - shown.start).toBeLessThanOrEqual(EXCERPT_LEAD);
    expect(Array.from(shown.text).slice(shown.ranges[0][0], shown.ranges[0][1]).join("")).toBe("hit");
  });
  it("shows line breaks as spaces without moving any range, and marks every match inside the window", () => {
    const text = "first line\nsecond match line\r\nthird match";
    const ranges: Array<[number, number]> = [[18, 23], [36, 41]];
    const shown = shownExcerpt({text, ranges, cut_before: false});
    expect(shown.text).not.toMatch(/[\r\n]/);
    expect(shown.text.length).toBe(text.length);
    expect(shown.ranges).toEqual(ranges);
    expect(flattenLines(Array.from("a\nb")).join("")).toBe("a b");
  });
  it("moves a start that falls inside a mention back to the mention's start", () => {
    // "@Ann Lee Park" spans 38 to 51; the first word start at or after 40 is "Lee" at 43, inside it.
    const text = "x".repeat(38) + "@Ann Lee Park" + " " + "y".repeat(28) + "match";
    const first = text.indexOf("match");
    expect(first).toBe(80);
    expect(excerptStart(Array.from(text), first)).toBe(43);
    expect(excerptStart(Array.from(text), first, [[38, 51]])).toBe(38);
    expect(shownExcerpt({text, ranges: [[first, first + 5]]}, [[38, 51]]).start).toBe(38);
  });
  it("takes the first word start inside the window, which gives the most leading context", () => {
    // "sigma" is at 88, so the window opens at 48 and the first word start is "kappa" at 51.
    expect(excerptStart(Array.from(words), 88)).toBe(51);
  });
  it("a file name is not a window: only a windowed excerpt is trimmed (see Excerpt)", () => {
    const name = "quarterly-planning-notes-for-the-whole-team-2026-final.pdf";
    expect(excerptLead(false)).toBe(EXCERPT_LEAD);
    expect(excerptLead(true)).toBe(EXCERPT_LEAD_PHONE);
    expect(shownExcerpt({text: name, ranges: [[49, 54]]}).start).toBeGreaterThan(0); // the window would cut it, so Excerpt must not apply it to a name
  });
  it("has no window without a match", () => {
    expect(shownExcerpt({text: "no ranges here", ranges: []}).start).toBe(0);
  });
});
