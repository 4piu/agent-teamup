import {describe, expect, it} from "vitest";
import {ReadOnScroll, readDue, type ReadEnv, type ReadView} from "./read-on-scroll";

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
