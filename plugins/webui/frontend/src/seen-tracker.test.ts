import {describe, expect, it} from "vitest";
import {SeenTracker, seenDwellMs, type SeenEntry, type SeenEnv} from "./seen-tracker";

/** A browser stand-in: manual time, a manual intersection observer, and switchable visibility and focus. */
class FakeEnv implements SeenEnv {
  now = 0;
  attendingNow = true;
  watched = new Set<Element>();
  private timers = new Map<number, {at: number; run: () => void}>();
  private frames: (() => void)[] = [];
  private next = 1;
  private callback: (entries: SeenEntry[]) => void = () => undefined;
  disconnected = false;
  observer(callback: (entries: SeenEntry[]) => void) {
    this.callback = callback;
    return {observe: (target: Element) => { this.watched.add(target); }, unobserve: (target: Element) => { this.watched.delete(target); }, disconnect: () => { this.disconnected = true; this.watched.clear(); }};
  }
  setTimer(run: () => void, ms: number) { const id = this.next++; this.timers.set(id, {at: this.now + ms, run}); return id; }
  clearTimer(handle: unknown) { this.timers.delete(handle as number); }
  nextFrame(run: () => void) { this.frames.push(run); return this.frames.length; }
  cancelFrame() { this.frames = []; }
  attending() { return this.attendingNow; }
  get timerCount() { return this.timers.size; }
  intersect(target: Element, isIntersecting: boolean) { this.callback([{target, isIntersecting}]); }
  /** Advances time, firing due timers, then runs one animation frame. */
  advance(ms: number) {
    const end = this.now + ms;
    for (;;) {
      const due = [...this.timers.entries()].filter(([, timer]) => timer.at <= end).sort((a, b) => a[1].at - b[1].at)[0];
      if (!due) break;
      this.timers.delete(due[0]); this.now = due[1].at; due[1].run();
    }
    this.now = end;
    const frames = this.frames; this.frames = [];
    for (const frame of frames) frame();
  }
}

const marker = (id: string) => ({id} as unknown as Element);
const setup = (ids: string[]) => {
  const env = new FakeEnv();
  const writes: string[][] = [];
  const tracker = new SeenTracker(env, batch => writes.push(batch));
  const markers = new Map(ids.map(id => [id, marker(id)]));
  tracker.sync(markers);
  return {env, writes, tracker, markers, el: (id: string) => markers.get(id)!};
};

describe("the Seen tracker (W5-3, R-28)", () => {
  it("dwells for exactly one second, a rule and not a setting", () => {
    expect(seenDwellMs).toBe(1000);
  });

  it("(a) an end in view for 500 ms and then scrolled away is not Seen", () => {
    const {env, writes, el} = setup(["m1"]);
    env.intersect(el("m1"), true); env.advance(500);
    env.intersect(el("m1"), false); env.advance(2000);
    expect(writes).toEqual([]);
    expect(env.timerCount).toBe(0);
  });

  it("(b) an end in view for 1 200 ms is Seen once", () => {
    const {env, writes, el, tracker, markers} = setup(["m1"]);
    env.intersect(el("m1"), true); env.advance(999);
    expect(writes).toEqual([]);
    env.advance(201);
    expect(writes).toEqual([["m1"]]);
    // It is no longer watched, and later passes of the same unread entry write nothing more.
    env.advance(5000); tracker.sync(markers); env.intersect(el("m1"), true); env.advance(5000);
    expect(writes).toEqual([["m1"]]);
  });

  it("(c) a hidden tab does not count; showing it again starts a fresh second", () => {
    const {env, writes, el, tracker} = setup(["m1"]);
    env.intersect(el("m1"), true); env.advance(400);
    env.attendingNow = false; tracker.pause();
    env.advance(2000);
    expect(writes).toEqual([]);
    env.attendingNow = true; tracker.resume();
    env.advance(900);
    expect(writes).toEqual([]);
    env.advance(150);
    expect(writes).toEqual([["m1"]]);
  });

  it("(c) an end that comes into view while the tab is hidden waits for the tab", () => {
    const {env, writes, el, tracker} = setup(["m1"]);
    env.attendingNow = false;
    env.intersect(el("m1"), true); env.advance(3000);
    expect(writes).toEqual([]);
    env.attendingNow = true; tracker.resume(); env.advance(1000);
    expect(writes).toEqual([["m1"]]);
  });

  it("(d) a folded message has no marker, so it is not Seen until expanded and its end then stays in view", () => {
    const {env, writes, tracker, markers} = setup(["m1"]);
    const folded = new Map(markers); folded.delete("m1");
    tracker.sync(folded); env.advance(5000);
    expect(writes).toEqual([]);
    const expanded = new Map(folded); const end = marker("m1"); expanded.set("m1", end);
    tracker.sync(expanded);
    env.intersect(end, true); env.advance(1000);
    expect(writes).toEqual([["m1"]]);
  });

  it("(e) a message taller than the viewport becomes Seen when its end has been in view for a second, not when its start was", () => {
    const {env, writes, el} = setup(["tall"]);
    // Scrolling through: the end enters, leaves and enters again.
    env.advance(3000);
    expect(writes).toEqual([]);
    env.intersect(el("tall"), true); env.advance(300); env.intersect(el("tall"), false);
    env.intersect(el("tall"), true); env.advance(1000);
    expect(writes).toEqual([["tall"]]);
  });

  it("(g) nothing is written without an end coming into view, however long it stays unread", () => {
    const {env, writes} = setup(["m1", "m2"]);
    env.advance(60_000);
    expect(writes).toEqual([]);
  });

  it("batches messages that become Seen together into one write per frame", () => {
    const {env, writes, el} = setup(["m1", "m2", "m3"]);
    env.intersect(el("m1"), true); env.intersect(el("m2"), true); env.intersect(el("m3"), true);
    env.advance(1000);
    expect(writes).toEqual([["m1", "m2", "m3"]]);
  });

  it("stops watching a marker that leaves the unread set, and clears everything when disposed", () => {
    const {env, writes, el, tracker, markers} = setup(["m1", "m2"]);
    env.intersect(el("m1"), true); env.intersect(el("m2"), true); env.advance(500);
    const rest = new Map(markers); rest.delete("m1");
    tracker.sync(rest);
    expect(env.watched.has(el("m1"))).toBe(false);
    env.advance(600);
    expect(writes).toEqual([["m2"]]);
    env.intersect(el("m2"), true);
    tracker.dispose();
    expect(env.disconnected).toBe(true);
    expect(env.timerCount).toBe(0);
    env.advance(5000);
    expect(writes).toEqual([["m2"]]);
  });
});
