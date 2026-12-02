import {createAvatar, escape, type Style} from "@dicebear/core";
import * as robots from "@dicebear/bottts-neutral";
import * as faces from "@dicebear/lorelei-neutral";
import * as icons from "@dicebear/icons";
import * as identicon from "@dicebear/identicon";
import * as initials from "@dicebear/initials";
import * as pixel from "@dicebear/pixel-art-neutral";
import * as shapes from "@dicebear/shapes";
import * as thumbs from "@dicebear/thumbs";
import {memo, createContext, useContext} from "react";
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
  initials: {label: "Initials", draw: drawInitials},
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

function initialsText(name: string): string {
  const words = name.trim().split(/ +/u, 2);
  const text = words.length === 1 ? Array.from(words[0]).slice(0, 2).join("") : words.map(word => Array.from(word)[0]).join("");
  return text.toUpperCase();
}

const initialsColors = ["1565c0", "6a1b9a", "00796b", "283593", "c62828", "ad1457", "6d4c41", "37474f", "33691e", "4527a0", "b84300", "006978"];

function drawInitials(seed: string, text = ""): string {
  let index = 0;
  for (const character of seed) index = (index * 31 + character.codePointAt(0)!) % initialsColors.length;
  return createAvatar({
    ...initials,
    create(props) {
      const picture = initials.create(props);
      // The DiceBear formatter discards digit words. Its SVG supplies the style;
      // the room's display name supplies the exact text under rule 1.
      return {...picture, body: picture.body.replace(/(<text\b[^>]*>)[^<]*(<\/text>)/u,
        (_, opening, closing) => opening + escape.xml(text) + closing)};
    },
  }, {seed, radius: 20, backgroundColor: [initialsColors[index]]}).toDataUri();
}

/** Try every initials colour before the remaining random seeds. */
export function randomPictureSeeds(): string[] {
  const base = randomSeed();
  return [...Array.from({length: initialsColors.length}, (_, index) => base + String.fromCharCode(97 + index)),
    ...Array.from({length: 12}, randomSeed)];
}

const pictures = new Map<AvatarFamily, Map<string, string>>();

/** Decorative: the accompanying member name is the accessible text. */
export const Avatar = memo(function Avatar({memberID, size = 32}: {memberID: string; size?: number}) {
  const member = useContext(AvatarContext).get(memberID);
  const picture = member ? memberPicture(member) : {family: "robots" as const, seed: memberID};
  return <AvatarImage {...picture} name={member?.display_name ?? ""} size={size} />;
});

export function avatarURI(family: AvatarFamily, seed: string, name: string): string {
  let cache = pictures.get(family);
  if (!cache) {
    cache = new Map();
    pictures.set(family, cache);
  }
  const initials = family === "initials" ? initialsText(name) : "";
  const key = JSON.stringify([seed, initials]);
  let uri = cache.get(key);
  if (!uri) {
    uri = family === "initials" ? drawInitials(seed, initials) : avatarFamilies[family].draw(seed);
    cache.set(key, uri);
  }
  return uri;
}

export function AvatarImage({family, seed, name, size = 32}: {family: AvatarFamily; seed: string; name: string; size?: number}) {
  return <img className="member-avatar" src={avatarURI(family, seed, name)} width={size} height={size} alt="" aria-hidden="true" />;
}

/** A fresh random seed for a picture option. */
export function randomSeed(): string {
  const bytes = crypto.getRandomValues(new Uint8Array(8));
  return Array.from(bytes, (byte) => byte.toString(36).padStart(2, "0")).join("").slice(0, 12);
}
