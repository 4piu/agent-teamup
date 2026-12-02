// @vitest-environment jsdom
import {act} from "react";
import {createRoot, type Root} from "react-dom/client";
import {afterEach, beforeEach, expect, it, vi} from "vitest";
import {PaneNotes} from "./pane-notes";
(globalThis as {IS_REACT_ACT_ENVIRONMENT?: boolean}).IS_REACT_ACT_ENVIRONMENT = true;

// AT-437: the overlay's height is carried on the pane so the list clears it and Jump to latest sits above it.
let host: HTMLDivElement, root: Root;
beforeEach(() => { host = document.createElement("div"); host.className = "message-pane"; document.body.append(host); root = createRoot(host); });
afterEach(async () => { await act(async () => root.unmount()); host.remove(); vi.unstubAllGlobals(); });
const scroller = () => host.querySelector<HTMLElement>(".messages-region")!;
const Pane = ({notes}: {notes: boolean}) => <><section className="messages-region" />{notes && <PaneNotes><p>one</p></PaneNotes>}</>;
const size = (el: HTMLElement, scrollHeight: number, clientHeight: number) => { Object.defineProperty(el, "scrollHeight", {configurable: true, get: () => scrollHeight}); Object.defineProperty(el, "clientHeight", {configurable: true, get: () => clientHeight}); };

it("sets the overlay's height on the pane while it shows and removes it with it", async () => {
  vi.spyOn(HTMLElement.prototype, "getBoundingClientRect").mockReturnValue({height: 72} as DOMRect);
  await act(async () => root.render(<PaneNotes><p>one</p></PaneNotes>));
  expect(host.style.getPropertyValue("--pane-notes-height")).toBe("72px");
  await act(async () => root.render(<></>));
  expect(host.style.getPropertyValue("--pane-notes-height")).toBe("");
});
it("keeps a reader who is at the bottom at the bottom when the overlay appears and goes", async () => {
  vi.spyOn(HTMLElement.prototype, "getBoundingClientRect").mockReturnValue({height: 36} as DOMRect);
  await act(async () => root.render(<Pane notes={false} />));
  const list = scroller(); size(list, 1000, 400); list.scrollTop = 599; // a pixel short of the foot counts as the foot
  await act(async () => root.render(<Pane notes />));
  expect(list.scrollTop).toBe(1000);
  size(list, 1036, 400); list.scrollTop = 636;
  await act(async () => root.render(<Pane notes={false} />));
  expect(list.scrollTop).toBe(1036);
});
it("leaves a reader who has scrolled up where they are", async () => {
  vi.spyOn(HTMLElement.prototype, "getBoundingClientRect").mockReturnValue({height: 36} as DOMRect);
  await act(async () => root.render(<Pane notes={false} />));
  const list = scroller(); size(list, 1000, 400); list.scrollTop = 100;
  await act(async () => root.render(<Pane notes />));
  expect(list.scrollTop).toBe(100);
});
