import {renderToStaticMarkup} from "react-dom/server";
import {describe, expect, it} from "vitest";
import {EmojiResults, EmojiSections} from "./emoji-picker";
import {emojiSections} from "./emoji-data";
import {commonEmoji, pickerSections, searchEmoji, sectionInView} from "./emoji-sections";

const pick = {choose: () => undefined, own: (emoji: string) => emoji === "👍", disabled: false};

describe("the picker's sections", () => {
  it("puts Common first, then Unicode's groups, with no Recent and no Component", () => {
    expect(pickerSections.map((section) => section.name)).toEqual(["Common", ...emojiSections.map(([group]) => group)]);
    expect(pickerSections.map((section) => section.name)).not.toContain("Recent");
    expect(pickerSections.map((section) => section.name)).not.toContain("Component");
    expect(pickerSections[0].items.map(([emoji]) => emoji)).toEqual([...commonEmoji]);
  });
  it("shows a pinned emoji again in its own category", () => {
    for (const emoji of commonEmoji) expect(pickerSections.slice(1).some((section) => section.items.some(([value]) => value === emoji))).toBe(true);
  });
  it("gives every section a button glyph", () => {
    for (const section of pickerSections) expect(section.glyph.length).toBeGreaterThan(0);
  });
});

describe("search", () => {
  it("matches an emoji or its name, case-insensitively, in category order", () => {
    expect(searchEmoji("THUMBS UP").map(([emoji]) => emoji)).toContain("👍");
    expect(searchEmoji("👍").map(([emoji]) => emoji)).toContain("👍");
    const flags = searchEmoji("flag"), first = (emoji: string) => emojiSections.findIndex(([, items]) => items.some(([value]) => value === emoji));
    expect(flags.length).toBeGreaterThan(10);
    const groups = flags.map(([emoji]) => first(emoji));
    expect(groups).toEqual([...groups].sort((a, b) => a - b));
  });
  it("lists a match once, even when it is pinned in Common", () => {
    expect(searchEmoji("thumbs up").filter(([emoji]) => emoji === "👍")).toHaveLength(1);
  });
  it("is empty for an empty or blank query, and for no match", () => {
    expect(searchEmoji("")).toEqual([]);
    expect(searchEmoji("   ")).toEqual([]);
    expect(searchEmoji("zzzzqqqq")).toEqual([]);
  });
});

describe("the grid", () => {
  const sections = renderToStaticMarkup(<EmojiSections sections={pickerSections} ids="x" {...pick} />);
  it("renders every section as a labelled group with its heading, and every emoji of it", () => {
    expect(sections.match(/role="group" aria-labelledby="x-\d+"/g)).toHaveLength(pickerSections.length);
    for (const [index, section] of pickerSections.entries()) expect(sections).toContain(`<h3 id="x-${index}">${section.name.replace("&", "&amp;")}</h3>`);
    const buttons = sections.match(/<button /g)?.length ?? 0;
    expect(buttons).toBe(pickerSections.reduce((total, section) => total + section.items.length, 0));
    expect(buttons).toBe(3963 + commonEmoji.length);
  });
  it("has no Show more button, and marks the viewer's own reaction", () => {
    expect(sections).not.toContain("Show more emoji");
    expect(sections).toContain('aria-label="thumbs up; remove your reaction" aria-pressed="true"');
    expect(sections).toContain('aria-label="check mark button; add reaction" aria-pressed="false"');
  });
  it("shows a flat result list, or says nothing was found", () => {
    const results = renderToStaticMarkup(<EmojiResults matches={searchEmoji("thumbs up")} {...pick} />);
    expect(results).toContain('aria-label="Search results"');
    expect(results).not.toContain("<h3");
    expect(renderToStaticMarkup(<EmojiResults matches={[]} {...pick} />)).toContain("No emoji found");
  });
  it("disables every emoji while a reaction is pending", () => {
    expect(renderToStaticMarkup(<EmojiResults matches={searchEmoji("thumbs up")} {...pick} disabled />)).toMatch(/<button[^>]* disabled/);
  });
});

describe("the section in view", () => {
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
