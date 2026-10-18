import {describe, expect, it} from "vitest";
import {BrowserPreferenceStore, preferenceKey} from "./browser-storage";

class MemoryStorage {
  values = new Map<string,string>();
  getItem(key:string) { return this.values.get(key) ?? null; }
  setItem(key:string,value:string) { this.values.set(key,value); }
}
const entry = {projectID:"prj_one",publicPrefix:"/a:\"\\]%2F/"};

describe("scoped browser storage", () => {
  it("uses collision-free project, prefix, and member keys", () => {
    const keys = [preferenceKey(entry,"theme"), preferenceKey({...entry,projectID:"prj_two"},"theme"), preferenceKey({...entry,publicPrefix:"/a/"},"theme")];
    expect(new Set(keys).size).toBe(3);
    expect(preferenceKey(entry,"last-human-activity","human_a")).not.toBe(preferenceKey(entry,"last-human-activity","human_b"));
  });
  it("keeps invalid and legacy bytes until an explicit replacement", () => {
    const storage = new MemoryStorage(), key = preferenceKey(entry,"theme");
    storage.values.set(key,'"future"'); storage.values.set("teamup.webui.theme",'"dark"');
    const store = new BrowserPreferenceStore(entry,()=>storage as unknown as Storage);
    expect(store.read("theme")).toBe("system"); expect(storage.values.get(key)).toBe('"future"');
    expect(store.notices()[0]).not.toContain("future");
    store.write("theme","dark");
    expect(storage.values.get(key)).toBe('"dark"'); expect(storage.values.get("teamup.webui.theme")).toBe('"dark"'); expect(store.notices()).toEqual([]);
  });
  it("falls back to one tab-local map and reports failed persistence", () => {
    const store = new BrowserPreferenceStore(entry,()=>({getItem(){throw Error("blocked")},setItem(){throw Error("quota")}} as unknown as Storage));
    store.write("send-key","enter"); expect(store.read("send-key")).toBe("enter");
    expect(store.notices()).toEqual(["Send shortcut is not saved in this browser; the change lasts for this tab."]);
  });
  it("accepts events only for the exact scope and reports malformed values", () => {
    const storage = new MemoryStorage(), store = new BrowserPreferenceStore(entry,()=>storage as unknown as Storage);
    store.read("last-human-activity", "human_a");
    expect(store.storageEvent({key:preferenceKey(entry,"last-human-activity","human_b"),newValue:"4"})).toBe(false);
    expect(store.storageEvent({key:preferenceKey(entry,"last-human-activity","human_a"),newValue:"4"})).toBe(true);
    expect(store.storageEvent({key:preferenceKey({...entry,projectID:"other"},"theme"),newValue:'"dark"'})).toBe(false);
    expect(store.storageEvent({key:preferenceKey(entry,"theme"),newValue:'"future"'})).toBe(true); expect(store.notices()).toHaveLength(1);
  });
});
