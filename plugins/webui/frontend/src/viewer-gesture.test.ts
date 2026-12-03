import {afterEach, describe, expect, it, vi} from "vitest";
import {BACKDROP_TAP_MAX_MS, BackdropCloser, DOUBLE_TAP_MS, FIT, anchorAt, doubleTap, drag, isBackdropTap, isDoubleTap, pinch, safariPinch, wheelZoom, type Point, type View} from "./viewer-gesture";

// Where an image point (from the image centre, unscaled) is drawn.
const draw = (view: View, p: Point): Point => ({x: view.x + view.scale * p.x, y: view.y + view.scale * p.y});
const under = (view: View, screen: Point): Point => ({x: (screen.x - view.x) / view.scale, y: (screen.y - view.y) / view.scale});
const near = (a: Point, b: Point) => { expect(Math.abs(a.x - b.x)).toBeLessThanOrEqual(.5); expect(Math.abs(a.y - b.y)).toBeLessThanOrEqual(.5); };

describe("image viewer gestures", () => {
  it("pinch out x2 at an off-centre midpoint keeps the point under the midpoint (IV-1)", () => {
    const view: View = {scale: 1.5, x: 10, y: -20};
    const a = {x: 100, y: 50}, b = {x: 160, y: 50};
    const mid = {x: 130, y: 50};
    const before = under(view, mid);
    const next = pinch({view, a, b}, {x: 70, y: 50}, {x: 190, y: 50});
    expect(next.scale).toBeCloseTo(3);
    near(draw(next, before), mid);
  });
  it("clamps the scale at both limits and still anchors", () => {
    const start = {view: FIT, a: {x: 0, y: 0}, b: {x: 10, y: 0}};
    expect(pinch(start, {x: -500, y: 0}, {x: 500, y: 0}).scale).toBe(8);
    const small = pinch(start, {x: 5, y: 0}, {x: 5.5, y: 0});
    expect(small.scale).toBe(.25);
    near(draw(small, under(FIT, {x: 5, y: 0})), {x: 5.25, y: 0});
  });
  it("moving both fingers moves the image with the midpoint (IV-2)", () => {
    const view: View = {scale: 2, x: 5, y: 5};
    const a = {x: 0, y: 0}, b = {x: 40, y: 0};
    const next = pinch({view, a, b}, {x: 30, y: 25}, {x: 70, y: 25});
    expect(next.scale).toBeCloseTo(2);
    expect(next.x).toBeCloseTo(35);
    expect(next.y).toBeCloseTo(30);
  });
  it("pinch and move together in one gesture (IV-1 with IV-2)", () => {
    const view: View = {scale: 1, x: 0, y: 0};
    const a = {x: -20, y: 0}, b = {x: 20, y: 0};
    const before = under(view, {x: 0, y: 0});
    const next = pinch({view, a, b}, {x: 30, y: 10}, {x: 130, y: 10});
    expect(next.scale).toBeCloseTo(2.5);
    near(draw(next, before), {x: 80, y: 10});
  });
  it("two fingers to one continues from where the view is, without a jump (IV-3)", () => {
    const start = {view: FIT, a: {x: 0, y: 0}, b: {x: 50, y: 0}};
    const pinched = pinch(start, {x: -25, y: 0}, {x: 75, y: 0});
    // The remaining finger is at 75,0; the next move of it is a pure drag.
    const next = drag(pinched, {x: 75, y: 0}, {x: 80, y: 3});
    expect(next.scale).toBe(pinched.scale);
    expect(next.x).toBeCloseTo(pinched.x + 5);
    expect(next.y).toBeCloseTo(pinched.y + 3);
  });
  it("one finger drags (IV-3)", () => {
    expect(drag({scale: 3, x: 1, y: 2}, {x: 10, y: 10}, {x: 4, y: 16})).toEqual({scale: 3, x: -5, y: 8});
  });
  it("double tap goes to 2x fit centred on the tap, and back to fit (IV-4)", () => {
    const tap = {x: 60, y: -40};
    const zoomed = doubleTap(FIT, tap);
    expect(zoomed.scale).toBe(2);
    near(draw(zoomed, under(FIT, tap)), {x: 0, y: 0});
    expect(doubleTap(zoomed, tap)).toEqual(FIT);
    expect(doubleTap({scale: 5, x: 3, y: 3}, tap)).toEqual(FIT);
  });
  it("two taps within 300 ms and 24 px pair; others do not (IV-4)", () => {
    const first = {t: 1000, at: {x: 0, y: 0}};
    expect(isDoubleTap(first, 1300, {x: 16, y: 16})).toBe(true);
    expect(isDoubleTap(first, 1301, {x: 0, y: 0})).toBe(false);
    expect(isDoubleTap(first, 1100, {x: 25, y: 0})).toBe(false);
    expect(isDoubleTap(undefined, 1100, {x: 0, y: 0})).toBe(false);
  });
  it("anchorAt keeps the anchored point when only the scale changes", () => {
    const view: View = {scale: 2, x: 7, y: 9};
    const p = {x: 33, y: -12};
    const next = anchorAt(view, 4, p, p);
    near(draw(next, under(view, p)), p);
  });
  it("safariPinch scales from startScale, clamps at 25%–800% and keeps the point under the pointer (IV-6)", () => {
    const start: View = {scale: 1.5, x: 10, y: -20};
    const at = {x: 120, y: -90};
    const before = under(start, at);
    const doubled = safariPinch(start, start.scale, 2, at);
    expect(doubled.scale).toBeCloseTo(3);
    near(draw(doubled, before), at);
    const clampedLow = safariPinch(doubled, start.scale, 0.1, at);
    expect(clampedLow.scale).toBe(.25);
    near(draw(clampedLow, before), at);
    const clampedHigh = safariPinch(clampedLow, start.scale, 10, at);
    expect(clampedHigh.scale).toBe(8);
    near(draw(clampedHigh, before), at);
  });
  it("wheelZoom scales by exp(-deltaY * 0.002), clamps at limits and keeps the point under the pointer (IV-7)", () => {
    const view: View = {scale: 1.25, x: -15, y: 25};
    const at = {x: 80, y: -60};
    const before = under(view, at);
    const zoomed = wheelZoom(view, -100, at);
    expect(zoomed.scale).toBeCloseTo(1.25 * Math.exp(.2));
    near(draw(zoomed, before), at);
    const clampedHigh = wheelZoom(zoomed, -5000, at);
    expect(clampedHigh.scale).toBe(8);
    near(draw(clampedHigh, before), at);
    const clampedLow = wheelZoom(clampedHigh, 5000, at);
    expect(clampedLow.scale).toBe(.25);
    near(draw(clampedLow, before), at);
  });
});

describe("backdrop tap closes the viewer (CO-19)", () => {
  const image = {left: 100, top: 100, right: 300, bottom: 300};
  const tap = {moved: false, down: {x: 20, y: 20}, held: 80};
  it("closes on a still tap on the backdrop", () => expect(isBackdropTap(tap, {x: 20, y: 20}, image, false)).toBe(true));
  it("closes when there is no image to hit (file unavailable)", () => expect(isBackdropTap(tap, {x: 20, y: 20}, undefined, false)).toBe(true));
  it("does not close on the image, whether the tap began or ended there", () => {
    expect(isBackdropTap({...tap, down: {x: 150, y: 150}}, {x: 150, y: 150}, image, false)).toBe(false);
    expect(isBackdropTap(tap, {x: 150, y: 150}, image, false)).toBe(false);
    expect(isBackdropTap({...tap, down: {x: 150, y: 150}}, {x: 20, y: 20}, image, false)).toBe(false);
  });
  it("does not close after a drag, a pinch, a double tap or a resting finger", () => {
    expect(isBackdropTap({...tap, moved: true}, {x: 20, y: 20}, image, false)).toBe(false);
    expect(isBackdropTap(undefined, {x: 20, y: 20}, image, false)).toBe(false);
    expect(isBackdropTap(tap, {x: 20, y: 20}, image, true)).toBe(false);
    expect(isBackdropTap({...tap, held: BACKDROP_TAP_MAX_MS + 1}, {x: 20, y: 20}, image, false)).toBe(false);
    expect(isBackdropTap({...tap, held: BACKDROP_TAP_MAX_MS}, {x: 20, y: 20}, image, false)).toBe(true);
  });
});

describe("closing waits for a possible second tap (CO-19)", () => {
  afterEach(() => vi.useRealTimers());
  it("closes once, one double-tap window after a lone backdrop tap", () => {
    vi.useFakeTimers();
    const close = vi.fn(); const closer = new BackdropCloser(close);
    closer.press(); closer.schedule();
    vi.advanceTimersByTime(DOUBLE_TAP_MS - 1); expect(close).not.toHaveBeenCalled();
    vi.advanceTimersByTime(1); expect(close).toHaveBeenCalledTimes(1);
  });
  it("a second tap inside the window calls the close off: a double tap on the backdrop zooms and never closes", () => {
    vi.useFakeTimers();
    const close = vi.fn(); const closer = new BackdropCloser(close);
    closer.press(); closer.schedule();                     // first tap, backdrop
    vi.advanceTimersByTime(120);
    closer.press();                                         // second tap begins: cancels the wait
    // the second tap is a double tap (isDoubleTap), so isBackdropTap is false and nothing is scheduled
    vi.advanceTimersByTime(1000); expect(close).not.toHaveBeenCalled();
  });
  it("a tap that does not follow within the window starts its own wait", () => {
    vi.useFakeTimers();
    const close = vi.fn(); const closer = new BackdropCloser(close);
    closer.press(); closer.schedule(); vi.advanceTimersByTime(DOUBLE_TAP_MS); expect(close).toHaveBeenCalledTimes(1);
  });
  it("cancel (the viewer unmounting) stops a pending close", () => {
    vi.useFakeTimers();
    const close = vi.fn(); const closer = new BackdropCloser(close);
    closer.schedule(); closer.cancel(); vi.advanceTimersByTime(1000); expect(close).not.toHaveBeenCalled();
  });
});
