import {describe, expect, it} from "vitest";
import {AccentStore, accentNotice, scopedKey} from "./accent";
import type {ProjectEntry} from "./browser-entry";

class MemoryStorage {
  data = new Map<string, string>();
  writes = 0;
  failWrites = false;
  getItem(key: string) { return this.data.get(key) ?? null; }
  setItem(key: string, value: string) { if (this.failWrites) throw new Error("quota"); this.writes++; this.data.set(key, value); }
}
const storageOf = (memory: MemoryStorage) => () => memory as unknown as Storage;
const one: ProjectEntry = {projectID: "prj_one", publicPrefix: "/p/one/"};
const two: ProjectEntry = {projectID: "prj_two", publicPrefix: "/p/two/"};

describe("the scoped accent preference", () => {
  it("keys on project ID, public prefix and name", () => {
    expect(scopedKey(one, "accent")).toBe('teamup.webui.v1:["prj_one","/p/one/","accent"]');
    expect(scopedKey(one, "accent")).not.toBe(scopedKey(two, "accent"));
  });
  it("never lets adversarial prefixes collide", () => {
    const keys = new Set([
      scopedKey({projectID: "a", publicPrefix: "/b/"}, "accent"),
      scopedKey({projectID: "a\",\"/b/", publicPrefix: "/"}, "accent"),
      scopedKey({projectID: "a", publicPrefix: "/b/\",\"accent"}, "accent"),
      scopedKey({projectID: "a", publicPrefix: "/b/"}, "accent\",\"x"),
    ]);
    expect(keys.size).toBe(4);
  });
  it("keeps two projects' choices apart in one browser", () => {
    const memory = new MemoryStorage();
    const first = new AccentStore(storageOf(memory), one), second = new AccentStore(storageOf(memory), two);
    first.set("violet");
    expect(second.snapshot()).toEqual({accent: "teal"});
    second.set("rose");
    expect(new AccentStore(storageOf(memory), one).snapshot()).toEqual({accent: "violet"});
    expect(new AccentStore(storageOf(memory), two).snapshot()).toEqual({accent: "rose"});
    expect(memory.data.has("teamup.webui.accent")).toBe(false);
  });
  it("does not read the old global key", () => {
    const memory = new MemoryStorage();
    memory.data.set("teamup.webui.accent", "violet");
    expect(new AccentStore(storageOf(memory), one).snapshot()).toEqual({accent: "teal"});
  });
  it("keeps invalid bytes, reports them, and replaces them only on an explicit choice", () => {
    const memory = new MemoryStorage();
    const key = scopedKey(one, "accent");
    memory.data.set(key, "pink<script>");
    const store = new AccentStore(storageOf(memory), one);
    expect(store.snapshot()).toEqual({accent: "teal", problem: "invalid"});
    expect(memory.data.get(key)).toBe("pink<script>");
    expect(memory.writes).toBe(0);
    const notice = accentNotice("invalid")!;
    expect(notice).toMatch(/Accent colour/);
    expect(notice).not.toMatch(/pink|script/);
    store.set("blue");
    expect(store.snapshot()).toEqual({accent: "blue"});
    expect(memory.data.get(key)).toBe("blue");
    expect(accentNotice(store.snapshot().problem)).toBeUndefined();
  });
  it("is tab-local with one notice when storage is blocked or full", () => {
    const blocked = new AccentStore(() => { throw new Error("denied"); }, one);
    expect(blocked.snapshot()).toEqual({accent: "teal", problem: "unavailable"});
    blocked.set("amber");
    expect(blocked.snapshot()).toEqual({accent: "amber", problem: "unavailable"});
    const memory = new MemoryStorage();
    memory.failWrites = true;
    const full = new AccentStore(storageOf(memory), one);
    expect(full.snapshot()).toEqual({accent: "teal"});
    full.set("slate");
    expect(full.snapshot()).toEqual({accent: "slate", problem: "unavailable"});
    expect(accentNotice("unavailable")).toMatch(/Accent colour/);
  });
  it("accepts storage events only for its exact scope", () => {
    const memory = new MemoryStorage();
    const store = new AccentStore(storageOf(memory), one);
    let calls = 0;
    store.subscribe(() => { calls++; });
    store.storageChanged(scopedKey(two, "accent"), "rose");
    store.storageChanged("teamup.webui.accent", "rose");
    store.storageChanged(null, null);
    expect(calls).toBe(0);
    store.storageChanged(scopedKey(one, "accent"), "rose");
    expect(store.snapshot()).toEqual({accent: "rose"});
    store.storageChanged(scopedKey(one, "accent"), "nope");
    expect(store.snapshot()).toEqual({accent: "teal", problem: "invalid"});
    store.storageChanged(scopedKey(one, "accent"), null);
    expect(store.snapshot()).toEqual({accent: "teal"});
  });
  it("is tab-local without a project scope", () => {
    const memory = new MemoryStorage();
    const store = new AccentStore(storageOf(memory), undefined);
    store.set("violet");
    expect(store.snapshot()).toEqual({accent: "violet"});
    expect(memory.data.size).toBe(0);
  });
});
