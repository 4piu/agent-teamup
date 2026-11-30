import type {Member} from "./types";

/**
 * What a message row, a read receipt, a mention or an avatar shows of a member: the name, the kind, whether they are still in the room
 * and the picture. A live update (presence, activity, runtime, usage, last seen) changes none of it.
 */
const shown = (member: Member): string => JSON.stringify([member.display_name, member.kind, member.membership, member.dismissed_at ?? null,
  member.avatar_family ?? null, member.avatar_seed ?? null]);

export interface StableMembers {
  /** The map the conversation reads. It keeps its identity while no member's shown fields change. */
  map: ReadonlyMap<string, Member>;
  /** The shown fields of each member in `map`, to compare the next projection against. */
  keys: ReadonlyMap<string, string>;
}

/**
 * The members projection for the conversation (AT-399 rule 3a). A live member or runtime update rebuilds the room's member map on
 * every change; handing that map to the messages would re-render every loaded message for a change none of them shows. This keeps
 * the previous map while every member's shown fields, and the set of members, are unchanged, and returns a new one otherwise.
 */
export function stableMembers(previous: StableMembers | undefined, next: ReadonlyMap<string, Member>): StableMembers {
  const keys = new Map<string, string>();
  for (const [id, member] of next) keys.set(id, shown(member));
  if (previous && previous.keys.size === keys.size) {
    let same = true;
    for (const [id, key] of keys) if (previous.keys.get(id) !== key) { same = false; break; }
    if (same) return previous;
  }
  return {map: next, keys};
}
