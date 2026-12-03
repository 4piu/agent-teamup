import {inlineSign} from "./inline-direction";
import {usePageDirection} from "./language-runtime";
import {panelBounds as bounds, usePreference} from "./browser-storage";

type Panel = keyof typeof bounds;
const widthVariable = {channels: "--channels-w", roster: "--roster-w"} as const;
const clampWidth = (panel: Panel, width: number) => Math.round(Math.min(bounds[panel][1], Math.max(bounds[panel][0], width)));

/** The side panels' widths, as CSS variables for the app grid, remembered per browser. */
export function usePanelWidths(): {style: React.CSSProperties; widths: Record<Panel, number>; set: (panel: Panel, width: number) => void} {
  const [channels, setChannels] = usePreference("width.channels");
  const [roster, setRoster] = usePreference("width.roster");
  const widths = {channels, roster};
  const set = (panel: Panel, width: number) => {
    (panel === "channels" ? setChannels : setRoster)(clampWidth(panel, width));
  };
  return {widths, set, style: {"--channels-w": `${widths.channels}px`, "--roster-w": `${widths.roster}px`} as React.CSSProperties};
}

/**
 * A handle between a side panel and the conversation (owner, 2026-10-13:
 * "allow panel be resized"): drag it, or focus it and use the arrow keys
 * (Home and End for the narrowest and widest). Hidden on phones, where the
 * panels are drawers.
 */
export function PanelResizer({panel, label, width, onResize}: {panel: Panel; label: string; width: number; onResize: (width: number) => void}) {
  const [min, max] = bounds[panel];
  // Each panel widens when its handle moves toward the conversation.
  const direction = inlineSign(usePageDirection()) * (panel === "channels" ? 1 : -1);
  return <div className="panel-resizer" role="separator" aria-orientation="vertical" aria-label={label} tabIndex={0}
    aria-valuenow={width} aria-valuemin={min} aria-valuemax={max}
    onPointerDown={(event) => {
      event.preventDefault();
      const startX = event.clientX;
      const startWidth = width;
      const handle = event.currentTarget;
      const shell = handle.closest<HTMLElement>(".app-shell");
      handle.setPointerCapture?.(event.pointerId);
      let latest = startWidth;
      // While the handle is held, the column and the handle's value follow the pointer directly; the page's state and the remembered width take the new width once, at release or cancel (SE-4).
      const move = (moveEvent: PointerEvent) => {
        latest = clampWidth(panel, startWidth + direction * (moveEvent.clientX - startX));
        shell?.style.setProperty(widthVariable[panel], `${latest}px`);
        handle.setAttribute("aria-valuenow", String(latest));
      };
      const end = () => {
        handle.removeEventListener("pointermove", move); handle.removeEventListener("pointerup", end); handle.removeEventListener("pointercancel", end);
        if (latest !== startWidth) onResize(latest);
      };
      handle.addEventListener("pointermove", move);
      handle.addEventListener("pointerup", end);
      handle.addEventListener("pointercancel", end);
    }}
    onKeyDown={(event) => {
      const step = event.shiftKey ? 48 : 16;
      if (event.key === "ArrowLeft" || event.key === "ArrowRight") { event.preventDefault(); onResize(width + (event.key === "ArrowRight" ? step : -step) * direction); }
      else if (event.key === "Home") { event.preventDefault(); onResize(min); }
      else if (event.key === "End") { event.preventDefault(); onResize(max); }
    }} />;
}
