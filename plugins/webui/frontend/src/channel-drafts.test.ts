import {describe, expect, it} from "vitest";
import {BrowserPreferenceStore} from "./browser-storage";
import {ChannelDraftStore, emptyChannelDraft} from "./composition";

const entry = {projectID: "project", publicPrefix: "/room/"};
const key = (channel: string, member = "me") =>
  `teamup.webui.v1:${JSON.stringify(["project", "/room/", "draft", member, channel])}`;

function setup() {
  const values = new Map<string, string>();
  let refused = false;
  const storage = {
    get length() { return values.size; },
    key(index: number) { return [...values.keys()][index] ?? null; },
    getItem(name: string) { return values.get(name) ?? null; },
    setItem(name: string, value: string) {
      if (refused) throw new Error("storage refused");
      values.set(name, value);
    },
    removeItem(name: string) {
      if (refused) throw new Error("storage refused");
      values.delete(name);
    },
  };
  const tab = () => new ChannelDraftStore(entry, "me", () => storage);
  return {values, tab, refuse: () => { refused = true; }};
}

const defaults = () => emptyChannelDraft({ids: ["peer"], aggregate: true}, "normal");

describe("AT-412 channel drafts", () => {
  it("keeps addressing, reply, mentions and actual files with their channel, storing only names", () => {
    const {values, tab} = setup();
    const first = tab();
    first.open("a", defaults());
    const file = new File(["contents"], "plan.txt");
    const fields = {text: "@Peer hi", mentions: [{kind: "member" as const, id: "peer", start: 0, length: 5}],
      recipients: ["peer"], everyone: false, priority: "low" as const, reply_to: "msg_1"};
    first.edit("a", {...fields, files: [file]}, defaults());
    first.open("b", defaults());
    first.edit("b", {text: "other channel"}, defaults());
    first.open("a", defaults());
    expect(first.get("a")).toMatchObject({...fields, files: [file]});
    expect(JSON.parse(values.get(key("a"))!)).toEqual({v: 1, ...fields, files: ["plan.txt"], sending: false});
    expect(first.get("b")?.text).toBe("other channel");
    const reopened = tab();
    reopened.open("a", defaults());
    expect(reopened.get("a")).toMatchObject({...fields, files: [], lostFiles: ["plan.txt"]});
  });

  it("removes the key when the draft is emptied or its unchanged send is admitted", () => {
    const {values, tab} = setup();
    const drafts = tab();
    const fresh = defaults();
    drafts.open("a", fresh);
    drafts.edit("a", {text: "first"}, fresh);
    drafts.edit("a", {text: ""}, fresh);
    expect(values.has(key("a"))).toBe(false);
    drafts.edit("a", {text: "send this"}, fresh);
    const submitted = drafts.beginSend("a", fresh);
    expect(JSON.parse(values.get(key("a"))!).sending).toBe(true);
    drafts.open("b", fresh);
    drafts.edit("b", {text: "separate"}, fresh);
    drafts.finishSend("a", submitted, true, fresh);
    expect(values.has(key("a"))).toBe(false);
    expect(drafts.get("a")).toEqual(fresh);
    expect(drafts.get("b")?.text).toBe("separate");
  });

  it("holds a restored sending draft, but keeps later edits or refusals with sending cleared", () => {
    const {values, tab} = setup();
    const drafts = tab();
    const fresh = defaults();
    drafts.open("a", fresh);
    drafts.edit("a", {text: "first"}, fresh);
    const submitted = drafts.beginSend("a", fresh);
    const reopened = tab();
    reopened.open("a", fresh);
    expect(reopened.get("a")).toMatchObject({text: "first", sending: true, restoredSending: true});
    drafts.edit("a", {text: "new edit"}, fresh);
    drafts.finishSend("a", submitted, true, fresh);
    expect(JSON.parse(values.get(key("a"))!)).toMatchObject({text: "new edit", sending: false});
    const refused = drafts.beginSend("a", fresh);
    drafts.finishSend("a", refused, false, fresh);
    expect(JSON.parse(values.get(key("a"))!)).toMatchObject({text: "new edit", sending: false});
  });

  it("reads other tabs only on open, and an older admission preserves a newer stored edit", () => {
    const {values, tab} = setup();
    const first = tab(), second = tab(), fresh = defaults();
    first.open("a", fresh);
    first.edit("a", {text: "before"}, fresh);
    const sent = first.beginSend("a", fresh);
    second.open("a", fresh);
    second.edit("a", {text: "after", sending: false, restoredSending: false}, fresh);
    second.flush(); // the person stopped typing in the second tab
    expect(first.get("a")?.text).toBe("before");
    first.finishSend("a", sent, true, fresh);
    expect(JSON.parse(values.get(key("a"))!).text).toBe("after");
    first.open("a", fresh);
    expect(first.get("a")?.text).toBe("after");
    const preferences = new BrowserPreferenceStore(entry);
    expect(preferences.storageEvent({key: key("a"), newValue: values.get(key("a"))!})).toBe(false);
    expect(preferences.notices()).toEqual([]);
  });

  it("prunes only this member's gone channels and removes malformed values", () => {
    const {values, tab} = setup();
    values.set(key("gone"), "{}");
    values.set(key("gone", "another member"), "{}");
    values.set(key("active"), '{"v":1,"text":"bad shape"}');
    const drafts = tab();
    drafts.prune(new Set(["active"]));
    expect(values.has(key("gone"))).toBe(false);
    expect(values.has(key("gone", "another member"))).toBe(true);
    drafts.open("active", defaults());
    expect(values.has(key("active"))).toBe(false);
    expect(drafts.get("active")).toEqual(defaults());
    expect(drafts.storageRefused("active")).toBe(false);
  });

  it("keeps each channel in memory when a write is refused", () => {
    const {tab, refuse} = setup();
    const drafts = tab(), fresh = defaults();
    drafts.open("a", fresh);
    drafts.edit("a", {text: "saved before refusal"}, fresh);
    refuse();
    drafts.edit("a", {text: "memory only"}, fresh);
    drafts.open("b", fresh);
    drafts.edit("b", {text: "other draft"}, fresh);
    drafts.open("a", fresh);
    expect(drafts.get("a")?.text).toBe("memory only");
    expect(drafts.get("b")?.text).toBe("other draft");
    expect(drafts.storageRefused("a")).toBe(true);
  });
});
