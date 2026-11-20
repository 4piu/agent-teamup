import {describe, expect, it} from "vitest";
import {caretOffset, scrollToShow} from "./caret-view";

// REPLYCARET RC-2: the least scroll that shows the caret's line.
describe("scrollToShow", () => {
  it("leaves the scroll alone when the line is inside", () => { expect(scrollToShow(100, 200, 150, 170)).toBe(100); });
  it("scrolls up just enough when the line is above", () => { expect(scrollToShow(100, 200, 80, 100)).toBe(80); });
  it("scrolls down just enough when the line is below", () => { expect(scrollToShow(100, 200, 290, 310)).toBe(110); });
  it("never scrolls below zero", () => { expect(scrollToShow(0, 200, 0, 20)).toBe(0); });
});

describe("caretOffset", () => {
  it("is the selection's end, or its start when the selection was made backwards", () => {
    expect(caretOffset(3, 9, "forward")).toBe(9);
    expect(caretOffset(3, 9, "none")).toBe(9);
    expect(caretOffset(3, 9, "backward")).toBe(3);
  });
});
