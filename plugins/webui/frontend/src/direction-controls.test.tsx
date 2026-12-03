// @vitest-environment jsdom
import {act} from "react";
import {createRoot} from "react-dom/client";
import {afterEach, expect, it, vi} from "vitest";
import {inlineScrollEdges, tabIndexForKey} from "./inline-direction";
import {applyLanguage, resetLanguageForTest} from "./language-runtime";
import {PanelResizer} from "./resizer";
import {Button, Popover} from "./ui";

const arabic = () => applyLanguage("ar", [], async () => new Response("{}"));
afterEach(() => resetLanguageForTest());

it("uses reading order for horizontal keys and for the edges of an RTL strip", () => {
  expect(tabIndexForKey("ArrowLeft", 1, 6, "rtl")).toBe(2);
  expect(tabIndexForKey("ArrowRight", 0, 6, "rtl")).toBe(5);
  expect(tabIndexForKey("Home", 3, 6, "rtl")).toBe(0);
  expect(tabIndexForKey("End", 3, 6, "rtl")).toBe(5);
  const strip = document.createElement("div");
  Object.defineProperties(strip, {clientWidth: {value: 100}, scrollWidth: {value: 220}});
  expect(inlineScrollEdges(strip, "rtl")).toEqual({before: false, after: true});
  strip.scrollLeft = -120;
  expect(inlineScrollEdges(strip, "rtl")).toEqual({before: true, after: false});
});

it("widens each RTL panel toward the conversation with keys and pointer", async () => {
  const host = document.createElement("div");
  host.className = "app-shell";
  document.body.append(host);
  const root = createRoot(host);
  const channels = vi.fn(), roster = vi.fn();
  try {
    await act(async () => {
      await arabic();
      root.render(<><PanelResizer panel="channels" label="Channels" width={240} onResize={channels} /><PanelResizer panel="roster" label="Members" width={350} onResize={roster} /></>);
    });
    const [channelHandle, memberHandle] = host.querySelectorAll<HTMLElement>("[role=separator]");
    act(() => {
      channelHandle.dispatchEvent(new KeyboardEvent("keydown", {key: "ArrowLeft", bubbles: true}));
      memberHandle.dispatchEvent(new KeyboardEvent("keydown", {key: "ArrowRight", bubbles: true}));
    });
    expect(channels).toHaveBeenLastCalledWith(256);
    expect(roster).toHaveBeenLastCalledWith(366);
    for (const [handle, target, save, expected] of [[channelHandle, 60, channels, 280], [memberHandle, 140, roster, 390]] as const) {
      save.mockClear();
      act(() => {
        handle.dispatchEvent(new MouseEvent("pointerdown", {bubbles: true, clientX: 100}));
        handle.dispatchEvent(new MouseEvent("pointermove", {bubbles: true, clientX: target}));
      });
      expect(handle.getAttribute("aria-valuenow")).toBe(String(expected));
      expect(save).not.toHaveBeenCalled();
      act(() => { handle.dispatchEvent(new MouseEvent("pointerup", {bubbles: true, clientX: target})); });
      expect(save).toHaveBeenCalledExactlyOnceWith(expected);
    }
  } finally {
    await act(async () => root.unmount());
    host.remove();
  }
});

it("closes an open popover at the direction switch while retaining the page node", async () => {
  const host = document.createElement("div");
  document.body.append(host);
  const root = createRoot(host);
  const close = vi.fn();
  try {
    await act(async () => root.render(<main><Popover open label="Details" trigger={<Button>Open</Button>} onOpenChange={close}>Details</Popover></main>));
    const page = host.firstElementChild;
    expect(host.querySelector("button")?.getAttribute("aria-expanded")).toBe("true");
    await act(async () => { await arabic(); });
    expect(close).toHaveBeenCalledExactlyOnceWith(false);
    expect(host.firstElementChild).toBe(page);
  } finally {
    await act(async () => root.unmount());
    host.remove();
  }
});
