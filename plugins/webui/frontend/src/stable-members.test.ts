import {describe, expect, it} from "vitest";
import {stableMembers} from "./stable-members";
import type {Member} from "./types";

const member = (id: string, extra: Partial<Member> = {}) => ({id, display_name: `Name ${id}`, kind: "agent", membership: "active", presence: "online", last_online_at: "2026-01-01T00:00:00Z",
  avatar_seed: null, ...extra} as unknown as Member);
const room = (...members: Member[]) => new Map(members.map((item) => [item.id, item]));

describe("the conversation's members projection", () => {
  it("keeps its identity through live updates that change nothing a message shows", () => {
    const first = stableMembers(undefined, room(member("a"), member("b")));
    const live = stableMembers(first, room(member("a", {presence: "offline", last_online_at: "2026-01-02T00:00:00Z", activity: {status: "busy"}} as Partial<Member>), member("b")));
    expect(live).toBe(first);
    expect(live.map).toBe(first.map);
  });
  it("is a new projection when a name, kind, membership, dismissal or picture changes", () => {
    const first = stableMembers(undefined, room(member("a"), member("b")));
    for (const change of [{display_name: "Renamed"}, {kind: "human"}, {membership: "dismissed"}, {dismissed_at: "2026-01-03T00:00:00Z"}, {avatar_family: "robots"}, {avatar_seed: "seed"}] as Partial<Member>[]) {
      const next = stableMembers(first, room(member("a", change), member("b")));
      expect(next, JSON.stringify(change)).not.toBe(first);
      expect(next.map.get("a")).toMatchObject(change);
    }
  });
  it("is a new projection when a member joins or leaves, even if the others are unchanged", () => {
    const first = stableMembers(undefined, room(member("a"), member("b")));
    expect(stableMembers(first, room(member("a"), member("b"), member("c")))).not.toBe(first);
    expect(stableMembers(first, room(member("a")))).not.toBe(first);
    expect(stableMembers(first, room(member("a"), member("c")))).not.toBe(first);
  });
});
