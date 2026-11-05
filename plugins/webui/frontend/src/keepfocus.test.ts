import {describe, expect, it} from "vitest";
import {jumpToLatestShown} from "./conversation-scroll";

// KEEPFOCUS K-1 (A-3): the Jump to latest show rule with and without focus.
describe("Jump to latest while it has focus (K-1)", () => {
  it("follows the show condition when it has no focus", () => {
    expect(jumpToLatestShown(true, false)).toBe(true);
    expect(jumpToLatestShown(false, false)).toBe(false);
  });
  it("stays when the condition ends under focus, and leaves when focus leaves", () => {
    let focused = false;
    const steps: boolean[] = [];
    steps.push(jumpToLatestShown(true, focused));  // shown
    focused = true;                                 // Tab onto it
    steps.push(jumpToLatestShown(false, focused)); // reader reaches the bottom: stays
    focused = false;                                // next Tab moves on
    steps.push(jumpToLatestShown(false, focused)); // gone
    expect(steps).toEqual([true, true, false]);
  });
  it("goes on showing when the condition restarts before focus leaves, and after refocus", () => {
    expect(jumpToLatestShown(true, true)).toBe(true);
    expect(jumpToLatestShown(false, true)).toBe(true);
    expect(jumpToLatestShown(true, true)).toBe(true);
    expect(jumpToLatestShown(true, false)).toBe(true);
  });
});
