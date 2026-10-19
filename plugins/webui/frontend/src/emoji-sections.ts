import {emojiSections} from "./emoji-data";

/** The six emoji pinned first (owner's order), also shown again in their own categories. */
export const commonEmoji = ["👍", "✅", "👀", "❤️", "😂", "🎉"] as const;
export const commonName = "Common";

export interface PickerSection { name: string; /** The glyph on its category button. */ glyph: string; items: readonly (readonly [string, string])[] }

const glyphs: Record<string, string> = {
  [commonName]: "⭐", "Smileys & Emotion": "😀", "People & Body": "🧑", "Animals & Nature": "🐻", "Food & Drink": "🍔", "Travel & Places": "🚗",
  Activities: "⚽", Objects: "💡", Symbols: "🔣", Flags: "🏁"
};

const byEmoji = new Map(emojiSections.flatMap(([, items]) => items.map((item) => [item[0], item] as const)));

/** Common first, then Unicode's groups in file order. There is no Recent section. */
export const pickerSections: readonly PickerSection[] = [
  {name: commonName, glyph: glyphs[commonName], items: commonEmoji.map((emoji) => byEmoji.get(emoji)).filter((item): item is readonly [string, string] => Boolean(item))},
  ...emojiSections.map(([name, items]) => ({name, glyph: glyphs[name] ?? items[0][0], items}))
];

/** Search by emoji or name, as a flat list in category order (Common's repeats are not listed twice). */
export function searchEmoji(query: string): readonly (readonly [string, string])[] {
  const q = query.trim().toLocaleLowerCase();
  if (!q) return [];
  return emojiSections.flatMap(([, items]) => items.filter(([emoji, name]) => emoji.includes(q) || name.toLocaleLowerCase().includes(q)));
}

/** The section in view: the last whose top is at or above the scroll position (plus a little slack), else the first. */
export function sectionInView(tops: readonly number[], scrollTop: number, slack = 8): number {
  let current = 0;
  for (let index = 0; index < tops.length; index++) if (tops[index] <= scrollTop + slack) current = index;
  return current;
}
