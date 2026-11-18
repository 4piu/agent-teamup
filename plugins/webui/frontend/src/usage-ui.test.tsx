// @vitest-environment jsdom
import {act} from "react";
import {createRoot} from "react-dom/client";
import {expect, it, vi} from "vitest";
import {UsageMeter} from "./usage-ui";
import type {UsageLine} from "./usage-summary";

it("F-1 touch toggles the pinned gauge after a live update, while outside touch still dismisses", async () => {
  vi.stubGlobal("matchMedia", (query: string) => ({matches: query === "(hover: none)", addEventListener() {}, removeEventListener() {}}));
  const host = document.createElement("div"), root = createRoot(host);
  document.body.append(host);
  const line = (percent: number): UsageLine => ({key: "claude:weekly", app: "Claude", window: "weekly", text: `Claude weekly ${percent}%`, percent, fresh: true, warn: false, observedAt: "2026-11-18T12:00:00Z", resetsAt: null, noticeTitle: ""});
  const tap = async (target: Element) => {
    for (const type of ["pointerdown", "touchstart", "pointerup", "touchend", "mousedown", "mouseup", "click"]) {
      const event = new MouseEvent(type, {bubbles: true, cancelable: true, button: 0, detail: 1});
      Object.assign(event, {pointerType: "touch", touches: type === "touchstart" ? [{clientX: 1, clientY: 1}] : []});
      await act(async () => {target.dispatchEvent(event);});
    }
  };
  try {
    await act(async () => root.render(<UsageMeter lines={[line(42)]}/>));
    const gauge = host.querySelector("button")!;
    await tap(gauge);
    const meter = document.querySelector('[role="meter"]');
    expect(meter).not.toBeNull();
    await act(async () => root.render(<UsageMeter lines={[line(67)]}/>));
    expect(document.querySelector('[role="meter"]')).toBe(meter);
    expect(meter?.getAttribute("aria-valuenow")).toBe("67");
    expect(gauge.getAttribute("aria-label")).toBe("Usage: 67% highest");
    await tap(gauge.querySelector("svg")!);
    expect(document.querySelector(".usage-popover")).toBeNull();
    expect(gauge.getAttribute("aria-expanded")).toBe("false");
    await tap(gauge);
    expect(document.querySelector(".usage-popover")).not.toBeNull();
    await tap(document.body);
    expect(document.querySelector(".usage-popover")).toBeNull();
  } finally {
    act(() => root.unmount());host.remove();vi.unstubAllGlobals();
  }
});
