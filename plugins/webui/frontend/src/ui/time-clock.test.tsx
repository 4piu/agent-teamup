// @vitest-environment jsdom
import {act, memo} from "react";
import {createRoot, type Root} from "react-dom/client";
import {afterEach, beforeEach, describe, expect, it, vi} from "vitest";
import {Time} from "./time";

// AT-399: a row that skips renders while nothing it shows changes must still show "1 min" a minute after "now".
let root: Root, host: HTMLElement;
beforeEach(() => {
  (globalThis as {IS_REACT_ACT_ENVIRONMENT?: boolean}).IS_REACT_ACT_ENVIRONMENT = true;
  vi.useFakeTimers();
  vi.setSystemTime(new Date("2026-11-30T12:00:00Z"));
  host = document.createElement("div"); document.body.append(host); root = createRoot(host);
});
afterEach(async () => { await act(async () => root.unmount()); host.remove(); vi.useRealTimers(); });

describe("a visible time", () => {
  it("moves on by itself inside a row that does not render again", async () => {
    let renders = 0;
    const Row = memo(function Row({at}: {at: string}) { renders++; return <p>sent <Time value={at} timeZone="UTC" locale="en-GB" /></p>; });
    const at = "2026-11-30T12:00:00Z";
    await act(async () => root.render(<Row at={at} />));
    expect(host.querySelector("time")!.textContent).toBe("now");
    await act(async () => { vi.advanceTimersByTime(61_000); });
    expect(host.querySelector("time")!.textContent).toBe("1 min");
    await act(async () => { vi.advanceTimersByTime(2 * 60 * 60_000); });
    expect(host.querySelector("time")!.textContent).toBe("12:00");
    expect(renders, "the row itself rendered once").toBe(1);
  });
  it("renders no time whose text did not change, and keeps no clock without a time on the page", async () => {
    let renders = 0;
    const Counted = ({at}: {at: string}) => { renders++; return <Time value={at} timeZone="UTC" locale="en-GB" />; };
    await act(async () => root.render(<Counted at="2026-11-30T09:00:00Z" />));
    const first = renders;
    await act(async () => { vi.advanceTimersByTime(10 * 60_000); });
    expect(renders, "a time that reads 09:00 does not render on each tick").toBe(first);
    expect(vi.getTimerCount()).toBe(1);
    await act(async () => root.render(<p>none</p>));
    expect(vi.getTimerCount()).toBe(0);
  });
});
