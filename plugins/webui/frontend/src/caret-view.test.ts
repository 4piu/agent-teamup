// @vitest-environment jsdom
import {describe, expect, it} from "vitest";
import {composerRangeInView, scrollToShow} from "./caret-view";

// the least scroll that shows the caret's line.
describe("scrollToShow", () => {
  it("leaves the scroll alone when the line is inside", () => { expect(scrollToShow(100, 200, 150, 170)).toBe(100); });
  it("scrolls up just enough when the line is above", () => { expect(scrollToShow(100, 200, 80, 100)).toBe(80); });
  it("scrolls down just enough when the line is below", () => { expect(scrollToShow(100, 200, 290, 310)).toBe(110); });
  it("never scrolls below zero", () => { expect(scrollToShow(0, 200, 0, 20)).toBe(0); });
});

describe("composerRangeInView on an empty line", () => {
  // A box 100 px tall (client 98) with 4 px padding, 20 px lines, scrolled to 40; the caret's line sits below the visible part.
  const setup = (lineTop: number, lineHeight: number, blockHeight = lineHeight) => {
    const element = document.createElement("div");
    element.style.cssText = "line-height: 20px; padding: 4px 0";
    Object.defineProperty(element, "clientHeight", {value: 98});
    element.scrollTop = 40;
    element.getBoundingClientRect = () => ({top: 0, height: 100} as DOMRect);
    const line = document.createElement("p");
    line.getBoundingClientRect = () => ({top: lineTop, height: blockHeight} as DOMRect);
    element.append(line);
    const range = {getClientRects: () => [], getBoundingClientRect: () => ({top: 0, height: 0}), endContainer: line, endOffset: 0} as unknown as Range;
    return {element, range, lineHeight};
  };
  it("scrolls the empty line and its bottom padding into view", () => {
    const {element, range} = setup(94, 20);
    // the line spans 134..154 in content; with its 4 px padding below, the view must end at 158
    expect(composerRangeInView(element, range)).toBe(158 - 98);
  });
  it("leaves the scroll alone when the line is already shown", () => {
    const {element, range} = setup(40, 20);
    expect(composerRangeInView(element, range)).toBe(40);
  });
  it("leaves the scroll alone when the block is not one line tall", () => {
    const {element, range} = setup(94, 20, 90);
    expect(composerRangeInView(element, range)).toBe(40);
  });
});
