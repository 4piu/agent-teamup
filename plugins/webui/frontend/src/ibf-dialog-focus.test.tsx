// @vitest-environment jsdom
import {act} from "react";
import {createRoot} from "react-dom/client";
import {expect, it, vi} from "vitest";
import {Dialog} from "./ui/dialog";

it("IBF M-020 / P-8 opens on header Close when Reload precedes it", async () => {
  (globalThis as {IS_REACT_ACT_ENVIRONMENT?: boolean}).IS_REACT_ACT_ENVIRONMENT = true;
  // Model native showModal choosing the first eligible control. The component
  // must explicitly select the contracted Close after entering the top layer.
  const originalShow = Object.getOwnPropertyDescriptor(HTMLDialogElement.prototype, "showModal");
  const originalClose = Object.getOwnPropertyDescriptor(HTMLDialogElement.prototype, "close");
  Object.defineProperty(HTMLDialogElement.prototype, "showModal", {configurable: true, value: function (this: HTMLDialogElement) {
    this.open = true;
    this.querySelector<HTMLElement>("button")?.focus();
  }});
  Object.defineProperty(HTMLDialogElement.prototype, "close", {configurable: true, value: function (this: HTMLDialogElement) { this.open = false; }});
  vi.stubGlobal("requestAnimationFrame", () => 0);
  const host = document.createElement("div");
  document.body.append(host);
  const root = createRoot(host);
  try {
    await act(async () => root.render(<Dialog title="Settings" onClose={() => {}} headerActions={<button>Reload</button>}>
      <input aria-label="A setting" />
    </Dialog>));
    expect(document.activeElement).toBe(document.querySelector('dialog header button[aria-label="Close"]'));
  } finally {
    await act(async () => root.unmount());
    host.remove();
    if (originalShow) Object.defineProperty(HTMLDialogElement.prototype, "showModal", originalShow);
    else Reflect.deleteProperty(HTMLDialogElement.prototype, "showModal");
    if (originalClose) Object.defineProperty(HTMLDialogElement.prototype, "close", originalClose);
    else Reflect.deleteProperty(HTMLDialogElement.prototype, "close");
    vi.unstubAllGlobals();
  }
});
