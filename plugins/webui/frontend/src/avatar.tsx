import {createAvatar, type Style} from "@dicebear/core";
import * as robots from "@dicebear/bottts-neutral";
import * as faces from "@dicebear/lorelei-neutral";
import * as icons from "@dicebear/icons";
import * as identicon from "@dicebear/identicon";
import * as initials from "@dicebear/initials";
import * as pixel from "@dicebear/pixel-art-neutral";
import * as shapes from "@dicebear/shapes";
import * as thumbs from "@dicebear/thumbs";
import {createContext, useContext} from "react";
import type {Member} from "./types";

function familyStyle(label: string, style: Style<object>) {
  return {label, draw: (seed: string) => createAvatar(style, {seed, radius: 20}).toDataUri()};
}

export const avatarFamilies = {
  robots: familyStyle("Robots", robots),
  thumbs: familyStyle("Thumbs", thumbs),
  pixel: familyStyle("Pixel art", pixel),
  faces: familyStyle("Faces", faces),
  icons: familyStyle("Icons", icons),
  identicon: familyStyle("Identicon", identicon),
  shapes: familyStyle("Shapes", shapes),
  initials: familyStyle("Initials", initials),
};

export type AvatarFamily = keyof typeof avatarFamilies;
export const avatarFamilyIDs = Object.keys(avatarFamilies) as AvatarFamily[];
export type AvatarMember = Pick<Member, "id" | "kind" | "display_name" | "avatar_family" | "avatar_seed">;
export const AvatarContext = createContext<ReadonlyMap<string, AvatarMember>>(new Map());

export function knownAvatarFamily(family: string): family is AvatarFamily {
  return Object.hasOwn(avatarFamilies, family);
}

export function defaultAvatarFamily(member: AvatarMember): AvatarFamily {
  return member.kind === "human" ? "initials" : "robots";
}

export function memberPicture(member: AvatarMember): {family: AvatarFamily; seed: string} {
  const family = member.avatar_family;
  if (!family) return {family: defaultAvatarFamily(member), seed: member.avatar_seed ?? member.id};
  if (!knownAvatarFamily(family)) return {family: defaultAvatarFamily(member), seed: member.id};
  return {family, seed: member.avatar_seed ?? member.id};
}

function initialsSeed(name: string): string {
  const words = name.trim().split(/\s+/u, 2);
  return words.length === 1 ? Array.from(words[0]).slice(0, 2).join("") : words.map(word => Array.from(word)[0]).join(" ");
}

const pictures = new Map<AvatarFamily, Map<string, string>>();

/** Decorative: the accompanying member name is the accessible text. */
export function Avatar({memberID, size = 32}: {memberID: string; size?: number}) {
  const member = useContext(AvatarContext).get(memberID);
  const picture = member ? memberPicture(member) : {family: "robots" as const, seed: memberID};
  return <AvatarImage {...picture} name={member?.display_name ?? ""} size={size} />;
}

export function AvatarImage({family, seed, name, size = 32}: {family: AvatarFamily; seed: string; name: string; size?: number}) {
  let cache = pictures.get(family);
  if (!cache) {
    cache = new Map();
    pictures.set(family, cache);
  }
  const pictureSeed = family === "initials" ? initialsSeed(name) : seed;
  let uri = cache.get(pictureSeed);
  if (!uri) {
    uri = avatarFamilies[family].draw(pictureSeed);
    cache.set(pictureSeed, uri);
  }
  return <img className="member-avatar" src={uri} width={size} height={size} alt="" aria-hidden="true" />;
}

/** A fresh random seed for a picture option. */
export function randomSeed(): string {
  const bytes = crypto.getRandomValues(new Uint8Array(8));
  return Array.from(bytes, (byte) => byte.toString(36).padStart(2, "0")).join("").slice(0, 12);
}
