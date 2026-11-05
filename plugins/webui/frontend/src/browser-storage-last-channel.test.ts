import {describe, expect, it} from "vitest";
import {preferenceKey, readLastChannel, writeLastChannel} from "./browser-storage";
import type {ProjectEntry} from "./browser-entry";

const entry = {projectID: "prj_1", publicPrefix: "/p/"} as ProjectEntry;
const memory = (): Storage => { const m = new Map<string, string>(); return {getItem: k => m.get(k) ?? null, setItem: (k, v) => void m.set(k, v)} as Storage; };

describe("last channel (F-2)", () => {
  it("is kept per member and read back", () => {
    const storage = memory();
    writeLastChannel(entry, "mem_a", "chn_alpha", () => storage);
    expect(readLastChannel(entry, "mem_a", () => storage)).toBe("chn_alpha");
    expect(readLastChannel(entry, "mem_b", () => storage)).toBeUndefined();
  });
  it("ignores a value that is not a string and a storage that throws, without a notice", () => {
    const storage = memory();
    storage.setItem(preferenceKey(entry, "last-channel", "mem_a"), "42");
    expect(readLastChannel(entry, "mem_a", () => storage)).toBeUndefined();
    storage.setItem(preferenceKey(entry, "last-channel", "mem_a"), "{broken");
    expect(readLastChannel(entry, "mem_a", () => storage)).toBeUndefined();
    const broken = (): Storage => { throw new Error("denied"); };
    expect(readLastChannel(entry, "mem_a", broken)).toBeUndefined();
    expect(() => writeLastChannel(entry, "mem_a", "chn_x", broken)).not.toThrow();
  });
});
