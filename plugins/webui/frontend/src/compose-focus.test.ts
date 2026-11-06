// @vitest-environment jsdom
import {afterEach, describe, expect, it} from "vitest";
import {refocusAfterSend} from "./compose-focus";

// SENDFOCUS A-4: the send handler's focus decision (F-1).
const page = () => {
  document.body.innerHTML = `<main><button id="list">row</button></main><form id="form" tabindex="-1"><textarea id="text"></textarea><button id="send">Send</button></form>`;
  return document.getElementById("form") as HTMLElement;
};
afterEach(() => { document.body.innerHTML = ""; });

describe("focus after the answer to a Send", () => {
  it.each(["text", "send"])("returns to the text box from %s", (id) => {
    const form = page(); document.getElementById(id)!.focus();
    expect(refocusAfterSend(form, document, true)).toBe(true);
  });
  it("returns to the text box when focus was lent to the form", () => {
    const form = page(); form.focus();
    expect(refocusAfterSend(form, document, true)).toBe(true);
  });
  it("returns to the text box when focus fell to the page", () => {
    const form = page(); (document.activeElement as HTMLElement | null)?.blur();
    expect(refocusAfterSend(form, document, true)).toBe(true);
  });
  it("leaves focus the person moved outside the composer", () => {
    const form = page(); document.getElementById("list")!.focus();
    expect(refocusAfterSend(form, document, true)).toBe(false);
  });
  it("does nothing when focus was not in the composer at Send", () => {
    const form = page(); form.focus();
    expect(refocusAfterSend(form, document, false)).toBe(false);
  });
});
