// @vitest-environment jsdom
import {afterEach, describe, expect, it} from "vitest";
import {openModalSelector} from "./modal";
import {overlayOpen} from "../mark-read";

// AT-364, MO-2: a dialog or sheet that has started to close is no longer an open modal, though it keeps `open` until its motion ends.
afterEach(() => { document.body.innerHTML = ""; });
const part = (slot: "dialog-content" | "sheet-content", attrs: string) => { document.body.innerHTML = `<main></main><dialog data-slot="${slot}" ${attrs}></dialog>`; };

describe.each(["dialog-content", "sheet-content"] as const)("%s", (slot) => {
  it("is an open modal while it is open", () => {
    part(slot, "open data-open");
    expect(document.querySelector(openModalSelector)).not.toBeNull();
    expect(overlayOpen()).toBe(true);
  });
  it("is not once it has started to close (still on the page with `open`, `data-open` gone)", () => {
    part(slot, "open data-closed data-ending-style");
    expect(document.querySelector(openModalSelector)).toBeNull();
    expect(overlayOpen()).toBe(false);
  });
  it("is not when it is closed", () => {
    part(slot, "hidden");
    expect(document.querySelector(openModalSelector)).toBeNull();
  });
});
