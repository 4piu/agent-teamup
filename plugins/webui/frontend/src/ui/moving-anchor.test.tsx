// @vitest-environment jsdom
import {act, useLayoutEffect} from "react";
import {createRoot} from "react-dom/client";
import {expect, it, vi} from "vitest";
import {useMovingAnchor} from "./moving-anchor";

it("follows the ancestor's entry motion through its resting frame and stops on close", async () => {
  (globalThis as {IS_REACT_ACT_ENVIRONMENT?: boolean}).IS_REACT_ACT_ENVIRONMENT = true;
  const host = document.createElement("div"), container = document.createElement("div"), anchor = document.createElement("button");
  document.body.append(host, container); container.append(anchor);
  let x = 300, running = true, serial = 0;
  anchor.getBoundingClientRect = () => new DOMRect(x, 20, 44, 44);
  container.getAnimations = () => running ? [{playState: "running", pending: false} as Animation] : [];
  const frames = new Map<number, FrameRequestCallback>();
  vi.stubGlobal("requestAnimationFrame", (run: FrameRequestCallback) => {frames.set(++serial, run); return serial;});
  vi.stubGlobal("cancelAnimationFrame", (id: number) => frames.delete(id));
  const positions: number[] = [];
  function Probe({open}: {open: boolean}) {
    const target = useMovingAnchor(anchor, open);
    useLayoutEffect(() => {positions.push(target!.getBoundingClientRect().x);}, [target]);
    return null;
  }
  const root = createRoot(host);
  const frame = async () => {await act(async () => {const batch = [...frames.values()]; frames.clear(); for (const run of batch) run(0);});};
  try {
    await act(async () => root.render(<Probe open/>));
    expect(positions.at(-1)).toBe(300);
    x = 180; await frame(); expect(positions.at(-1)).toBe(180);
    x = 80; running = false; await frame(); expect(positions.at(-1)).toBe(80);
    expect(frames.size).toBe(0);
    running = true;
    await act(async () => root.render(<Probe open={false}/>));
    await act(async () => root.render(<Probe open/>));
    expect(frames.size).toBe(1);
    await act(async () => root.render(<Probe open={false}/>));
    expect(frames.size).toBe(0);
  } finally {
    await act(async () => root.unmount()); host.remove(); container.remove(); vi.unstubAllGlobals();
    delete (globalThis as {IS_REACT_ACT_ENVIRONMENT?: boolean}).IS_REACT_ACT_ENVIRONMENT;
  }
});
