import {emojiSections} from "./emoji-data";
import {LocalValue} from "./local-value";

export type EmojiItem = readonly [emoji: string, name: string];
export interface PickerSection { name: string; items: readonly EmojiItem[] }

export const recentName = "Recent";
export const recentLimit = 24;
/** What a browser with no record starts with. */
export const recentSeed: readonly string[] = ["👍", "✅", "👀", "❤️", "😂", "🎉"];

const merged = "Smileys & people";
/** A skin-tone modifier (U+1F3FB..U+1F3FF) makes a variant; the picker lists base emoji only. */
const toneVariant = /[\u{1F3FB}-\u{1F3FF}]/u;
export const baseEmoji = (emoji: string) => !toneVariant.test(emoji);
const byEmoji = new Map(emojiSections.flatMap(([, items]) => items.map((item) => [item[0], item] as const)));

/** Unicode's group name in sentence case; the two face-and-people groups share one name. */
export function sectionName(group: string): string {
  if (group === "Smileys & Emotion" || group === "People & Body") return merged;
  return group.replace(/^(\S+ & )(\S+)$/, (_, head: string, tail: string) => head + tail.toLowerCase());
}

/**
 * Unicode's groups in file order, the first two joined as one, keeping only what `drawable` accepts; a section left empty is
 * dropped. `count` limits it to the first sections (those already checked).
 */
export function buildSections(drawable: (emoji: string) => boolean = () => true, count = Infinity): readonly PickerSection[] {
  const sections: {name: string; items: EmojiItem[]}[] = [];
  for (const [group, items] of emojiSections) {
    const name = sectionName(group);
    if (sectionNames.indexOf(name) >= count) continue;
    let section = sections.find((candidate) => candidate.name === name);
    if (!section) { section = {name, items: []}; sections.push(section); }
    section.items.push(...items.filter(([emoji]) => baseEmoji(emoji) && drawable(emoji)));
  }
  return sections.filter((section) => section.items.length > 0).sort((a, b) => sectionNames.indexOf(a.name) - sectionNames.indexOf(b.name));
}

/** The sections in the order they are checked and shown (Unicode's order). */
export const sectionNames: readonly string[] = ["Smileys & people", "Animals & nature", "Food & drink", "Travel & places", "Activities", "Objects", "Symbols", "Flags"];

/** Substring of the name, case-insensitively, in data order. */
export function searchEmoji(query: string, drawable: (emoji: string) => boolean = () => true): readonly EmojiItem[] {
  const q = query.trim().toLocaleLowerCase();
  if (!q) return [];
  return emojiSections.flatMap(([, items]) => items.filter(([emoji, name]) => name.toLocaleLowerCase().includes(q) && baseEmoji(emoji) && drawable(emoji)));
}

/** The section in view: the last whose top is at or above the scroll position (plus a little slack), else the first. */
export function sectionInView(tops: readonly number[], scrollTop: number, slack = 8): number {
  let current = 0;
  for (let index = 0; index < tops.length; index++) if (tops[index] <= scrollTop + slack) current = index;
  return current;
}

/**
 * The emoji last chosen in the picker, newest first, up to 24, kept in this browser. No record starts with the seed;
 * an emptied record stays empty until the next pick.
 */
export class RecentEmoji {
  constructor(private readonly value: LocalValue = new LocalValue("teamup.webui.emoji-recent")) {}
  private read(): string[] {
    const raw = this.value.get();
    if (raw === null) return [...recentSeed];
    try {
      const parsed: unknown = JSON.parse(raw);
      if (Array.isArray(parsed)) return parsed.filter((entry): entry is string => typeof entry === "string").slice(0, recentLimit);
    } catch { /* an unreadable record counts as none */ }
    return [...recentSeed];
  }
  list(drawable: (emoji: string) => boolean = () => true): readonly EmojiItem[] {
    return this.read().filter((emoji) => baseEmoji(emoji) && drawable(emoji)).map((emoji) => byEmoji.get(emoji)).filter((item): item is EmojiItem => Boolean(item));
  }
  push(emoji: string): void { this.value.set(JSON.stringify([emoji, ...this.read().filter((entry) => entry !== emoji)].slice(0, recentLimit))); }
  clear(): void { this.value.set("[]"); }
}
