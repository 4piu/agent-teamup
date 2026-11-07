import {describe, expect, it} from "vitest";
import {ReadOnScroll, firstUnreadOpenDue, keyScrolls, opensAtFirstUnread, openingHold, pointerScrolls, readDue, type ReadEnv, type ReadView} from "./read-on-scroll";

const view = (tops: Array<[string, number, boolean?]>, extra: Partial<ReadView> = {}): ReadView =>
  ({rows: tops.map(([id, top, unread = true]) => ({id, top, unread})), scrollerTop: 100, reachesLatest: false, atBottom: false, ...extra});

describe("READSCROLL R-1, R-2 which messages are read", () => {
  it("reads the unread messages whose top is above the scroller's top, in window order", () => {
    expect(readDue(view([["a", 10], ["b", 50, false], ["c", 99.5], ["d", 100], ["e", 300]]))).toEqual(["a", "c"]);
    expect(readDue(view([["a", 10], ["b", 40], ["c", 160]]))).toEqual(["a", "b"]);
  });
  it("treats a folded message like any other: it is a row", () => {
    expect(readDue(view([["folded", -400]]))).toEqual(["folded"]);
  });
  it("reads everything at the bottom of a window that reaches the latest, and only then", () => {
    const rows: Array<[string, number]> = [["a", 150], ["b", 400]];
    expect(readDue(view(rows, {atBottom: true}))).toEqual([]);
    expect(readDue(view(rows, {reachesLatest: true}))).toEqual([]);
    expect(readDue(view(rows, {atBottom: true, reachesLatest: true}))).toEqual(["a", "b"]);
  });
});

function harness(initial: ReadView, flags: {attending?: boolean; enabled?: boolean; ready?: boolean} = {}) {
  const state = {view: initial, attending: flags.attending ?? true, enabled: flags.enabled ?? true, ready: flags.ready ?? true};
  const frames: Array<() => void> = [];
  const flushed: string[][] = [];
  const env: ReadEnv = {attending: () => state.attending, enabled: () => state.enabled, ready: () => state.ready, view: () => state.view,
    nextFrame: callback => frames.push(callback) - 1, cancelFrame: handle => { frames[handle as number] = () => undefined; }};
  const model = new ReadOnScroll(env, ids => flushed.push(ids));
  const frame = () => { const run = frames.splice(0); for (const callback of run) callback(); };
  return {state, model, frame, flushed, frames};
}

describe("READSCROLL R-1 to R-5 the model", () => {
  it("checks at most once per animation frame and hands a message on once", () => {
    const h = harness(view([["a", 10], ["b", 300]]));
    h.model.check(); h.model.check(); h.model.check();
    expect(h.frames).toHaveLength(1);
    h.frame();
    expect(h.flushed).toEqual([["a"]]);
    h.model.check(); h.frame();
    expect(h.flushed).toEqual([["a"]]);
    h.state.view = view([["a", -90], ["b", 20]]);
    h.model.check(); h.frame();
    expect(h.flushed).toEqual([["a"], ["b"]]);
  });
  it("reads nothing while not attending, then checks at once when attending begins again", () => {
    const h = harness(view([["a", 10]]), {attending: false});
    h.model.check(); h.frame();
    expect(h.flushed).toEqual([]);
    h.state.attending = true;
    h.model.attend();
    expect(h.flushed).toEqual([["a"]]);
  });
  it("reads nothing with the setting off", () => {
    const h = harness(view([["a", 10]], {reachesLatest: true, atBottom: true}), {enabled: false});
    h.model.check(); h.frame(); h.model.attend();
    expect(h.flushed).toEqual([]);
  });
  it("reads nothing until the channel's entry is captured and its opening is over, then reads what was waiting (R-6)", () => {
    const h = harness(view([["a", 300]], {reachesLatest: true, atBottom: true}), {ready: false});
    h.model.check(); h.frame();
    expect(h.flushed).toEqual([]);
    h.state.ready = true;
    h.model.check(); h.frame();
    expect(h.flushed).toEqual([["a"]]);
  });
  it("reads a live arrival at the bottom only once attended", () => {
    const h = harness(view([["a", 300, false]], {reachesLatest: true, atBottom: true}), {attending: false});
    h.state.view = view([["a", 300, false], ["b", 360]], {reachesLatest: true, atBottom: true});
    h.model.check(); h.frame();
    expect(h.flushed).toEqual([]);
    h.state.attending = true; h.model.attend();
    expect(h.flushed).toEqual([["b"]]);
  });
  it("hands nothing on after dispose", () => {
    const h = harness(view([["a", 10]]));
    h.model.check(); h.model.dispose(); h.frame(); h.model.attend();
    expect(h.flushed).toEqual([]);
  });
});

describe("READSCROLL R-6 reading is held only for the opening", () => {
  const open = {captured: true, jumping: false, entryPending: false, scrolled: false, jumpStarted: false};
  it("holds before the entry is captured and while the jump to the first unread runs", () => {
    expect(openingHold({...open, captured: false})).toBe(true);
    expect(openingHold({...open, jumping: true})).toBe(true);
  });
  it("holds from a late capture until its jump has started, unless the person scrolled first", () => {
    expect(openingHold({...open, entryPending: true})).toBe(true);
    expect(openingHold({...open, entryPending: true, jumpStarted: true})).toBe(false);
    expect(openingHold({...open, entryPending: true, scrolled: true})).toBe(false);
  });
  it("never holds after the open: a short channel that doesn't overflow becomes read at once (R-2)", () => {
    expect(openingHold(open)).toBe(false);
    const h = harness(view([["a", 10], ["b", 60]], {reachesLatest: true, atBottom: true}), {ready: !openingHold(open)});
    h.model.check(); h.frame();
    expect(h.flushed).toEqual([["a", "b"]]);
  });
});

describe("READSCROLL R-6 what counts as the person's scroll before a late capture", () => {
  const scroller = {}, button = {};
  it("counts a press on the scrollbar, not on a message, a link or a button in the scroller", () => {
    expect(pointerScrolls({target: scroller, currentTarget: scroller, offsetX: 1010}, 1000)).toBe(true);
    expect(pointerScrolls({target: scroller, currentTarget: scroller, offsetX: 400}, 1000)).toBe(false);
    expect(pointerScrolls({target: button, currentTarget: scroller, offsetX: 1010}, 1000)).toBe(false);
  });
  it("counts scroll keys outside a field, and Space only when the scroller itself has focus", () => {
    expect(keyScrolls({key: "PageDown", target: button, currentTarget: scroller}, false)).toBe(true);
    expect(keyScrolls({key: "ArrowDown", target: scroller, currentTarget: scroller}, true)).toBe(false);
    expect(keyScrolls({key: " ", target: scroller, currentTarget: scroller}, false)).toBe(true);
    expect(keyScrolls({key: " ", target: button, currentTarget: scroller}, false)).toBe(false);
    expect(keyScrolls({key: "a", target: scroller, currentTarget: scroller}, false)).toBe(false);
  });
});

describe("READSCROLL R-6 the first-unread open applies only to an entry", () => {
  it("applies to the first load and to a channel the person opened, not to a targeted open, a restoration or a personal view", () => {
    expect(opensAtFirstUnread(undefined, "chn_b")).toBe(true);
    expect(opensAtFirstUnread("chn_b", "chn_b")).toBe(true);
    expect(opensAtFirstUnread("chn_a", "chn_b")).toBe(false);
    expect(opensAtFirstUnread(null, "chn_b")).toBe(false);
  });
  const due = {entryPending: true, opensAtFirstUnread: true, scrolled: false, started: false};
  it("starts the late open once, for an entry whose first unread isn't reached and the person hasn't scrolled", () => {
    expect(firstUnreadOpenDue(due)).toBe(true);
    expect(firstUnreadOpenDue({...due, started: true})).toBe(false);
    expect(firstUnreadOpenDue({...due, scrolled: true})).toBe(false);
    expect(firstUnreadOpenDue({...due, entryPending: false})).toBe(false);
  });
  it("a targeted open with a late capture: no open at the first unread, and reading isn't held (the bar is offered)", () => {
    const targeted = null;
    const pending = true;
    expect(firstUnreadOpenDue({...due, opensAtFirstUnread: opensAtFirstUnread(targeted, "chn_b")})).toBe(false);
    const entryPending = pending && opensAtFirstUnread(targeted, "chn_b");
    expect(openingHold({captured: false, jumping: false, entryPending, scrolled: false, jumpStarted: false})).toBe(true);
    expect(openingHold({captured: true, jumping: false, entryPending, scrolled: false, jumpStarted: false})).toBe(false);
  });
  it("a restoration to the fallback channel after a removal is not an entry either", () => {
    expect(firstUnreadOpenDue({...due, opensAtFirstUnread: opensAtFirstUnread(null, "chn_global")})).toBe(false);
  });
});
