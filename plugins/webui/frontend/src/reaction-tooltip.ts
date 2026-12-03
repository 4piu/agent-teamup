import type {ReactionSummary} from "./types";
import {t} from "./i18n";

/**
 * Who reacted, for the tooltip on a reaction chip (PAGEPOLISH R-2): the names in the chip's order with `You` first, then the
 * members the page doesn't know and those beyond the listed ones, counted as others. Your own reaction is known from the chip, so
 * `You` leads even when you are beyond the listed members.
 */
export function reactionTooltip(item: ReactionSummary, selfID: string | undefined, nameOf: (memberID: string) => string | undefined): string {
  const names: string[] = [];
  let others = Math.max(0, item.more_members);
  for (const id of item.member_ids) {
    if (id === selfID) continue;
    const name = nameOf(id);
    if (name) names.push(name); else others++;
  }
  if (selfID && item.reacted_by_caller) {
    // The room lists only the first reactors; when you are not among them you are one of the reactors beyond the list.
    if (!item.member_ids.includes(selfID)) others = Math.max(0, others - 1);
    names.unshift(t("reactionTooltip.you"));
  }
  if (others > 0) names.push(t("reactionTooltip.others", {count: others}));
  const who = names.length <= 2 ? names.join(t("reactionTooltip.and")) : t("reactionTooltip.list", {list: names.slice(0, -1).join(", "), last: names[names.length - 1]});
  return t("reactionTooltip.reacted", {who, emoji: item.emoji});
}
