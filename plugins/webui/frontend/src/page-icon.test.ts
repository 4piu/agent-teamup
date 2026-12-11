// @vitest-environment jsdom
import {createCanvas} from "@napi-rs/canvas";
import {afterEach, describe, expect, it, vi} from "vitest";
import {accentPresets, accentTokens} from "./accent-presets";
import {channels} from "./color";
import {drawPageIcon, pageIcon, pageIconSize} from "./page-icon";

afterEach(() => vi.restoreAllMocks());

describe("the page icon", () => {
  it.each(accentPresets)("draws the light $id tile and the optional unread dot", preset => {
    const context = createCanvas(pageIconSize, pageIconSize).getContext("2d");
    const pixel = (x: number, y: number) => [...context.getImageData(x, y, 1, 1).data];
    const tile = [...channels(accentTokens(preset, "light")["--primary"]).map(Math.round), 255];
    drawPageIcon(context, preset.id, false);
    expect(pixel(0, 0)).toEqual([0, 0, 0, 0]);
    expect(pixel(5, 32)).toEqual(tile);
    expect(pixel(32, 12)).toEqual([255, 255, 255, 255]);
    expect(pixel(52, 12)).toEqual(tile);

    drawPageIcon(context, preset.id, true);
    expect(pixel(52, 12)).toEqual([229, 56, 59, 255]);
    expect(pixel(52, 0)).toEqual([255, 255, 255, 255]);
  });

  it("updates one link only when the accent or unread presence changes and restores the static icon when leaving", () => {
    document.head.innerHTML = '<link rel="icon" href="./favicon.png"><link rel="apple-touch-icon" href="./apple-touch-icon.png">';
    const link = document.head.querySelector<HTMLLinkElement>('link[rel="icon"]')!;
    const nativeCanvas = createCanvas(pageIconSize, pageIconSize);
    const draw = vi.spyOn(HTMLCanvasElement.prototype, "getContext").mockReturnValue(
      nativeCanvas.getContext("2d") as unknown as CanvasRenderingContext2D
    );
    vi.spyOn(HTMLCanvasElement.prototype, "toDataURL").mockImplementation(() => nativeCanvas.toDataURL("image/png"));
    const update = pageIcon(link);

    update(undefined, 0);
    expect(link.getAttribute("href")).toBe("./favicon.png");
    expect(draw).not.toHaveBeenCalled();

    update("teal");
    const read = link.href;
    expect(read).toMatch(/^data:image\/png;base64,/);
    update("teal", 0);
    expect(link.href).toBe(read);
    expect(draw).toHaveBeenCalledTimes(1);

    update("teal", 1);
    const unread = link.href;
    expect(unread).not.toBe(read);
    update("teal", 2);
    expect(link.href).toBe(unread);
    expect(draw).toHaveBeenCalledTimes(2);

    update("teal", 0);
    expect(link.href).toBe(read);
    update("blue", 0);
    expect(link.href).not.toBe(read);
    expect(draw).toHaveBeenCalledTimes(4);

    for (const preset of accentPresets) {
      update(preset.id, 1);
      expect(document.head.querySelectorAll('link[rel="icon"]')).toHaveLength(1);
      expect(document.head.querySelector('link[rel="icon"]')).toBe(link);
    }

    update(undefined, 1);
    expect(link.getAttribute("href")).toBe("./favicon.png");
    expect(document.head.querySelector('link[rel="apple-touch-icon"]')?.getAttribute("href")).toBe("./apple-touch-icon.png");
    update("teal");
    expect(link.href).toBe(read);
  });
});
