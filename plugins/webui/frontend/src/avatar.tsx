import {createAvatar} from "@dicebear/core";
import * as thumbs from "@dicebear/thumbs";

const cache = new Map<string, string>();

/**
 * A member's avatar (owner, 2026-10-13): DiceBear "thumbs" (artwork CC0,
 * code MIT, bundled, no network), drawn from the member's ID so it stays the
 * same everywhere and for every viewer. Decorative: the name beside it is
 * the accessible text.
 */
export function Avatar({memberID, size = 32}: {memberID: string; size?: number}) {
  let uri = cache.get(memberID);
  if (!uri) {
    uri = createAvatar(thumbs, {seed: memberID, radius: 20}).toDataUri();
    cache.set(memberID, uri);
  }
  return <img className="member-avatar" src={uri} width={size} height={size} alt="" aria-hidden="true" />;
}
