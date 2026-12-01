import {describe, expect, it} from "vitest";
import {trackComposerText, type ComposerSizing} from "./composer-sizing";

const sizing = (height?: number, text?: string): ComposerSizing => ({height: {current: height}, text: {current: text}});

describe("the dragged composer height", () => {
  it("is kept while the draft has text, including after the box was unmounted and returns with it", () => {
    const kept = sizing(160, "draft");
    expect(trackComposerText(kept, "draft")).toBe(false);
    expect(kept.height.current).toBe(160);
  });
  it("is forgotten when the draft was cleared while the box was hidden (first render after returning)", () => {
    const hidden = sizing(160, "draft"); // the last render before the view changed held text; the draft is now empty
    expect(trackComposerText(hidden, "")).toBe(true);
    expect(hidden.height.current).toBeUndefined();
  });
  it("is forgotten when the draft is cleared while the box is shown", () => {
    const shown = sizing(160, "x");
    trackComposerText(shown, "");
    expect(shown.height.current).toBeUndefined();
  });
  it("is not touched by the first render of a box that never held text", () => {
    const first = sizing(undefined, undefined);
    expect(trackComposerText(first, "")).toBe(false);
    const restored = sizing(160, undefined);
    expect(trackComposerText(restored, "restored")).toBe(false);
    expect(restored.height.current).toBe(160);
  });
});
