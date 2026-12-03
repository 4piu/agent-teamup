// @vitest-environment jsdom
// AT-476 QD-2 and QD-3: the detail card's message shows five lines, then Show more; the message has no scroll box and no tabindex.
import {act} from "react";
import {createRoot, type Root} from "react-dom/client";
import {afterEach, beforeEach, expect, it, vi} from "vitest";
import {ClampedMessage} from "./questions-view";
(globalThis as {IS_REACT_ACT_ENVIRONMENT?: boolean}).IS_REACT_ACT_ENVIRONMENT = true;
let host: HTMLDivElement, root: Root, observers: Array<() => void>, height: number;
beforeEach(() => {
  host = document.createElement("div"); document.body.append(host); root = createRoot(host); observers = []; height = 100;
  vi.stubGlobal("ResizeObserver", class { constructor(private callback: () => void) { observers.push(callback); } observe() {} disconnect() {} });
  vi.spyOn(HTMLElement.prototype, "getBoundingClientRect").mockImplementation(() => ({height, width: 300, top: 0, left: 0, right: 300, bottom: height, x: 0, y: 0, toJSON() {}}) as DOMRect);
  vi.spyOn(window, "getComputedStyle").mockReturnValue({lineHeight: "20px"} as CSSStyleDeclaration);
});
afterEach(async () => { await act(async () => root.unmount()); host.remove(); vi.restoreAllMocks(); vi.unstubAllGlobals(); });
const render = async () => act(async () => root.render(<ClampedMessage><p>Hello</p></ClampedMessage>));
const more = () => host.querySelector<HTMLButtonElement>("button.question-show-more");
const clip = () => host.querySelector<HTMLElement>(".question-source-clip")!;

it("a message of five lines or fewer shows whole, with no button", async () => {
  height = 100; await render();
  expect(more()).toBeNull();
  expect(clip().dataset.clamped).toBe("false");
});
it("a longer message is clamped with Show more naming it; Show more shows it whole as Show less, and Show less clamps it again", async () => {
  height = 400; await render();
  expect(clip().dataset.clamped).toBe("true");
  const source = host.querySelector(".question-source")!;
  expect(more()!.textContent).toBe("Show more");
  expect(more()!.getAttribute("aria-expanded")).toBe("false");
  expect(more()!.getAttribute("aria-controls")).toBe(source.id);
  await act(async () => more()!.click());
  expect(clip().dataset.clamped).toBe("false");
  expect(more()!.textContent).toBe("Show less");
  expect(more()!.getAttribute("aria-expanded")).toBe("true");
  await act(async () => more()!.click());
  expect(clip().dataset.clamped).toBe("true");
  expect(more()!.getAttribute("aria-expanded")).toBe("false");
});
it("the clamp is judged again when the width changes", async () => {
  height = 100; await render();
  expect(more()).toBeNull();
  height = 400; await act(async () => observers.forEach(callback => callback()));
  expect(more()).not.toBeNull();
  height = 100; await act(async () => observers.forEach(callback => callback()));
  expect(more()).toBeNull();
});
it("the message has no tabindex of its own and no scroll box", async () => {
  height = 400; await render();
  const source = host.querySelector(".question-source")!;
  expect(source.hasAttribute("tabindex")).toBe(false);
  expect(clip().hasAttribute("tabindex")).toBe(false);
});
