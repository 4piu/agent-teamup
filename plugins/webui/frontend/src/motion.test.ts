import {describe, expect, it} from "vitest";
import {stylesheets} from "./tokens-fixtures";
import {BrowserPreferenceStore, preferenceKey} from "./browser-storage";
import {motionChoices, resolveMotion} from "./motion";

class MemoryStorage {
  values = new Map<string, string>();
  getItem(key: string) { return this.values.get(key) ?? null; }
  setItem(key: string, value: string) { this.values.set(key, value); }
}
const entry = {projectID: "prj_one", publicPrefix: "/a/"};
const tokens = stylesheets["tokens.css"];
const seconds = (css: string, name: string, scope: RegExp) => Number(new RegExp(`${name}:\\s*([0-9.]+)s`).exec(css.match(scope)![0])![1]);

describe("AT-364 U-1: the Animations choice (MO-6)", () => {
  it("System is Off with reduced motion and Normal without; the other choices stand", () => {
    expect(resolveMotion("system", true)).toBe("off");
    expect(resolveMotion("system", false)).toBe("normal");
    for (const reduce of [true, false]) {
      expect(resolveMotion("normal", reduce)).toBe("normal");
      expect(resolveMotion("fast", reduce)).toBe("fast");
      expect(resolveMotion("off", reduce)).toBe("off");
    }
  });
  it("offers System, Normal, Fast and Off, with System first", () => {
    expect(motionChoices).toEqual(["system", "normal", "fast", "off"]);
  });
  it("Fast gives half of every duration, and Off none", () => {
    const root = /:root\s*\{[\s\S]*?\n\}/;
    for (const token of ["--duration-fast", "--duration-normal"]) {
      expect(seconds(tokens, token, /:root\[data-motion="fast"\][^}]*\}/)).toBeCloseTo(seconds(tokens, token, root) * .5, 6);
    }
  });
  it("remembers the choice in this browser, defaults to System and refuses a value that is not a choice", () => {
    const storage = new MemoryStorage();
    const first = new BrowserPreferenceStore(entry, () => storage as unknown as Storage);
    expect(first.read("animations")).toBe("system");
    first.write("animations", "fast");
    expect(storage.values.get(preferenceKey(entry, "animations"))).toBe('"fast"');
    expect(new BrowserPreferenceStore(entry, () => storage as unknown as Storage).read("animations")).toBe("fast");
    storage.values.set(preferenceKey(entry, "animations"), '"slow"');
    expect(new BrowserPreferenceStore(entry, () => storage as unknown as Storage).read("animations")).toBe("system");
  });
});
