// @vitest-environment jsdom
import {act} from "react";
import {createRoot} from "react-dom/client";
import {afterEach, describe, expect, it, vi} from "vitest";
import {PanelResizer} from "./resizer";

afterEach(() => { document.body.replaceChildren(); });

async function mount(panel: "channels" | "roster", width: number) {
  (globalThis as {IS_REACT_ACT_ENVIRONMENT?: boolean}).IS_REACT_ACT_ENVIRONMENT = true;
  const onResize = vi.fn();
  const host = document.createElement("div"); document.body.append(host);
  await act(async () => createRoot(host).render(<div className="app-shell"><PanelResizer panel={panel} label="Resize" width={width} onResize={onResize} /></div>));
  const handle = host.querySelector<HTMLElement>("[role=separator]")!;
  const shell = host.querySelector<HTMLElement>(".app-shell")!;
  const fire = (type: string, x: number) => act(async () => { handle.dispatchEvent(new MouseEvent(type, {bubbles: true, cancelable: true, clientX: x})); });
  return {onResize, handle, shell, fire};
}

describe("SE-4 a divider drag", () => {
  it("follows the pointer on the shell and the handle, and saves the width once, at release", async () => {
    const {onResize, handle, shell, fire} = await mount("channels", 256);
    await fire("pointerdown", 100);
    await fire("pointermove", 130); await fire("pointermove", 160);
    expect(onResize).not.toHaveBeenCalled();
    expect(shell.style.getPropertyValue("--channels-w")).toBe("316px");
    expect(handle.getAttribute("aria-valuenow")).toBe("316");
    await fire("pointerup", 160);
    expect(onResize).toHaveBeenCalledTimes(1);
    expect(onResize).toHaveBeenCalledWith(316);
    await fire("pointermove", 400);
    expect(onResize).toHaveBeenCalledTimes(1);
  });
  it("keeps the width inside its bounds, the roster handle widening leftwards", async () => {
    const {onResize, handle, shell, fire} = await mount("roster", 380);
    await fire("pointerdown", 500);
    await fire("pointermove", 100);
    expect(shell.style.getPropertyValue("--roster-w")).toBe("560px");
    expect(handle.getAttribute("aria-valuenow")).toBe("560");
    await fire("pointerup", 100);
    expect(onResize).toHaveBeenCalledWith(560);
  });
  it("saves the width on a cancel too, and nothing when the handle never moved", async () => {
    const first = await mount("channels", 256);
    await first.fire("pointerdown", 100); await first.fire("pointermove", 120); await first.fire("pointercancel", 120);
    expect(first.onResize).toHaveBeenCalledWith(276);
    const second = await mount("channels", 256);
    await second.fire("pointerdown", 100); await second.fire("pointerup", 100);
    expect(second.onResize).not.toHaveBeenCalled();
  });
  it("saves at once for the arrow keys, Home and End", async () => {
    const {onResize, handle} = await mount("channels", 256);
    await act(async () => { handle.dispatchEvent(new KeyboardEvent("keydown", {key: "ArrowRight", bubbles: true, cancelable: true})); });
    await act(async () => { handle.dispatchEvent(new KeyboardEvent("keydown", {key: "End", bubbles: true, cancelable: true})); });
    expect(onResize.mock.calls).toEqual([[272], [480]]);
  });
});
