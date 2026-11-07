import {renderToStaticMarkup} from "react-dom/server";
import {describe, expect, it} from "vitest";
import {EmojiResults, EmojiSections} from "./emoji-picker";
import {emojiSections} from "./emoji-data";
import {DrawableChecker, drawsAsOne, type Surface} from "./emoji-drawable";
import {buildSections, RecentEmoji, recentLimit, recentName, recentSeed, searchEmoji, sectionInView} from "./emoji-sections";
import {LocalValue} from "./local-value";

const pick = {choose: () => undefined, own: (emoji: string) => emoji === "👍", disabled: false};
const memoryStorage = () => { const data = new Map<string, string>(); return {getItem: (key: string) => data.get(key) ?? null, setItem: (key: string, value: string) => void data.set(key, value)}; };
const recent = (storage: ReturnType<typeof memoryStorage> | undefined = memoryStorage()) => new RecentEmoji(new LocalValue("k", () => storage));

describe("the picker's sections (E-1)", () => {
  const sections = buildSections();
  it("joins faces and people, drops nothing else, in Unicode's order and sentence case", () => {
    expect(sections.map((section) => section.name)).toEqual(["Smileys & people", "Animals & nature", "Food & drink", "Travel & places", "Activities", "Objects", "Symbols", "Flags"]);
    const joined = emojiSections.filter(([group]) => group === "Smileys & Emotion" || group === "People & Body").flatMap(([, items]) => items).filter(([emoji]) => !/[\u{1F3FB}-\u{1F3FF}]/u.test(emoji));
    expect(sections[0].items).toEqual(joined);
  });
  it("lists no skin-tone variant, in sections, search or Recent", () => {
    const tone = /[\u{1F3FB}-\u{1F3FF}]/u;
    expect(sections.flatMap((section) => section.items).some(([emoji]) => tone.test(emoji))).toBe(false);
    expect(sections.flatMap((section) => section.items).some(([emoji]) => emoji === "👍")).toBe(true);
    expect(searchEmoji("thumbs up").map(([emoji]) => emoji)).toEqual(["👍"]);
    const store = recent();
    store.push("👍🏽");
    expect(store.list().map(([emoji]) => emoji)).not.toContain("👍🏽");
  });
  it("has no Common section and no Component group", () => {
    expect(sections.map((section) => section.name)).not.toContain("Common");
    expect(sections.map((section) => section.name)).not.toContain("Component");
  });
  it("lists only what is drawable, drops a section left empty, and limits to the sections checked so far", () => {
    expect(buildSections((emoji) => emoji !== "😀")[0].items.some(([emoji]) => emoji === "😀")).toBe(false);
    expect(buildSections(() => false)).toEqual([]);
    expect(buildSections(() => true, 2).map((section) => section.name)).toEqual(["Smileys & people", "Animals & nature"]);
  });
});

describe("Recent (E-2)", () => {
  it("starts with the seed in a browser with no record", () => {
    expect(recent().list().map(([emoji]) => emoji)).toEqual([...recentSeed]);
  });
  it("puts a pick at the front, once, up to 24", () => {
    const store = recent();
    store.push("🙏"); store.push("👍");
    expect(store.list().map(([emoji]) => emoji).slice(0, 3)).toEqual(["👍", "🙏", "✅"]);
    const many = emojiSections[0][1].slice(0, 40).map(([emoji]) => emoji);
    for (const emoji of many) store.push(emoji);
    expect(store.list()).toHaveLength(24);
    expect(recentLimit).toBe(24);
    expect(store.list()[0][0]).toBe(many.at(-1));
  });
  it("Clear all empties it until the next pick", () => {
    const store = recent();
    store.clear();
    expect(store.list()).toEqual([]);
    store.push("🎉");
    expect(store.list().map(([emoji]) => emoji)).toEqual(["🎉"]);
  });
  it("lives for the page when storage is unavailable", () => {
    const store = recent(undefined);
    store.push("🙏");
    expect(store.list()[0][0]).toBe("🙏");
    const broken = new RecentEmoji(new LocalValue("k", () => ({getItem: () => { throw new Error("blocked"); }, setItem: () => { throw new Error("blocked"); }})));
    broken.push("🙏");
    expect(broken.list()[0][0]).toBe("🙏");
  });
  it("keeps the value for the page when a write to storage fails", () => {
    const store = new RecentEmoji(new LocalValue("k", () => ({getItem: () => null, setItem: () => { throw new Error("quota"); }})));
    store.push("🙏"); store.push("🎉");
    expect(store.list().map(([emoji]) => emoji).slice(0, 2)).toEqual(["🎉", "🙏"]);
  });
  it("keeps only emoji the browser draws", () => {
    expect(recent().list((emoji) => emoji !== "👍").map(([emoji]) => emoji)).not.toContain("👍");
  });
});

describe("search (E-4)", () => {
  it("matches a substring of the name, case-insensitively, in data order", () => {
    expect(searchEmoji("THUMBS UP").map(([emoji]) => emoji)).toContain("👍");
    const flags = searchEmoji("flag"), first = (emoji: string) => emojiSections.findIndex(([, items]) => items.some(([value]) => value === emoji));
    expect(flags.length).toBeGreaterThan(10);
    const groups = flags.map(([emoji]) => first(emoji));
    expect(groups).toEqual([...groups].sort((a, b) => a - b));
  });
  it("is empty for an empty or blank query, and for no match; skips what isn't drawable", () => {
    expect(searchEmoji("")).toEqual([]);
    expect(searchEmoji("   ")).toEqual([]);
    expect(searchEmoji("zzzzqqqq")).toEqual([]);
    expect(searchEmoji("thumbs up", (emoji) => emoji !== "👍").map(([emoji]) => emoji)).not.toContain("👍");
  });
});

describe("the drawable check (E-5)", () => {
  // A stand-in surface: every code point is one em wide and drawn in its own colours, except the ones named blank, or a replacement
  // box (drawn in the fill colour, each with its own digits).
  const boxPixels = new Uint8ClampedArray([255, 0, 255, 255, 255, 0, 255, 120]);
  const surface = (blank: string[], box: string[]): Surface => ({
    width: (text) => Array.from(text).length,
    pixels: (text) => blank.includes(text) ? new Uint8ClampedArray(4) : box.includes(text) ? boxPixels : new Uint8ClampedArray([1, 2, 3, 255]),
  });
  it("drops a blank, a replacement box and a sequence that fell apart", () => {
    const s = surface(["\u{1fae8}"], ["\u{1faf8}"]);
    expect(drawsAsOne("😀", s)).toBe(true);
    expect(drawsAsOne("\u{1fae8}", s)).toBe(false);
    expect(drawsAsOne("\u{1faf8}", s)).toBe(false);
    expect(drawsAsOne("👩‍🚀", s)).toBe(false);
    expect(drawsAsOne("❤️", s)).toBe(true);
  });
  it("a sequence drawn as one picture is kept", () => {
    const joined: Surface = {width: (text) => (text.includes("‍") ? 1 : Array.from(text).length), pixels: () => new Uint8ClampedArray([1, 2, 3, 255])};
    expect(drawsAsOne("👩‍🚀", joined)).toBe(true);
  });
  it("checks section by section in slices and counts the leading sections ready", () => {
    let clock = 0;
    const checker = new DrawableChecker(surface([], []), () => (clock += 1), () => undefined);
    expect(checker.ready).toBe(0);
    expect(checker.step(50)).toBe(true);
    expect(checker.ready).toBeLessThan(8);
    while (checker.step(5000)) { /* run to the end */ }
    expect(checker.ready).toBe(8);
    expect(checker.finished).toBe(true);
    expect(checker.drawable("😀")).toBe(true);
  });
  it("lists everything where there is no surface to check with", () => {
    const checker = new DrawableChecker(undefined);
    expect(checker.finished).toBe(true);
    expect(checker.drawable("😀")).toBe(true);
  });
});

describe("the grid", () => {
  const sections = [{name: recentName, items: recent().list()}, ...buildSections()];
  const markup = renderToStaticMarkup(<EmojiSections sections={sections} ids="x" onClearRecent={() => undefined} {...pick} />);
  it("renders every section as a labelled group with its heading, Recent with Clear all", () => {
    expect(markup.match(/role="group" aria-labelledby="x-\d+"/g)).toHaveLength(sections.length);
    expect(markup).toContain('<h3 id="x-0"><span>Recent</span><button');
    expect(markup).toContain("Clear all");
    expect(markup.match(/Clear all/g)).toHaveLength(1);
    expect(markup).not.toContain("On this message");
  });
  it("marks the viewer's own reaction", () => {
    expect(markup).toContain('aria-label="thumbs up" aria-pressed="true"');
    expect(markup).toContain('aria-label="check mark button" aria-pressed="false"');
  });
  it("shows an untitled grid of matches, or says nothing was found", () => {
    const results = renderToStaticMarkup(<EmojiResults matches={searchEmoji("thumbs up")} {...pick} />);
    expect(results).toContain('aria-label="Search results"');
    expect(results).not.toContain("<h3");
    expect(renderToStaticMarkup(<EmojiResults matches={[]} {...pick} />)).toContain("No emoji found");
  });
  it("disables every emoji while a reaction is pending", () => {
    expect(renderToStaticMarkup(<EmojiResults matches={searchEmoji("thumbs up")} {...pick} disabled />)).toMatch(/<button[^>]* disabled/);
  });
});

describe("the section in view (E-3)", () => {
  const tops = [0, 100, 400, 900];
  it("is the last section whose top is at or above the scroll position", () => {
    expect(sectionInView(tops, 0)).toBe(0);
    expect(sectionInView(tops, 95)).toBe(1);
    expect(sectionInView(tops, 399)).toBe(2);
    expect(sectionInView(tops, 5000)).toBe(3);
  });
  it("is the first section when there are none above", () => {
    expect(sectionInView([], 40)).toBe(0);
    expect(sectionInView([50, 80], 0)).toBe(0);
  });
});
