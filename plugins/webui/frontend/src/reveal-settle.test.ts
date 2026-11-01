import {describe, expect, it, vi} from "vitest";
import {keepRevealed} from "./conversation-scroll";

const box = (top: number, bottom: number) => ({top, bottom, height: bottom - top}) as DOMRect;
type Handler = (event?: unknown) => void;
const view = box(82, 745);

/** A scroller and document stand-in with listeners, a movable article box, a manual frame clock and a manual time. */
function fixture(article: DOMRect) {
  const handlers = new Map<string, Set<Handler>>();
  const target = {
    addEventListener: (type: string, handler: Handler) => { (handlers.get(type) ?? handlers.set(type, new Set()).get(type)!).add(handler); },
    removeEventListener: (type: string, handler: Handler) => { handlers.get(type)?.delete(handler); },
  };
  const state = {article, now: 0};
  const scrolled = vi.fn((arg: ScrollIntoViewOptions) => {
    const height = state.article.height, top = view.top + (view.height - height) / 2;
    state.article = arg.block === "center" ? box(top, top + height) : state.article;
  });
  const element = {isConnected: true, getBoundingClientRect: () => state.article, scrollIntoView: scrolled} as unknown as HTMLElement;
  const scroller = {...target, getBoundingClientRect: () => view, ownerDocument: target} as unknown as HTMLElement;
  const frames: Array<() => void> = [];
  const next = (callback: () => void) => { frames.push(callback); };
  /** One frame, 16 ms later. */
  const frame = () => { state.now += 16; frames.shift()?.(); };
  const run = (ms: number) => { const end = state.now + ms; while (frames.length && state.now < end) frame(); };
  const fire = (type: string, event: unknown = {}) => handlers.get(type)?.forEach(handler => handler(event));
  const listeners = () => [...handlers.values()].reduce((sum, set) => sum + set.size, 0);
  const keep = (current: () => boolean = () => true) => keepRevealed(element, scroller, current, 2000, next, () => state.now);
  return {element, scroller, scrolled, keep, frame, run, fire, listeners, frames, state};
}

describe("W5-4 a revealed message stays shown while the layout settles", () => {
  it("centers a row that falls outside the view again, and checks again on later frames", () => {
    const f = fixture(box(735, 824));
    f.keep(); f.frame();
    expect(f.scrolled).toHaveBeenCalledTimes(1);
    expect(f.scrolled).toHaveBeenCalledWith({block: "center"});
    f.state.article = box(735, 824); // the composer appeared again
    f.frame();
    expect(f.scrolled).toHaveBeenCalledTimes(2);
  });
  it("leaves a row that is wholly inside the view alone", () => {
    const f = fixture(box(300, 380));
    f.keep(); f.run(500);
    expect(f.scrolled).not.toHaveBeenCalled();
  });
  it("never scrolls a row taller than the view", () => {
    const f = fixture(box(100, 900));
    f.keep(); f.run(500);
    expect(f.scrolled).not.toHaveBeenCalled();
  });
  it("lasts 2000 ms even when the row has been steady, then removes its frame loop and listeners", () => {
    const f = fixture(box(300, 380));
    f.keep(); f.run(1900);
    expect(f.frames).toHaveLength(1);
    f.state.article = box(735, 824);
    f.run(200);
    expect(f.frames).toHaveLength(0);
    expect(f.listeners()).toBe(0);
    const scrolls = f.scrolled.mock.calls.length;
    f.frame();
    expect(f.scrolled.mock.calls.length).toBe(scrolls);
  });
  it.each(["wheel", "touchstart", "pointerdown"])("stops at once on a scroll intent (%s) on the scroller", type => {
    const f = fixture(box(735, 824));
    f.keep(); f.fire(type);
    f.run(100);
    expect(f.scrolled).not.toHaveBeenCalled();
    expect(f.listeners()).toBe(0);
  });
  it.each(["ArrowUp", "ArrowDown", "PageUp", "PageDown", "Home", "End", " "])("stops on the scrolling key %j outside a text field", key => {
    const f = fixture(box(735, 824));
    f.keep(); f.fire("keydown", {key, target: {tagName: "DIV", isContentEditable: false}});
    f.run(100);
    expect(f.scrolled).not.toHaveBeenCalled();
    expect(f.listeners()).toBe(0);
  });
  it("is not released by another key, or by a key typed in a text field", () => {
    const f = fixture(box(735, 824));
    f.keep();
    f.fire("keydown", {key: "a", target: {tagName: "DIV"}});
    f.fire("keydown", {key: "ArrowDown", target: {tagName: "TEXTAREA"}});
    f.fire("keydown", {key: "Home", target: {tagName: "INPUT"}});
    f.fire("keydown", {key: " ", target: {tagName: "DIV", isContentEditable: true}});
    f.frame();
    expect(f.scrolled).toHaveBeenCalledTimes(1);
  });
  it("is not released by its own scrolls", () => {
    const f = fixture(box(735, 824));
    f.keep(); f.fire("scroll");
    f.frame();
    expect(f.scrolled).toHaveBeenCalledTimes(1);
  });
  it("stops when another navigation started or the row left the document", () => {
    const f = fixture(box(735, 824));
    let live = true;
    f.keep(() => live);
    live = false; f.run(100);
    expect(f.scrolled).not.toHaveBeenCalled();
    expect(f.listeners()).toBe(0);
    const gone = fixture(box(735, 824));
    gone.keep();
    (gone.element as {isConnected: boolean}).isConnected = false;
    gone.run(100);
    expect(gone.scrolled).not.toHaveBeenCalled();
    expect(gone.listeners()).toBe(0);
  });
});
