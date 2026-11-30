// @vitest-environment jsdom
import {act} from "react";
import {createRoot, type Root} from "react-dom/client";
import {afterEach, beforeEach, describe, expect, it, vi} from "vitest";
import {DraftAttachments} from "./attachments";

// AT-399 rule 2: a change of a grid's width, as while a divider is dragged, only recomputes its columns. It does not measure the
// chips again, which would force a layout for every grid on every move.
let root: Root, host: HTMLElement, observers: Array<(entries: Array<{contentRect: {width: number}}>) => void>;
let reads: number, measuring: number;
beforeEach(() => {
  (globalThis as {IS_REACT_ACT_ENVIRONMENT?: boolean}).IS_REACT_ACT_ENVIRONMENT = true;
  observers = []; reads = 0; measuring = 0;
  vi.stubGlobal("ResizeObserver", class { constructor(callback: (entries: Array<{contentRect: {width: number}}>) => void) { observers.push(callback); } observe() {} disconnect() {} });
  vi.stubGlobal("URL", Object.assign(URL, {createObjectURL: () => "blob:x", revokeObjectURL: () => undefined}));
  vi.spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (this: Element) { reads++; return {width: this.tagName === "UL" ? 800 : 220, height: 20, top: 0, left: 0, right: 0, bottom: 0, x: 0, y: 0, toJSON: () => ({})}; });
  const set = Element.prototype.setAttribute;
  vi.spyOn(Element.prototype, "setAttribute").mockImplementation(function (this: Element, name: string, value: string) { if (name === "data-measuring") measuring++; return set.call(this, name, value); });
  vi.spyOn(window, "getComputedStyle").mockImplementation(() => ({columnGap: "8px", fontSize: "16px"}) as unknown as CSSStyleDeclaration);
  host = document.createElement("div"); document.body.append(host); root = createRoot(host);
});
afterEach(async () => { await act(async () => root.unmount()); host.remove(); vi.restoreAllMocks(); vi.unstubAllGlobals(); });

describe("an attachment grid's resize path", () => {
  it("sizes the columns from the reported width and measures nothing more", async () => {
    const files = [new File(["a"], "a.log", {type: "text/plain"}), new File(["b"], "b.log", {type: "text/plain"}), new File(["c"], "c.log", {type: "text/plain"})];
    await act(async () => root.render(<DraftAttachments files={files} setFiles={() => undefined} disabled={false} loading={false} retry={() => undefined} />));
    const grid = host.querySelector<HTMLElement>(".attachment-chips")!;
    expect(grid.style.getPropertyValue("--chip-columns")).toBe("3");
    const mountedMeasuring = measuring, mountedReads = reads;
    expect(mountedMeasuring).toBeGreaterThan(0);
    for (const width of [800, 600, 400, 300, 800]) act(() => { for (const callback of observers) callback([{contentRect: {width}}]); });
    expect(measuring, "no chip was measured again").toBe(mountedMeasuring);
    expect(reads, "no geometry was read").toBe(mountedReads);
    // 800 wide: three 220 px chips; 200 wide: one column, as wide as the row.
    expect(grid.style.getPropertyValue("--chip-columns")).toBe("3");
    act(() => { for (const callback of observers) callback([{contentRect: {width: 200}}]); });
    expect(grid.style.getPropertyValue("--chip-columns")).toBe("1");
    expect(grid.style.getPropertyValue("--chip-width")).toBe("200px");
  });
  it("measures again when the window is resized", async () => {
    const files = [new File(["a"], "a.log", {type: "text/plain"})];
    await act(async () => root.render(<DraftAttachments files={files} setFiles={() => undefined} disabled={false} loading={false} retry={() => undefined} />));
    const before = measuring;
    vi.stubGlobal("requestAnimationFrame", (callback: FrameRequestCallback) => { callback(0); return 1; });
    await act(async () => { window.dispatchEvent(new Event("resize")); });
    expect(measuring).toBeGreaterThan(before);
  });
});
