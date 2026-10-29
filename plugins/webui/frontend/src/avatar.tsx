import {createAvatar} from "@dicebear/core";
import * as thumbs from "@dicebear/thumbs";
import {createContext, useContext} from "react";

/** R-10: a render projection of canonical room member documents. */
export type AvatarChoices = Record<string, string | null>;

const cache = new Map<string, string>();
function avatarURI(seed: string): string {
  let uri = cache.get(seed);
  if (!uri) {
    uri = createAvatar(thumbs, {seed, radius: 20}).toDataUri();
    cache.set(seed, uri);
  }
  return uri;
}

export const AvatarContext = createContext<AvatarChoices>({});

/** The seed a member's picture is drawn from: the chosen one, else the member ID. */
export function useAvatarSeed(memberID: string): string { return useAvatarChoice(memberID) ?? memberID; }
/** The seed chosen for a member, or null for its default picture. */
export function useAvatarChoice(memberID: string): string | null { return useContext(AvatarContext)[memberID] ?? null; }

/**
 * A member's avatar (owner, 2026-10-13): DiceBear "thumbs" (artwork CC0,
 * code MIT, bundled, no network). It is drawn from the picture chosen in
 * Edit details, or from the member's ID, so every viewer of this project sees
 * the same one. Decorative: the name beside it is the accessible text.
 */
export function Avatar({memberID, size = 32}: {memberID: string; size?: number}) {
  return <AvatarImage seed={useAvatarSeed(memberID)} size={size} />;
}

export function AvatarImage({seed, size = 32}: {seed: string; size?: number}) {
  return <img className="member-avatar" src={avatarURI(seed)} width={size} height={size} alt="" aria-hidden="true" />;
}

/** A fresh random seed for a picture option. */
export function randomSeed(): string {
  const bytes = crypto.getRandomValues(new Uint8Array(8));
  return Array.from(bytes, (byte) => byte.toString(36).padStart(2, "0")).join("").slice(0, 12);
}
