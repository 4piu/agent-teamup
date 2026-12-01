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
  return {values, tab, refuse: () => { refused = true; }, allow: () => { refused = false; }};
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

  it("keeps an edit made while a send is in flight, even if another tab saved meanwhile", () => {
    const {values, tab} = setup();
    const first = tab(), second = tab(), fresh = defaults();
    first.open("a", fresh);
    first.edit("a", {text: "before"}, fresh);
    const sent = first.beginSend("a", fresh);
    second.open("a", fresh);
    second.edit("a", {text: "other tab", sending: false, restoredSending: false}, fresh);
    second.flush();
    first.edit("a", {text: "typed after sending"}, fresh); // not yet written: the 1 s pause has not passed
    first.finishSend("a", sent, true, fresh);
    expect(JSON.parse(values.get(key("a"))!)).toMatchObject({text: "typed after sending", sending: false});
  });

  it("keeps a refused write eligible for the next flush", () => {
    const {values, tab, refuse, allow} = setup();
    const drafts = tab(), fresh = defaults();
    drafts.open("a", fresh);
    drafts.edit("a", {text: "typed during the outage"}, fresh);
    refuse();
    drafts.flush();
    expect(drafts.storageRefused("a")).toBe(true);
    expect(values.has(key("a"))).toBe(false);
    allow();
    drafts.flush();
    expect(JSON.parse(values.get(key("a"))!).text).toBe("typed during the outage");
    expect(drafts.storageRefused("a")).toBe(false);
  });

  it("does not let a late admission delete another tab's draft after the sending marker was refused", () => {
    const {values, tab, refuse, allow} = setup();
    const first = tab(), second = tab(), fresh = defaults();
    first.open("a", fresh);
    first.edit("a", {text: "before"}, fresh);
    first.flush();
    refuse();
    const sent = first.beginSend("a", fresh); // the marker's write is refused and stays pending
    allow();
    second.open("a", fresh);
    second.edit("a", {text: "other tab"}, fresh);
    second.flush();
    first.finishSend("a", sent, true, fresh);
    expect(JSON.parse(values.get(key("a"))!).text).toBe("other tab");
  });

  it.each([false, true])("keeps a refused settlement eligible for the next flush (newer edit: %s)", (edit) => {
    const {values, tab, refuse, allow} = setup();
    const drafts = tab(), fresh = defaults();
    drafts.open("a", fresh);
    drafts.edit("a", {text: "before"}, fresh);
    const sent = drafts.beginSend("a", fresh);
    if (edit) drafts.edit("a", {text: "newer"}, fresh);
    refuse();
    drafts.flush();
    drafts.finishSend("a", sent, true, fresh);
    allow();
    drafts.flush();
    const stored = values.get(key("a"));
    if (edit) expect(JSON.parse(stored!)).toMatchObject({text: "newer", sending: false});
    else expect(stored).toBeUndefined();
  });

  it("a refused settlement keeps its ownership check: another tab's save is not overwritten by the retry", () => {
    const {values, tab, refuse, allow} = setup();
    const first = tab(), second = tab(), fresh = defaults();
    first.open("a", fresh);
    first.edit("a", {text: "before"}, fresh);
    const sent = first.beginSend("a", fresh);
    refuse();
    first.finishSend("a", sent, true, fresh); // settlement refused, stays pending with its guard
    allow();
    second.open("a", fresh);
    second.edit("a", {text: "other tab"}, fresh);
    second.flush();
    first.flush();
    expect(JSON.parse(values.get(key("a"))!).text).toBe("other tab");
  });

  it("a key after a refused settlement is the person's own edit and is written unguarded", () => {
    const {values, tab, refuse, allow} = setup();
    const first = tab(), second = tab(), fresh = defaults();
    first.open("a", fresh);
    first.edit("a", {text: "before"}, fresh);
    const sent = first.beginSend("a", fresh);
    refuse();
    first.finishSend("a", sent, false, fresh);
    allow();
    second.open("a", fresh);
    second.edit("a", {text: "other tab"}, fresh);
    second.flush();
    first.edit("a", {text: "typed again"}, fresh);
    first.flush();
    expect(JSON.parse(values.get(key("a"))!)).toMatchObject({text: "typed again", sending: false});
  });

  it("keeps another tab's later save when this tab's own edit was already written before the send settled", () => {
    const {values, tab} = setup();
    const first = tab(), second = tab(), fresh = defaults();
    first.open("a", fresh);
    first.edit("a", {text: "before"}, fresh);
    const sent = first.beginSend("a", fresh);
    first.edit("a", {lostFiles: []}, fresh);
    first.flush(); // the person left the box: the dismissal is stored
    second.open("a", fresh);
    second.edit("a", {text: "newest, other tab"}, fresh);
    second.flush();
    first.finishSend("a", sent, true, fresh);
    expect(JSON.parse(values.get(key("a"))!).text).toBe("newest, other tab");
  });

  it.each([true, false])("keeps another tab's save when the send-time write was refused and no edit followed (admitted: %s)", (admitted) => {
    const {values, tab, refuse, allow} = setup();
    const first = tab(), second = tab(), fresh = defaults();
    first.open("a", fresh);
    first.edit("a", {text: "typed before sending"}, fresh); // not yet written
    refuse();
    const sent = first.beginSend("a", fresh); // refused, stays pending
    allow();
    second.open("a", fresh);
    second.edit("a", {text: "newest, other tab"}, fresh);
    second.flush();
    first.finishSend("a", sent, admitted, fresh);
    expect(JSON.parse(values.get(key("a"))!).text).toBe("newest, other tab");
  });

  describe("settlement matrix: before-send edit x send-time write x edit after send x other tab x outcome", () => {
    const cases: [boolean, boolean, "none" | "written" | "unwritten", boolean, boolean][] = [];
    for (const beforeFlushed of [true, false]) for (const outage of [false, true])
      for (const after of ["none", "written", "unwritten"] as const) for (const other of [false, true]) for (const admitted of [true, false])
        cases.push([beforeFlushed, outage, after, other, admitted]);
    it.each(cases)("before-send edit written %s, send-time outage %s, edit after send %s, other tab saved %s, admitted %s", (beforeFlushed, outage, after, other, admitted) => {
      const {values, tab, refuse, allow} = setup();
      const first = tab(), second = tab(), fresh = defaults();
      first.open("a", fresh);
      first.edit("a", {text: "before"}, fresh);
      if (beforeFlushed) first.flush();
      if (outage) refuse();
      const sent = first.beginSend("a", fresh);
      allow();
      if (after !== "none") first.edit("a", {lostFiles: ["note.txt"], text: "after"}, fresh);
      if (after === "written") first.flush();
      if (other) { second.open("a", fresh); second.edit("a", {text: "other tab"}, fresh); second.flush(); }
      first.finishSend("a", sent, admitted, fresh);
      first.flush();
      const stored = values.get(key("a"));
      const text = stored === undefined ? undefined : JSON.parse(stored).text;
      if (other && after !== "unwritten") expect(text).toBe("other tab"); // AT-412: only an unwritten newest edit outranks another tab's save
      else if (after !== "none") expect(text).toBe("after"); // the person's newest text is kept
      else if (admitted) expect(text).toBeUndefined(); // admitted unchanged: the record is cleared
      else expect(text).toBe("before"); // failed unchanged: the draft returns without the sending marker
    });
  });

  describe("model: every sequence of up to 5 events leaves the record the reference model says", () => {
    type Event = "key" | "flush" | "send" | "admit" | "fail" | "other" | "refuse" | "allow";
    const events: Event[] = ["key", "flush", "send", "admit", "fail", "other", "refuse", "allow"];
    // Reference model of whose record is in storage. A is the tab under test, B another tab. `version` counts writes to storage; a
    // guarded write by A is skipped when storage changed since A last wrote or read it (`seen`).
    function model(sequence: Event[], restored: boolean): string | undefined {
      let stored: string | undefined = restored ? "r0" : undefined, version = 0, seen = 0, refused = false;
      let memory = "t0", sending = false, keysSinceSend = false;
      // The unwritten change: what to write (undefined = remove the record; `memory` means the draft as it is) and with which guard.
      let pending: {guarded: boolean; afterSend: boolean; settlement?: {text: string | undefined}} | null = {guarded: false, afterSend: false};
      let settled = false, serial = 0; // the first edit "t0" is unwritten
      const write = (text: string | undefined, guarded: boolean): boolean => {
        if (refused) return false;
        if (guarded && version !== seen) return true; // skipped: another tab's record stays
        version++; seen = version; stored = text; return true;
      };
      const flush = () => { if (pending && write(pending.settlement ? pending.settlement.text : memory, pending.guarded)) pending = null; };
      for (const event of [...sequence, "allow" as Event, "flush" as Event]) {
        if (event === "key") {
          memory = `k${++serial}`; if (sending) keysSinceSend = true;
          pending = {guarded: false, afterSend: sending || (pending?.afterSend ?? false)};
        } else if (event === "flush") flush();
        else if (event === "send" && !sending && !settled) { sending = true; keysSinceSend = false; pending = {guarded: false, afterSend: false}; flush(); } // the sending marker is written at once
        else if ((event === "admit" || event === "fail") && sending) {
          const guarded: boolean = !pending?.afterSend;
          const text = event === "admit" && !keysSinceSend ? undefined : memory;
          sending = false; settled = true; pending = null;
          if (!write(text, guarded)) pending = {guarded, afterSend: false, settlement: {text}};
        } else if (event === "other") { version++; stored = `b${++serial}`; }
        else if (event === "refuse") refused = true;
        else if (event === "allow") refused = false;
      }
      return stored;
    }
    function run(sequence: Event[], restored: boolean): string | undefined {
      const {values, tab, refuse, allow} = setup();
      const first = tab(), second = tab(), fresh = defaults();
      if (restored) { // an earlier session left a record whose sending marker is set; this tab restores it
        const earlier = tab(); earlier.open("a", fresh); earlier.edit("a", {text: "r0", sending: true}, fresh); earlier.flush();
      }
      let refusedNow = false, serial = 0, sent: ReturnType<typeof first.beginSend> | undefined, sending = false, settled = false;
      first.open("a", fresh); second.open("a", fresh);
      first.edit("a", {text: "t0"}, fresh);
      for (const event of [...sequence, "allow" as Event, "flush" as Event]) {
        if (event === "key") first.edit("a", {text: `k${++serial}`}, fresh);
        else if (event === "flush") first.flush();
        else if (event === "send" && !sending && !settled) { sent = first.beginSend("a", fresh); sending = true; }
        else if ((event === "admit" || event === "fail") && sending) { first.finishSend("a", sent!, event === "admit", fresh); sending = false; settled = true; }
        else if (event === "other") {
          if (refusedNow) allow();
          second.edit("a", {text: `b${++serial}`}, fresh); second.flush();
          if (refusedNow) refuse();
        } else if (event === "refuse") { refuse(); refusedNow = true; }
        else if (event === "allow") { allow(); refusedNow = false; }
      }
      const raw = values.get(key("a"));
      return raw === undefined ? undefined : JSON.parse(raw).text;
    }
    // The serial in the model advances per key and per other-tab save in the same order as in run(), so the texts agree.
    const sequences: Event[][] = [[]];
    for (let length = 1; length <= 5; length++) {
      const previous = sequences.filter(sequence => sequence.length === length - 1);
      for (const sequence of previous) for (const event of events) sequences.push([...sequence, event]);
    }
    it("matches the reference model on all sequences", () => {
      const wrong: string[] = [];
      for (const sequence of sequences) {
        for (const restored of [false, true]) {
          const expected = model(sequence, restored), actual = run(sequence, restored);
          if (expected !== actual) wrong.push(`${restored ? "restored " : ""}${sequence.join(",")}: model ${expected}, store ${actual}`);
        }
      }
      expect(wrong.slice(0, 10)).toEqual([]);
    });
    it("covers the named scenarios", () => {
      // Rex's three review findings, each as one sequence (the first edit "t0" is unwritten at the start).
      expect(run(["flush", "send", "other", "admit"], false)).toBe("b1"); // marker written, another tab saved, late admission defers
      expect(run(["refuse", "send", "allow", "other", "admit"], false)).toBe("b1"); // refused send-time write, no edit after
      expect(run(["send", "key", "flush", "other", "admit"], false)).toBe("b2"); // an edit after Send already written defers too
      expect(run(["send", "other", "key", "admit"], false)).toBe("k2"); // an unwritten edit after Send is the person's newest
      // A restored sending marker is not a send in flight: editing it and sending again, with a refused send-time write, still defers.
      expect(run(["refuse", "send", "allow", "other", "admit"], true)).toBe("b1");
      expect(run(["refuse", "send", "allow", "other", "fail"], true)).toBe("b1");
    });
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
