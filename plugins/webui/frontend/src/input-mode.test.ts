// @vitest-environment jsdom
import {afterEach, describe, expect, it} from "vitest";
import {installInputMode} from "./input-mode";

describe("input mode (RINGFIT FR-2)", () => {
  afterEach(() => document.documentElement.removeAttribute("data-input"));
  it("follows the last key press or pointer down, ignoring bare modifiers", () => {
    const stop = installInputMode(document);
    expect(document.documentElement.getAttribute("data-input")).toBe("pointer");
    document.body.dispatchEvent(new KeyboardEvent("keydown", {key: "Shift", bubbles: true}));
    expect(document.documentElement.getAttribute("data-input")).toBe("pointer");
    document.body.dispatchEvent(new KeyboardEvent("keydown", {key: "Tab", bubbles: true}));
    expect(document.documentElement.getAttribute("data-input")).toBe("keyboard");
    document.body.dispatchEvent(new Event("pointerdown", {bubbles: true}));
    expect(document.documentElement.getAttribute("data-input")).toBe("pointer");
    stop();
    document.body.dispatchEvent(new KeyboardEvent("keydown", {key: "a", bubbles: true}));
    expect(document.documentElement.getAttribute("data-input")).toBe("pointer");
  });
});
