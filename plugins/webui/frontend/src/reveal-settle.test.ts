import {describe, expect, it, vi} from "vitest";
import {keepRevealed} from "./conversation-scroll";

const box = (top: number, bottom: number) => ({top, bottom, height: bottom - top}) as DOMRect;
function fixture(article: DOMRect, view: DOMRect) {
  const scrolled = vi.fn();
  const element = {isConnected: true, getBoundingClientRect: () => article, scrollIntoView: scrolled} as unknown as HTMLElement;
  const scroller = {getBoundingClientRect: () => view} as unknown as HTMLElement;
  const frames: Array<() => void> = [];
  const next = (callback: () => void) => { frames.push(callback); };
  const run = () => { while (frames.length) frames.shift()!(); };
  return {element, scroller, scrolled, next, run, frames};
}

describe("W5-3 a revealed message stays in view while the layout settles", () => {
  it("centers it again while it sits below or above the view", () => {
    const f = fixture(box(735, 824), box(82, 745));
    keepRevealed(f.element, f.scroller, () => true, 5, f.next); f.run();
    expect(f.scrolled).toHaveBeenCalledWith({block: "center"});
    expect(f.scrolled.mock.calls.length).toBe(5);
    const above = fixture(box(10, 60), box(82, 745));
    keepRevealed(above.element, above.scroller, () => true, 3, above.next); above.run();
    expect(above.scrolled).toHaveBeenCalledTimes(3);
  });
  it("leaves a message that is inside the view alone", () => {
    const f = fixture(box(300, 380), box(82, 745));
    keepRevealed(f.element, f.scroller, () => true, 5, f.next); f.run();
    expect(f.scrolled).not.toHaveBeenCalled();
  });
  it("never moves a message taller than the view", () => {
    const f = fixture(box(100, 900), box(82, 745));
    keepRevealed(f.element, f.scroller, () => true, 5, f.next); f.run();
    expect(f.scrolled).not.toHaveBeenCalled();
  });
  it("stops at once when another navigation started or the row is gone", () => {
    const f = fixture(box(735, 824), box(82, 745));
    let live = true;
    keepRevealed(f.element, f.scroller, () => live, 5, f.next);
    live = false; f.run();
    expect(f.scrolled).not.toHaveBeenCalled();
    const gone = fixture(box(735, 824), box(82, 745));
    (gone.element as {isConnected: boolean}).isConnected = false;
    keepRevealed(gone.element, gone.scroller, () => true, 5, gone.next); gone.run();
    expect(gone.scrolled).not.toHaveBeenCalled();
  });
  it("is bounded by the frame count", () => {
    const f = fixture(box(735, 824), box(82, 745));
    keepRevealed(f.element, f.scroller, () => true, 2, f.next); f.run();
    expect(f.scrolled).toHaveBeenCalledTimes(2);
    expect(f.frames).toHaveLength(0);
  });
});
