// @vitest-environment jsdom
import {act} from "react";
import {createRoot, type Root} from "react-dom/client";
import {afterEach, beforeEach, expect, it, vi} from "vitest";
import {PaneNotes} from "./pane-notes";
(globalThis as {IS_REACT_ACT_ENVIRONMENT?: boolean}).IS_REACT_ACT_ENVIRONMENT = true;

// AT-437: the overlay's height is carried on the pane so the list clears it and Jump to latest sits above it. The pinning of a reader at the bottom is the conversation scroll hook's, measured in the browser.
let host: HTMLDivElement, root: Root;
beforeEach(() => { host = document.createElement("div"); host.className = "message-pane"; document.body.append(host); root = createRoot(host); });
afterEach(async () => { await act(async () => root.unmount()); host.remove(); vi.unstubAllGlobals(); });
it("sets the overlay's height on the pane while it shows and removes it with it", async () => {
  vi.spyOn(HTMLElement.prototype, "getBoundingClientRect").mockReturnValue({height: 72} as DOMRect);
  await act(async () => root.render(<PaneNotes><p>one</p></PaneNotes>));
  expect(host.style.getPropertyValue("--pane-notes-height")).toBe("72px");
  await act(async () => root.render(<></>));
  expect(host.style.getPropertyValue("--pane-notes-height")).toBe("");
});
