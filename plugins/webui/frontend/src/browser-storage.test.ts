import {describe, expect, it} from "vitest";
import {readFileSync} from "node:fs";
import {BrowserPreferenceStore, panelBounds, preferenceKey} from "./browser-storage";

class MemoryStorage {
  values = new Map<string,string>();
  failWrites = false;
  getItem(key:string) { return this.values.get(key) ?? null; }
  setItem(key:string,value:string) { if(this.failWrites)throw new Error("quota");this.values.set(key,value); }
}
const entry = {projectID:"prj_one",publicPrefix:"/a:\"\\]%2F/"};

describe("scoped browser storage", () => {
  it("hides the person's own read receipts by default and keeps a stored choice", () => {
    const fresh = new BrowserPreferenceStore(entry,()=>new MemoryStorage() as unknown as Storage);
    expect(fresh.read("hide-own-receipts")).toBe(true);
    const storage = new MemoryStorage();
    storage.values.set(preferenceKey(entry,"hide-own-receipts"),"false");
    expect(new BrowserPreferenceStore(entry,()=>storage as unknown as Storage).read("hide-own-receipts")).toBe(false);
  });
  it("uses collision-free project, prefix, and member keys", () => {
    const keys = [preferenceKey(entry,"theme"), preferenceKey({...entry,projectID:"prj_two"},"theme"), preferenceKey({...entry,publicPrefix:"/a/"},"theme")];
    expect(new Set(keys).size).toBe(3);
    expect(preferenceKey(entry,"last-human-activity","human_a")).toBe(preferenceKey(entry,"last-human-activity","human_b"));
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
    expect(store.storageEvent({key:preferenceKey(entry,"last-human-activity","human_b"),newValue:"4"})).toBe(true);
    expect(store.storageEvent({key:preferenceKey(entry,"last-human-activity","human_a"),newValue:"4"})).toBe(true);
    expect(store.storageEvent({key:preferenceKey({...entry,projectID:"other"},"theme"),newValue:'"dark"'})).toBe(false);
    expect(store.storageEvent({key:preferenceKey(entry,"theme"),newValue:'"future"'})).toBe(true);
    expect(store.notices()).toEqual(["Theme has an invalid saved value and is using its default."]);
  });
  it("ignores remembered channel changes from another tab without a notice", () => {
    const store = new BrowserPreferenceStore(entry, () => new MemoryStorage() as unknown as Storage);
    const key = preferenceKey(entry, "last-channel", "human_a");
    for (const newValue of ['"chn_alpha"', "42", "{broken", null]) {
      const handled = store.storageEvent({key, newValue});
      expect(store.notices()).toEqual([]);
      expect(handled).toBe(false);
    }
  });
  it("keeps a loaded dark theme after a different preference hits quota",()=>{const storage=new MemoryStorage(),theme=preferenceKey(entry,"theme");storage.values.set(theme,'"dark"');const store=new BrowserPreferenceStore(entry,()=>storage as unknown as Storage);expect(store.read("theme")).toBe("dark");storage.failWrites=true;store.write("send-key","enter");expect(store.read("theme")).toBe("dark");});
  it("caches accepted storage-event values before later persistence failure",()=>{const storage=new MemoryStorage(),store=new BrowserPreferenceStore(entry,()=>storage as unknown as Storage);expect(store.storageEvent({key:preferenceKey(entry,"theme"),newValue:'"dark"'})).toBe(true);storage.failWrites=true;store.write("send-key","enter");expect(store.read("theme")).toBe("dark");});
  it("rejects and safely reports an ordinary preference key with extra components",()=>{const storage=new MemoryStorage(),store=new BrowserPreferenceStore(entry,()=>storage as unknown as Storage),malformed=`teamup.webui.v1:${JSON.stringify([entry.projectID,entry.publicPrefix,"theme",123])}`;expect(store.storageEvent({key:malformed,newValue:'"dark"'})).toBe(false);expect(store.notices()).toEqual(["Theme has an invalid saved value and is using its default."]);expect(storage.values.has(malformed)).toBe(false);});
  it("reports malformed same-application event keys without exposing them",()=>{const store=new BrowserPreferenceStore(entry,()=>new MemoryStorage() as unknown as Storage),raw='teamup.webui.v1:{secret';expect(store.storageEvent({key:raw,newValue:'"dark"'})).toBe(false);expect(store.notices()).toEqual(["A browser preference storage event was malformed and was ignored."]);expect(store.notices()[0]).not.toContain("secret");});
  it("ignores another member's activity event before validating its trailing shape",()=>{const store=new BrowserPreferenceStore(entry,()=>new MemoryStorage() as unknown as Storage);store.read("last-human-activity","human_self");const other=`teamup.webui.v1:${JSON.stringify([entry.projectID,entry.publicPrefix,"last-human-activity","other-member","extra"])}`;expect(store.storageEvent({key:other,newValue:"4"})).toBe(false);expect(store.notices()).toEqual([]);});
  it("replaces an invalid notice with unsaved when explicit replacement hits quota",()=>{const storage=new MemoryStorage(),key=preferenceKey(entry,"theme");storage.values.set(key,'"future"');const store=new BrowserPreferenceStore(entry,()=>storage as unknown as Storage);expect(store.read("theme")).toBe("system");expect(store.notices()[0]).toContain("invalid");storage.failWrites=true;store.write("theme","dark");expect(store.read("theme")).toBe("dark");expect(store.notices()).toEqual(["Theme is not saved in this browser; the change lasts for this tab."]);expect(storage.values.get(key)).toBe('"future"');});
});

describe("panel width bounds", () => {
  const stored = (value: unknown) => {
    const storage = new MemoryStorage(); storage.values.set(preferenceKey(entry, "width.roster"), JSON.stringify(value));
    return new BrowserPreferenceStore(entry, () => storage as unknown as Storage);
  };
  it("reads a stored roster width into its bounds, as a drag does", () => {
    expect(stored(220).read("width.roster")).toBe(288);
    expect(stored(600).read("width.roster")).toBe(560);
    expect(stored(400).read("width.roster")).toBe(400);
    expect(stored(220).notices()).toEqual([]);
  });
  it("keeps the roster minimum equal to --roster-min in styles.css", () => {
    const css = readFileSync(new URL("./styles.css", import.meta.url), "utf8");
    expect(Number(/--roster-min:\s*([\d.]+)rem/.exec(css)![1]) * 16).toBe(panelBounds.roster[0]);
  });
});
