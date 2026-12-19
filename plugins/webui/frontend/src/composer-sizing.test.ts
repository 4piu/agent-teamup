import {describe, expect, it} from "vitest";
import {copyHeightNeedsMeasure, trackComposerText, type ComposerSizing} from "./composer-sizing";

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

describe("measuring the box from its hidden copy's height", () => {
  it("the first report is only a baseline while the text is the one the box was sized for", () => {
    expect(copyHeightNeedsMeasure(undefined, 168, "same", "same")).toBe(false);
  });
  it("the first report measures when a kept draft was restored after the box was sized", () => {
    expect(copyHeightNeedsMeasure(undefined, 168, "line\nline\nline", "")).toBe(true);
  });
  it("later reports measure only when the height changed", () => {
    expect(copyHeightNeedsMeasure(40, 40, "a", "")).toBe(false);
    expect(copyHeightNeedsMeasure(40, 168, "a\nb\nc", "")).toBe(true);
  });
});
