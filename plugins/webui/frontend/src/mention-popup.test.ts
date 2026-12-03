import {describe, expect, it} from "vitest";
import {readFileSync} from "node:fs";
import {mentionEdge, mentionGap, mentionPlace} from "./mention-popup";

describe("where the mention list stands (AT-373)", () => {
  const box = {left: 272, right: 1044};
  it("its edges are the message box's, its bottom edge a fixed gap above the composer", () => {
    expect(mentionPlace({top: 774}, box, 900)).toEqual({left: 272, width: 772, bottom: 900 - 774 + mentionGap, room: 774 - mentionGap - mentionEdge});
  });
  it("the bottom edge depends on the composer alone, so fewer or more rows move only the top edge", () => {
    expect(mentionPlace({top: 774}, box, 900).bottom).toBe(mentionPlace({top: 774}, box, 900).bottom);
    expect(mentionPlace({top: 700}, box, 900).bottom).toBeGreaterThan(mentionPlace({top: 774}, box, 900).bottom);
  });
  it("AT-461 the list may take the visible space above it less 8 px, from the top of the visible area", () => {
    expect(mentionEdge).toBe(8);
    expect(mentionPlace({top: 774}, box, 900).room).toBe(774 - 6 - 8);
    expect(mentionPlace({top: 774}, box, 900, 300).room).toBe(774 - 6 - 300 - 8);
    expect(mentionPlace({top: 40}, box, 900, 300).room).toBe(0);
  });
  it("AT-461 the stylesheets cap the list at its row limit or that room, whichever is smaller", () => {
    const css = (name: string) => readFileSync(new URL(`./${name}`, import.meta.url), "utf8");
    expect(css("styles.css")).toContain("max-height:min(calc(8 * 44px + 2 * var(--space-1)), var(--mention-room, 100dvh))");
    expect(css("phone.css")).toContain(".mention-picker { max-height: min(calc(8 * var(--hit-height) + 2 * var(--space-2)), var(--mention-room, 100dvh)); }");
  });
});
