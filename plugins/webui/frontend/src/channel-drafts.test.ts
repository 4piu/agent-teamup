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

  it("tabs do not coordinate: the last write is stored, and a send's settlement is this tab's own (AT-421 rule 3)", () => {
    const {values, tab} = setup();
    const first = tab(), second = tab(), fresh = defaults();
    first.open("a", fresh);
    first.edit("a", {text: "before"}, fresh);
    const sent = first.beginSend("a", fresh);
    second.open("a", fresh);
    second.edit("a", {text: "other tab", sending: false, restoredSending: false}, fresh);
    second.flush();
    first.finishSend("a", sent, true, fresh); // unchanged since Send: this tab removes the stored draft
    expect(values.has(key("a"))).toBe(false);
    first.edit("a", {text: "typed again"}, fresh);
    second.edit("a", {text: "last write"}, fresh);
    first.flush();
    second.flush();
    expect(JSON.parse(values.get(key("a"))!).text).toBe("last write");
  });

  describe("model: every sequence of up to 6 events, from every initial state the page can load", () => {
    // This tab's own states only. Reachable initial states: nothing stored; a stored draft (opened, then typed over); a stored
    // draft restored with the sending marker; a draft typed but not yet saved. Not modelled because they cannot occur here: a
    // second tab's writes (a tab never reads or defers to them), a send settled twice (the page settles each Send once), a
    // stored record from another version (the codec refuses it on open), and a channel switch (it flushes, then reopens: the
    // same as a flush followed by open, covered by the flush event and the open tests above).
    type Event = "key" | "flush" | "send" | "admit" | "fail" | "refuse" | "allow";
    type Start = "empty" | "stored" | "restored-sending" | "typed-unsaved";
    const events: Event[] = ["key", "flush", "send", "admit", "fail", "refuse", "allow"];
    const starts: Start[] = ["empty", "stored", "restored-sending", "typed-unsaved"];
    // Reference model: what is in storage after the sequence, then recovery and a final flush.
    function model(sequence: Event[], start: Start): {text?: string; sending?: boolean} {
      let stored: {text: string; sending: boolean} | undefined = start === "stored" ? {text: "r0", sending: false}
        : start === "restored-sending" ? {text: "r0", sending: true} : undefined;
      let memory = start === "empty" ? "" : start === "typed-unsaved" ? "t0" : "r0", sending = false, changedSinceSend = false, refused = false, serial = 0;
      let unwritten: {text: string | undefined; sending: boolean} | null = start === "typed-unsaved" ? {text: "t0", sending: false} : null;
      let marker = start === "restored-sending"; // the restored sending marker stays on the draft until the person sends it again
      // A draft with no text and no marker equals the empty draft, which is stored as no record at all.
      const flush = () => { if (unwritten && !refused) { stored = unwritten.text === undefined || (unwritten.text === "" && !unwritten.sending) ? undefined : {text: unwritten.text, sending: unwritten.sending}; unwritten = null; } };
      for (const event of [...sequence, "allow" as Event, "flush" as Event]) {
        if (event === "key") { memory = `k${++serial}`; if (sending) changedSinceSend = true; unwritten = {text: memory, sending: sending || marker}; }
        else if (event === "flush") flush();
        else if (event === "send" && !sending) { sending = true; marker = false; changedSinceSend = false; unwritten = {text: memory, sending: true}; flush(); }
        else if ((event === "admit" || event === "fail") && sending) {
          const removed = event === "admit" && !changedSinceSend;
          sending = false;
          if (removed) memory = ""; // an admitted, unchanged draft is cleared
          unwritten = {text: removed ? undefined : memory, sending: false}; // the settlement's own write, retried by a later flush if refused
          flush();
        } else if (event === "refuse") refused = true;
        else if (event === "allow") refused = false;
      }
      return stored ? {text: stored.text, sending: stored.sending} : {};
    }
    function run(sequence: Event[], start: Start): {text?: string; sending?: boolean} {
      const {values, tab, refuse, allow} = setup();
      const drafts = tab(), fresh = defaults();
      if (start === "stored" || start === "restored-sending") {
        const earlier = tab(); earlier.open("a", fresh); earlier.edit("a", {text: "r0", sending: start === "restored-sending"}, fresh); earlier.flush();
      }
      drafts.open("a", fresh);
      if (start === "typed-unsaved") drafts.edit("a", {text: "t0"}, fresh);
      let serial = 0, sent: ReturnType<typeof drafts.beginSend> | undefined, sending = false;
      for (const event of [...sequence, "allow" as Event, "flush" as Event]) {
        if (event === "key") drafts.edit("a", {text: `k${++serial}`}, fresh);
        else if (event === "flush") drafts.flush();
        else if (event === "send" && !sending) { sent = drafts.beginSend("a", fresh); sending = true; }
        else if ((event === "admit" || event === "fail") && sending) { drafts.finishSend("a", sent!, event === "admit", fresh); sending = false; }
        else if (event === "refuse") refuse();
        else if (event === "allow") allow();
      }
      const raw = values.get(key("a"));
      if (raw === undefined) return {};
      const stored = JSON.parse(raw) as {text: string; sending: boolean};
      return {text: stored.text, sending: stored.sending};
    }
    const sequences: Event[][] = [[]];
    for (let length = 1; length <= 6; length++) {
      for (const sequence of sequences.filter(item => item.length === length - 1)) for (const event of events) sequences.push([...sequence, event]);
    }
    it.each(starts)("matches the reference model on every sequence (start: %s)", (start) => {
      const wrong: string[] = [];
      for (const sequence of sequences) {
        const expected = model(sequence, start), actual = run(sequence, start);
        if (JSON.stringify(expected) !== JSON.stringify(actual)) wrong.push(`${sequence.join(",")}: model ${JSON.stringify(expected)}, store ${JSON.stringify(actual)}`);
      }
      expect(wrong.slice(0, 10)).toEqual([]);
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
