import {describe, expect, it} from "vitest";
import {reactionTooltip} from "./reaction-tooltip";
import type {ReactionSummary} from "./types";

const names: Record<string, string> = {mem_a: "Alice", mem_b: "Bob", mem_c: "Carol", mem_me: "Me", mem_gone: "Gary (removed)"};
const nameOf = (id: string) => names[id];
const chip = (member_ids: string[], more_members = 0): ReactionSummary => ({emoji: "👍", count: member_ids.length + more_members, reacted_by_caller: member_ids.includes("mem_me"), member_ids, more_members});

describe("who reacted (R-2)", () => {
  it("names one, two and three members", () => {
    expect(reactionTooltip(chip(["mem_a"]), "mem_me", nameOf)).toBe("Alice reacted with 👍");
    expect(reactionTooltip(chip(["mem_a", "mem_b"]), "mem_me", nameOf)).toBe("Alice and Bob reacted with 👍");
    expect(reactionTooltip(chip(["mem_a", "mem_b", "mem_c"]), "mem_me", nameOf)).toBe("Alice, Bob and Carol reacted with 👍");
  });
  it("puts You first", () => {
    expect(reactionTooltip(chip(["mem_a", "mem_me"]), "mem_me", nameOf)).toBe("You and Alice reacted with 👍");
    expect(reactionTooltip(chip(["mem_a", "mem_b", "mem_me"]), "mem_me", nameOf)).toBe("You, Alice and Bob reacted with 👍");
  });
  it("leads with You when you reacted but are beyond the listed members", () => {
    const item = {...chip(["mem_a", "mem_b", "mem_c"], 3), reacted_by_caller: true};
    expect(reactionTooltip(item, "mem_me", nameOf)).toBe("You, Alice, Bob, Carol and 2 others reacted with 👍");
    expect(reactionTooltip({...item, more_members: 1}, "mem_me", nameOf)).toBe("You, Alice, Bob and Carol reacted with 👍");
  });
  it("counts the rest as others", () => {
    expect(reactionTooltip(chip(["mem_a", "mem_b", "mem_c"], 3), "mem_me", nameOf)).toBe("Alice, Bob, Carol and 3 others reacted with 👍");
    expect(reactionTooltip(chip(["mem_a", "mem_b", "mem_c"], 1), "mem_me", nameOf)).toBe("Alice, Bob, Carol and 1 other reacted with 👍");
  });
  it("counts an unknown ID toward the others and names a removed member the page knows", () => {
    expect(reactionTooltip(chip(["mem_a", "mem_x"]), "mem_me", nameOf)).toBe("Alice and 1 other reacted with 👍");
    expect(reactionTooltip(chip(["mem_gone", "mem_a"]), "mem_me", nameOf)).toBe("Gary (removed) and Alice reacted with 👍");
    expect(reactionTooltip(chip(["mem_x", "mem_y"]), "mem_me", nameOf)).toBe("2 others reacted with 👍");
  });
});
