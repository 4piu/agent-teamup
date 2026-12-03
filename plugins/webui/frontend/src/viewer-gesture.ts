// Gesture arithmetic for the image viewer (AT-367, AT-478, IV-1 to IV-7). The image is
// centred in the viewport and drawn as translate(x, y) scale(scale) about its
// own centre, so every point below is measured from the viewport centre.
export type View = {scale: number; x: number; y: number};
export type Point = {x: number; y: number};
export const MIN_SCALE = .25;
export const MAX_SCALE = 8;
export const DOUBLE_TAP_MS = 300;
export const DOUBLE_TAP_PX = 24;
export const WHEEL_ZOOM_RATE = .002;
export const FIT: View = {scale: 1, x: 0, y: 0};

export const clampScale = (value: number) => Math.min(MAX_SCALE, Math.max(MIN_SCALE, value));
export const midpoint = (a: Point, b: Point): Point => ({x: (a.x + b.x) / 2, y: (a.y + b.y) / 2});
export const distance = (a: Point, b: Point) => Math.hypot(a.x - b.x, a.y - b.y);

/** Scale to `scale` so the image point that was under `from` ends under `to`. */
export function anchorAt(view: View, scale: number, from: Point, to: Point): View {
  const ratio = scale / view.scale;
  return {scale, x: to.x - ratio * (from.x - view.x), y: to.y - ratio * (from.y - view.y)};
}

/** IV-1 and IV-2: the view while two pointers move, from the view and the
 * pointers when the gesture began. */
export function pinch(start: {view: View; a: Point; b: Point}, a: Point, b: Point): View {
  const base = distance(start.a, start.b);
  const ratio = base > 0 ? distance(a, b) / base : 1;
  return anchorAt(start.view, clampScale(start.view.scale * ratio), midpoint(start.a, start.b), midpoint(a, b));
}

/** IV-6: Safari's gesturechange scales from `startScale` (captured at
 * gesturestart), clamped to the zoom limits, keeping the image point under `at`. */
export function safariPinch(view: View, startScale: number, eventScale: number, at: Point): View {
  if (!Number.isFinite(eventScale) || eventScale < 0) return view;
  return anchorAt(view, clampScale(startScale * eventScale), at, at);
}

/** IV-7: a wheel step (mouse wheel, or Chrome/Firefox ctrlKey trackpad pinch)
 * zooms by exp(-deltaY * 0.002), keeping the image point under `at`. */
export function wheelZoom(view: View, deltaY: number, at: Point): View {
  if (!Number.isFinite(deltaY) || deltaY === 0) return view;
  return anchorAt(view, clampScale(view.scale * Math.exp(-deltaY * WHEEL_ZOOM_RATE)), at, at);
}

/** IV-3: one pointer moved; the image follows it. */
export const drag = (view: View, from: Point, to: Point): View => ({...view, x: view.x + to.x - from.x, y: view.y + to.y - from.y});

/** IV-4: a double tap at `at` goes to 2x fit centred there, or back to fit. */
export function doubleTap(view: View, at: Point): View {
  if (Math.abs(view.scale - 1) > .001) return FIT;
  return anchorAt(view, 2, at, {x: 0, y: 0});
}

/** A tap that pairs with the previous one makes a double tap. */
export function isDoubleTap(prior: {t: number; at: Point} | undefined, t: number, at: Point) {
  return !!prior && t - prior.t <= DOUBLE_TAP_MS && distance(prior.at, at) <= DOUBLE_TAP_PX;
}

export type Box = {left: number; top: number; right: number; bottom: number};
/** A press held longer than this on the backdrop is a resting finger, not a tap. */
export const BACKDROP_TAP_MAX_MS = 500;
const within = (box: Box, p: Point) => p.x >= box.left && p.x <= box.right && p.y >= box.top && p.y <= box.bottom;
/**
 * CO-19: a click or tap on the backdrop closes the viewer. That is a single touch that did not move, was not held, began and ended
 * outside the image's drawn box, and is not the second tap of a double tap. A pan, a pinch or a double tap never closes it.
 */
export function isBackdropTap(tap: {moved: boolean; down: Point; held: number} | undefined, up: Point, image: Box | undefined, secondTap: boolean) {
  return Boolean(tap) && !tap!.moved && tap!.held <= BACKDROP_TAP_MAX_MS && !secondTap && !(image && (within(image, tap!.down) || within(image, up)));
}

/**
 * Closing waits one double-tap window, so the first tap of a double tap on the backdrop (which zooms) does not close the viewer.
 * A new press cancels the wait; the viewer's unmount cancels it too.
 */
export class BackdropCloser {
  private timer: ReturnType<typeof setTimeout> | undefined;
  constructor(private readonly close: () => void, private readonly delay = DOUBLE_TAP_MS) {}
  /** A press began: whatever was waiting to close is called off. */
  press() { this.cancel(); }
  /** A tap ended on the backdrop: close after the window unless another press arrives. */
  schedule() { this.cancel(); this.timer = setTimeout(() => { this.timer = undefined; this.close(); }, this.delay); }
  cancel() { if (this.timer !== undefined) { clearTimeout(this.timer); this.timer = undefined; } }
}
