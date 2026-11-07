import type {ReactionSummary} from "./types";

/**
 * Who reacted, for the tooltip on a reaction chip (PAGEPOLISH R-2): the names in the chip's order with `You` first, then the
 * members the page doesn't know and those beyond the listed ones, counted as others.
 */
export function reactionTooltip(item: ReactionSummary, selfID: string | undefined, nameOf: (memberID: string) => string | undefined): string {
  const names: string[] = [];
  let others = Math.max(0, item.more_members);
  for (const id of item.member_ids) {
    if (id === selfID) continue;
    const name = nameOf(id);
    if (name) names.push(name); else others++;
  }
  if (selfID && item.member_ids.includes(selfID)) names.unshift("You");
  if (others > 0) names.push(`${others} ${others === 1 ? "other" : "others"}`);
  const who = names.length <= 2 ? names.join(" and ") : `${names.slice(0, -1).join(", ")} and ${names[names.length - 1]}`;
  return `${who} reacted with ${item.emoji}`;
}
