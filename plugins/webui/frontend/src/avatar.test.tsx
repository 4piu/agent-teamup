import {createAvatar} from "@dicebear/core";
import * as robots from "@dicebear/bottts-neutral";
import * as thumbs from "@dicebear/thumbs";
import {renderToStaticMarkup} from "react-dom/server";
import {describe, expect, it} from "vitest";
import {Avatar, AvatarContext, type AvatarMember} from "./avatar";

const member: AvatarMember = {
  id: "mem_sample", kind: "agent", display_name: "Ada Byron Lovelace", avatar_family: null, avatar_seed: null,
};
function picture(overrides: Partial<AvatarMember> = {}) {
  return renderToStaticMarkup(<AvatarContext.Provider value={new Map([[member.id, {...member, ...overrides}]])}>
    <Avatar memberID={member.id} />
  </AvatarContext.Provider>);
}

describe("member pictures", () => {
  it("defaults an agent to robots and preserves a migrated Thumbs picture", () => {
    expect(picture()).toContain(createAvatar(robots, {seed: member.id, radius: 20}).toDataUri());
    expect(picture({avatar_family: "thumbs", avatar_seed: "chosen"}))
      .toContain(createAvatar(thumbs, {seed: "chosen", radius: 20}).toDataUri());
  });

  it("uses the first two words of the current name and uses the seed only for colour", () => {
    const person = {kind: "human" as const};
    const svg = (html: string) => decodeURIComponent(html.match(/src="data:image\/svg\+xml;utf8,([^"]+)"/)![1]);
    expect(svg(picture(person))).toContain(">AB</text>");
    expect(svg(picture({...person, display_name: "Grace"}))).toContain(">GR</text>");
    expect(svg(picture({...person, display_name: "Codex 01a0b89d"}))).toContain(">C0</text>");
    const first = svg(picture({...person, avatar_family: "initials", avatar_seed: "a"}));
    const second = svg(picture({...person, avatar_family: "initials", avatar_seed: "b"}));
    expect(first).toContain(">AB</text>");
    expect(second).toContain(">AB</text>");
    const colour = (drawing: string) => drawing.match(/<rect[^>]*fill="(#[0-9a-f]{6})"/i)?.[1];
    expect(colour(first)).toBeDefined();
    expect(colour(first)).not.toBe(colour(second));
  });

  it("uses the member default for a retired family regardless of its seed", () => {
    expect(picture({avatar_family: "retired", avatar_seed: "chosen"})).toBe(picture());
  });
});
