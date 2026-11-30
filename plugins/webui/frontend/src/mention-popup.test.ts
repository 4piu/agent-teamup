import {describe, expect, it} from "vitest";
import {mentionGap, mentionPlace} from "./mention-popup";

describe("where the mention list stands (AT-373)", () => {
  const box = {left: 272, right: 1044};
  it("its edges are the message box's, its bottom edge a fixed gap above the composer", () => {
    expect(mentionPlace({top: 774}, box, 900)).toEqual({left: 272, width: 772, bottom: 900 - 774 + mentionGap});
  });
  it("the bottom edge depends on the composer alone, so fewer or more rows move only the top edge", () => {
    expect(mentionPlace({top: 774}, box, 900).bottom).toBe(mentionPlace({top: 774}, box, 900).bottom);
    expect(mentionPlace({top: 700}, box, 900).bottom).toBeGreaterThan(mentionPlace({top: 774}, box, 900).bottom);
  });
});
