// @vitest-environment jsdom
import {describe, expect, it} from "vitest";
import {caretOffset, createTextMirror, oneOrdinaryCharacter, scrollToShow} from "./caret-view";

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

// AT-448: the hidden copy that tells the box when its line count changed, without a forced layout per key.
describe("createTextMirror", () => {
  it("writes the text and a marker, copies the width and typography, and goes away with the box", () => {
    const box = document.createElement("textarea");
    box.style.fontSize = "17px"; box.style.paddingTop = "6px";
    Object.defineProperty(box, "clientWidth", {value: 300});
    document.body.append(box);
    const mirror = createTextMirror(box);
    expect(mirror.node.isConnected).toBe(true);
    expect(mirror.node.getAttribute("aria-hidden")).toBe("true");
    box.value = "one\ntwo\n";
    mirror.setText(); mirror.sync();
    expect(mirror.node.textContent).toBe("one\ntwo\n\u200b");
    expect(mirror.node.style.width).toBe("300px");
    expect(mirror.node.style.fontSize).toBe("17px");
    expect(mirror.node.style.paddingTop).toBe("6px");
    expect(mirror.node.style.whiteSpace).toBe("pre-wrap");
    mirror.dispose();
    expect(mirror.node.isConnected).toBe(false);
    box.remove();
  });
  it("has no marker after a space, which the box lets hang at a line's end, and one after a line break", () => {
    const box = document.createElement("textarea");
    const mirror = createTextMirror(box);
    box.value = "word ";
    mirror.setText();
    expect(mirror.node.textContent).toBe("word ");
    box.value = "word\n";
    mirror.setText();
    expect(mirror.node.textContent).toBe("word\n\u200b");
    mirror.dispose();
  });
  it("reads nothing about size when the text changes", () => {
    const box = document.createElement("textarea");
    const reads: string[] = [];
    for (const key of ["clientWidth", "clientHeight", "scrollHeight", "offsetHeight"]) Object.defineProperty(box, key, {get() { reads.push(key); return 100; }});
    const mirror = createTextMirror(box);
    reads.length = 0;
    box.value = "a longer text now";
    mirror.setText();
    expect(reads).toEqual([]);
    mirror.dispose();
  });
});

// AT-448: which edits leave the caret on its line, so they are followed by the caret copy's height and not by a layout of their own.
describe("oneOrdinaryCharacter", () => {
  it("accepts one character typed or deleted at the caret", () => {
    expect(oneOrdinaryCharacter("ab", "abc", 3, true)).toBe(true);
    expect(oneOrdinaryCharacter("ac", "abc", 2, true)).toBe(true);
    expect(oneOrdinaryCharacter("abc", "ab", 2, true)).toBe(true);
    expect(oneOrdinaryCharacter("abc", "ac", 1, true)).toBe(true);
  });
  it("refuses a line break, however it came or went", () => {
    expect(oneOrdinaryCharacter("ab", "ab\n", 3, true)).toBe(false);
    expect(oneOrdinaryCharacter("a\nb", "ab", 1, true)).toBe(false);
  });
  it("refuses a paste, a replacement of the same length and a selection", () => {
    expect(oneOrdinaryCharacter("ab", "abcd", 4, true)).toBe(false);
    expect(oneOrdinaryCharacter("abc", "abd", 3, true)).toBe(false);
    expect(oneOrdinaryCharacter("ab", "abc", 3, false)).toBe(false);
  });
  it("refuses an edit that is not at the caret", () => {
    expect(oneOrdinaryCharacter("ab", "xab", 3, true)).toBe(false);
  });
});
