// @vitest-environment jsdom
import {act} from "react";
import {createRoot, type Root} from "react-dom/client";
import {afterEach, describe, expect, it, vi} from "vitest";
import {ImageViewer} from "./image-viewer";
import {Presence} from "./presence";
import {DOUBLE_TAP_MS, type Point, type View} from "./viewer-gesture";

(globalThis as {IS_REACT_ACT_ENVIRONMENT?: boolean}).IS_REACT_ACT_ENVIRONMENT = true;
const press = (target: Element, type: string, x: number, y: number) =>
  target.dispatchEvent(Object.assign(new MouseEvent(type, {bubbles: true, button: 0, clientX: x, clientY: y}), {pointerId: 1}));

const VIEWPORT_BOX: DOMRect = {
  x: 100, y: 60, left: 100, top: 60, width: 800, height: 600, right: 900, bottom: 660,
  toJSON: () => ({}),
};
const VIEWPORT_CENTRE: Point = {x: VIEWPORT_BOX.left + VIEWPORT_BOX.width / 2, y: VIEWPORT_BOX.top + VIEWPORT_BOX.height / 2};

function readView(image: HTMLElement): View {
  const match = /^translate\((-?[\d.]+)px(?:,\s*(-?[\d.]+)px)?\)\s+scale\((-?[\d.]+)\)$/.exec(image.style.transform);
  if (!match) throw new Error(`Unrecognised image transform: ${image.style.transform}`);
  return {x: Number(match[1]), y: Number(match[2] ?? 0), scale: Number(match[3])};
}

const imageUnder = (view: View, clientX: number, clientY: number): Point => ({
  x: (clientX - VIEWPORT_CENTRE.x - view.x) / view.scale,
  y: (clientY - VIEWPORT_CENTRE.y - view.y) / view.scale,
});

const screenAt = (view: View, point: Point): Point => ({
  x: VIEWPORT_CENTRE.x + view.x + view.scale * point.x,
  y: VIEWPORT_CENTRE.y + view.y + view.scale * point.y,
});

function expectSamePoint(actual: Point, expected: Point, tolerance = 0.5) {
  expect(Math.abs(actual.x - expected.x)).toBeLessThanOrEqual(tolerance);
  expect(Math.abs(actual.y - expected.y)).toBeLessThanOrEqual(tolerance);
}

function gestureEvent(type: "gesturestart" | "gesturechange" | "gestureend", extra: {scale?: number; clientX?: number; clientY?: number} = {}) {
  return Object.assign(new Event(type, {bubbles: true, cancelable: true}), extra);
}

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

describe("image viewer trackpad pinch and wheel zoom (IV-6, IV-7)", () => {
  let activeRoot: Root | undefined;
  afterEach(async () => {
    if (activeRoot) {
      const root = activeRoot;
      activeRoot = undefined;
      await act(async () => root.unmount());
    }
    delete (document.documentElement as unknown as {getAnimations?: unknown}).getAnimations;
    delete document.documentElement.dataset.motion;
    vi.useRealTimers();
    document.body.innerHTML = "";
  });

  async function mountViewer() {
    const close = vi.fn();
    const host = document.createElement("div");
    document.body.append(host);
    activeRoot = createRoot(host);
    await act(async () => { activeRoot!.render(<ImageViewer url="/shot.png" name="shot.png" close={close} />); });
    const viewport = document.querySelector<HTMLElement>(".image-viewport")!;
    viewport.getBoundingClientRect = () => VIEWPORT_BOX;
    viewport.setPointerCapture = vi.fn();
    viewport.releasePointerCapture = vi.fn();
    const image = viewport.querySelector<HTMLImageElement>("img")!;
    const zoomOutput = document.querySelector<HTMLOutputElement>('output[aria-label="Image zoom"]')!;
    return {close, viewport, image, zoomOutput, zoomInButton: document.querySelector<HTMLButtonElement>('button[aria-label="Zoom in"]')!};
  }

  it("A-1: Safari gesturestart/gesturechange zooms around the event point and clamps at 25%–800% (IV-6)", async () => {
    const {viewport, image, zoomOutput, zoomInButton} = await mountViewer();
    await act(async () => { zoomInButton.click(); });
    expect(zoomOutput.textContent).toBe("125%");

    const clientX = 620, clientY = 270;
    const anchor = imageUnder(readView(image), clientX, clientY);

    const start = gestureEvent("gesturestart", {scale: 1, clientX, clientY});
    await act(async () => { viewport.dispatchEvent(start); });
    expect(start.defaultPrevented).toBe(true);

    const double = gestureEvent("gesturechange", {scale: 2, clientX, clientY});
    await act(async () => { viewport.dispatchEvent(double); });
    expect(double.defaultPrevented).toBe(true);
    expect(readView(image).scale).toBeCloseTo(2.5);
    expect(zoomOutput.textContent).toBe("250%");
    expectSamePoint(screenAt(readView(image), anchor), {x: clientX, y: clientY});

    // Scale applies relative to gesturestart scale (1.25 * 1.5 = 1.875), not current.scale.
    const stepBack = gestureEvent("gesturechange", {scale: 1.5, clientX, clientY});
    await act(async () => { viewport.dispatchEvent(stepBack); });
    expect(readView(image).scale).toBeCloseTo(1.875);
    expectSamePoint(screenAt(readView(image), anchor), {x: clientX, y: clientY});

    const clampLow = gestureEvent("gesturechange", {scale: 0.1, clientX, clientY});
    await act(async () => { viewport.dispatchEvent(clampLow); });
    expect(readView(image).scale).toBe(0.25);
    expect(zoomOutput.textContent).toBe("25%");
    expectSamePoint(screenAt(readView(image), anchor), {x: clientX, y: clientY});

    const clampHigh = gestureEvent("gesturechange", {scale: 20, clientX, clientY});
    await act(async () => { viewport.dispatchEvent(clampHigh); });
    expect(readView(image).scale).toBe(8);
    expect(zoomOutput.textContent).toBe("800%");
    expectSamePoint(screenAt(readView(image), anchor), {x: clientX, y: clientY});

    const end = gestureEvent("gestureend", {scale: 20, clientX, clientY});
    await act(async () => { viewport.dispatchEvent(end); });
    expect(end.defaultPrevented).toBe(true);

    // After gestureend, stray gesturechange does nothing without a new gesturestart.
    await act(async () => { viewport.dispatchEvent(gestureEvent("gesturechange", {scale: 0.5, clientX, clientY})); });
    expect(readView(image).scale).toBe(8);
  });

  it("does not count wheel events as zoom during an active Safari gesture (IV-6)", async () => {
    const {viewport, image} = await mountViewer();
    const clientX = 620, clientY = 270;

    await act(async () => { viewport.dispatchEvent(gestureEvent("gesturestart", {scale: 1, clientX, clientY})); });
    await act(async () => { viewport.dispatchEvent(gestureEvent("gesturechange", {scale: 2, clientX, clientY})); });
    expect(readView(image).scale).toBeCloseTo(2);

    const duringWheel = new WheelEvent("wheel", {bubbles: true, cancelable: true, ctrlKey: true, deltaY: -100, clientX, clientY});
    await act(async () => { viewport.dispatchEvent(duringWheel); });
    expect(duringWheel.defaultPrevented).toBe(true);
    expect(readView(image).scale).toBeCloseTo(2);

    await act(async () => { viewport.dispatchEvent(gestureEvent("gestureend", {scale: 2, clientX, clientY})); });
    const afterWheel = new WheelEvent("wheel", {bubbles: true, cancelable: true, ctrlKey: true, deltaY: -100, clientX, clientY});
    await act(async () => { viewport.dispatchEvent(afterWheel); });
    expect(readView(image).scale).toBeCloseTo(2 * Math.exp(0.2));
  });

  it("A-3: wheel with ctrlKey zooms by exp(-deltaY * 0.002) and keeps the image point under the pointer (IV-7)", async () => {
    const {viewport, image, zoomOutput} = await mountViewer();
    const clientX = 620, clientY = 270;
    const anchor = imageUnder(readView(image), clientX, clientY);

    const wheel = new WheelEvent("wheel", {bubbles: true, cancelable: true, ctrlKey: true, deltaY: -100, clientX, clientY});
    await act(async () => { viewport.dispatchEvent(wheel); });
    expect(wheel.defaultPrevented).toBe(true);
    expect(readView(image).scale).toBeCloseTo(Math.exp(0.2));
    expect(zoomOutput.textContent).toBe("122%");
    expectSamePoint(screenAt(readView(image), anchor), {x: clientX, y: clientY});
  });

  it("prevents default while unavailable without zooming, and removes listeners on unmount (IV-5, CO-19)", async () => {
    const {viewport, image, zoomOutput} = await mountViewer();
    await act(async () => { image.dispatchEvent(new Event("error")); });
    expect(viewport.textContent).toContain("File unavailable.");

    const start = gestureEvent("gesturestart", {scale: 1, clientX: 620, clientY: 270});
    const change = gestureEvent("gesturechange", {scale: 2, clientX: 620, clientY: 270});
    const wheel = new WheelEvent("wheel", {bubbles: true, cancelable: true, ctrlKey: true, deltaY: -100, clientX: 620, clientY: 270});
    await act(async () => {
      viewport.dispatchEvent(start);
      viewport.dispatchEvent(change);
      viewport.dispatchEvent(gestureEvent("gestureend"));
      viewport.dispatchEvent(wheel);
    });
    expect(start.defaultPrevented).toBe(true);
    expect(change.defaultPrevented).toBe(true);
    expect(wheel.defaultPrevented).toBe(true);
    expect(zoomOutput.textContent).toBe("100%");

    const root = activeRoot!;
    activeRoot = undefined;
    await act(async () => root.unmount());

    const afterStart = gestureEvent("gesturestart");
    const afterWheel = new WheelEvent("wheel", {bubbles: true, cancelable: true, ctrlKey: true, deltaY: -100});
    document.body.dispatchEvent(afterStart);
    document.body.dispatchEvent(afterWheel);
    expect(afterStart.defaultPrevented).toBe(false);
    expect(afterWheel.defaultPrevented).toBe(false);
  });

  it("backdrop tap pending close is not cancelled by a wheel or Safari gesturestart (CO-19)", async () => {
    vi.useFakeTimers();
    const {close, viewport, image} = await mountViewer();
    image.getBoundingClientRect = () => ({x: 300, y: 200, left: 300, top: 200, width: 400, height: 300, right: 700, bottom: 500, toJSON: () => ({})});

    await act(async () => { press(viewport, "pointerdown", 5, 5); press(viewport, "pointerup", 5, 5); });
    expect(close).not.toHaveBeenCalled();

    await act(async () => {
      vi.advanceTimersByTime(100);
      viewport.dispatchEvent(new WheelEvent("wheel", {bubbles: true, cancelable: true, deltaY: -100, clientX: 620, clientY: 270}));
      viewport.dispatchEvent(gestureEvent("gesturestart", {scale: 1, clientX: 620, clientY: 270}));
      viewport.dispatchEvent(gestureEvent("gestureend", {scale: 1, clientX: 620, clientY: 270}));
      vi.advanceTimersByTime(DOUBLE_TAP_MS - 100);
    });
    expect(close).toHaveBeenCalledTimes(1);
  });

  it("window blur clears an interrupted Safari gesture so wheel zooms again", async () => {
    const {viewport, image} = await mountViewer();
    const clientX = 620, clientY = 270;

    await act(async () => {
      viewport.dispatchEvent(gestureEvent("gesturestart", {scale: 1, clientX, clientY}));
      viewport.dispatchEvent(gestureEvent("gesturechange", {scale: 2, clientX, clientY}));
      window.dispatchEvent(new Event("blur"));
      viewport.dispatchEvent(new WheelEvent("wheel", {bubbles: true, cancelable: true, ctrlKey: true, deltaY: -100, clientX, clientY}));
    });
    expect(readView(image).scale).toBeCloseTo(2 * Math.exp(0.2));
  });

  it("with an inert ancestor, wheel neither prevents default nor zooms and Safari gesture does not zoom", async () => {
    const {viewport, image} = await mountViewer();
    viewport.parentElement!.setAttribute("inert", "");

    const wheel = new WheelEvent("wheel", {bubbles: true, cancelable: true, ctrlKey: true, deltaY: -100, clientX: 620, clientY: 270});
    await act(async () => {
      viewport.dispatchEvent(wheel);
      viewport.dispatchEvent(gestureEvent("gesturestart", {scale: 1, clientX: 620, clientY: 270}));
      viewport.dispatchEvent(gestureEvent("gesturechange", {scale: 2, clientX: 620, clientY: 270}));
    });
    expect(wheel.defaultPrevented).toBe(false);
    expect(readView(image).scale).toBe(1);
  });

  it("releases gesture and wheel listeners while Presence holds the closing viewer (CP-7, IV-5)", async () => {
    vi.useFakeTimers();
    (document.documentElement as unknown as {getAnimations: () => unknown[]}).getAnimations = () => [];
    const close = vi.fn();
    const host = document.createElement("div");
    document.body.append(host);
    activeRoot = createRoot(host);

    const view = (wanted: boolean) => <Presence>{wanted && <ImageViewer url="/shot.png" name="shot.png" close={close} />}</Presence>;
    await act(async () => { activeRoot!.render(view(true)); });
    const dialog = document.querySelector<HTMLElement>("dialog.image-viewer")!;
    (dialog as unknown as {getAnimations: () => unknown[]}).getAnimations = () => [];
    expect(document.querySelector(".image-viewport")).not.toBeNull();

    await act(async () => { activeRoot!.render(view(false)); });
    const closingViewport = document.querySelector<HTMLElement>(".image-viewport");
    expect(closingViewport).not.toBeNull();

    const start = gestureEvent("gesturestart", {scale: 1, clientX: 620, clientY: 270});
    const wheel = new WheelEvent("wheel", {bubbles: true, cancelable: true, ctrlKey: true, deltaY: -100, clientX: 620, clientY: 270});
    closingViewport!.dispatchEvent(start);
    closingViewport!.dispatchEvent(wheel);
    expect(start.defaultPrevented).toBe(false);
    expect(wheel.defaultPrevented).toBe(false);
  });
});
