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

describe("composerRangeInView after a line break", () => {
  // The shape Enter leaves: one paragraph holding the earlier lines, the inserted break and the editor's trailing break; the caret sits
  // between the two breaks. A box 100 px tall (client 98), 4 px padding, 20 px lines, scrolled to 40.
  const setup = (rangeRect: {top: number; height: number}, breakTop: number) => {
    const element = document.createElement("div");
    element.style.cssText = "line-height: 20px; padding: 4px 0";
    Object.defineProperty(element, "clientHeight", {value: 98});
    element.scrollTop = 40;
    element.getBoundingClientRect = () => ({top: 0, height: 100} as DOMRect);
    const paragraph = document.createElement("p");
    paragraph.getBoundingClientRect = () => ({top: -40, height: 360} as DOMRect);
    paragraph.append(document.createTextNode("Line 26"), document.createElement("br"), document.createElement("br"));
    (paragraph.childNodes[2] as HTMLElement).getBoundingClientRect = () => ({top: breakTop, height: 20} as DOMRect);
    element.append(paragraph);
    const range = {collapsed: true, getClientRects: () => rangeRect.height ? [rangeRect] : [], getBoundingClientRect: () => rangeRect, endContainer: paragraph, endOffset: 2} as unknown as Range;
    return {element, range};
  };
  it("scrolls the new line and its padding in when the range has no rectangle", () => {
    const {element, range} = setup({top: 0, height: 0}, 94);
    expect(composerRangeInView(element, range)).toBe(158 - 98);
  });
  it("uses the break's line when the range's rectangle is the one of the line before", () => {
    const {element, range} = setup({top: 74, height: 20}, 94);
    expect(composerRangeInView(element, range)).toBe(158 - 98);
  });
  it("uses the range's rectangle when no break is next to the caret", () => {
    const {element, range} = setup({top: 94, height: 20}, 0);
    (range as unknown as {endOffset: number}).endOffset = 1;
    expect(composerRangeInView(element, range)).toBe(158 - 98);
  });
});
