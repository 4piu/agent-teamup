// @vitest-environment jsdom
import {act} from "react";
import {createRoot} from "react-dom/client";
import {afterEach, describe, expect, it, vi} from "vitest";
import {ImageViewer} from "./image-viewer";
import {DOUBLE_TAP_MS} from "./viewer-gesture";

(globalThis as {IS_REACT_ACT_ENVIRONMENT?: boolean}).IS_REACT_ACT_ENVIRONMENT = true;
const press = (target: Element, type: string, x: number, y: number) =>
  target.dispatchEvent(Object.assign(new MouseEvent(type, {bubbles: true, button: 0, clientX: x, clientY: y}), {pointerId: 1}));

describe("image viewer backdrop tap (CO-19)", () => {
  afterEach(() => { vi.useRealTimers(); document.body.innerHTML = ""; });
  it("an unavailable image's viewer closes on a still backdrop tap, after one double-tap window", async () => {
    vi.useFakeTimers();
    const close = vi.fn(); const host = document.createElement("div"); document.body.append(host);
    const root = createRoot(host);
    await act(async () => { root.render(<ImageViewer url="/gone.png" name="gone.png" close={close} />); });
    await act(async () => { document.querySelector("img")!.dispatchEvent(new Event("error")); });
    const viewport = document.querySelector(".image-viewport")!;
    expect(viewport.textContent).toContain("File unavailable.");
    await act(async () => { press(viewport, "pointerdown", 5, 5); press(viewport, "pointerup", 5, 5); });
    expect(close).not.toHaveBeenCalled();
    await act(async () => { vi.advanceTimersByTime(DOUBLE_TAP_MS); });
    expect(close).toHaveBeenCalledTimes(1);
    await act(async () => root.unmount());
  });
  it("a viewer that unmounts with a close pending never calls it", async () => {
    vi.useFakeTimers();
    const close = vi.fn(); const host = document.createElement("div"); document.body.append(host);
    const root = createRoot(host);
    await act(async () => { root.render(<ImageViewer url="/gone.png" name="gone.png" close={close} />); });
    await act(async () => { document.querySelector("img")!.dispatchEvent(new Event("error")); });
    const viewport = document.querySelector(".image-viewport")!;
    await act(async () => { press(viewport, "pointerdown", 5, 5); press(viewport, "pointerup", 5, 5); });
    await act(async () => root.unmount());
    await act(async () => { vi.advanceTimersByTime(1000); });
    expect(close).not.toHaveBeenCalled();
  });
});
