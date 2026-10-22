import {describe, expect, it} from "vitest";
import {groupModels, providerOf, rowName} from "./model-picker";

const models = [
  {model: "opencode-go/gemini-4-argon"}, {model: "opencode/minimax-m3.1-flash-free"}, {model: "opencode/gemini-4-argon"},
  {model: "opencode-go/minimax-m3.1-flash-free"}, {model: "opencode/Muse-wonder-1.0"}, {model: "plain-model"}, {model: "opencode/flint-40b-free", display_name: "Flint 40B"},
  {model: "opencode/zx-9", display_name: "Quartz"}, {model: "zai/glm-5"}
];
const names = (query: string) => groupModels(models, query).map((group) => [group.provider, group.rows.map((row) => row.name)]);

describe("the model picker's list (OpenCode screen, D4)", () => {
  it("groups by provider A to Z with Other last, and orders names A to Z inside each group", () => {
    expect(names("")).toEqual([
      ["opencode", ["Flint 40B", "gemini-4-argon", "minimax-m3.1-flash-free", "Muse-wonder-1.0", "Quartz"]],
      ["opencode-go", ["gemini-4-argon", "minimax-m3.1-flash-free"]],
      ["zai", ["glm-5"]],
      ["Other", ["plain-model"]]
    ]);
  });

  it("shows a model of the same name under each provider that offers it, as separate rows with their own IDs", () => {
    const rows = groupModels(models, "gemini").flatMap((group) => group.rows.map((row) => row.model));
    expect(rows).toEqual(["opencode/gemini-4-argon", "opencode-go/gemini-4-argon"]);
  });

  it("filters by part of a name, by provider, or by both, ignoring case", () => {
    expect(names("KIMI")).toEqual([]);
    expect(names("MUSE")).toEqual([["opencode", ["Muse-wonder-1.0"]]]);
    expect(names("opencode-go")).toEqual([["opencode-go", ["gemini-4-argon", "minimax-m3.1-flash-free"]]]);
    expect(names("go/min")).toEqual([["opencode-go", ["minimax-m3.1-flash-free"]]]);
    expect(names("opencode flint")).toEqual([["opencode", ["Flint 40B"]]]);
    expect(names("flint 40b")).toEqual([["opencode", ["Flint 40B"]]]);
    // A name that is only a display name, not in the ID, is found by that name (Change model shows it on the row).
    expect(names("quartz")).toEqual([["opencode", ["Quartz"]]]);
  });

  it("takes the provider from before the first slash only", () => {
    expect(providerOf("opencode/a/b")).toBe("opencode");
    expect(rowName({model: "opencode/a/b"})).toBe("a/b");
    expect(providerOf("/leading")).toBe("Other");
    expect(providerOf("none")).toBe("Other");
  });

  it("lists a repeated ID once", () => {
    expect(groupModels([{model: "p/x"}, {model: "p/x"}], "")[0].rows).toHaveLength(1);
  });
});
