/**
 * PF-3: with the on-screen keyboard open, the page's bottom edge is the keyboard's top edge.
 *
 * Some browsers shrink only the visual viewport for the keyboard and may also move it down inside the layout viewport
 * (`offsetTop` above 0) to keep the caret in view. The room's frame must then be the visible box: as tall as the visual
 * viewport and as far down as it is, or a blank band of `offsetTop` is left between the composer and the keyboard.
 * Pinch zoom (scale other than 1) magnifies the existing layout without reflowing it, so it never counts.
 */
export interface VisualViewportValues { height: number; offsetTop: number; scale: number }
export interface RoomViewportBox { height: number; top: number }

export function roomViewportBox(viewport: VisualViewportValues, innerHeight: number): RoomViewportBox | undefined {
  if (viewport.scale !== 1 || !(viewport.height < innerHeight)) return undefined;
  return {height: viewport.height, top: Math.max(0, viewport.offsetTop)};
}
