import {useEffect, useState} from "react";

const bounds = {channels: [160, 480, 256], roster: [200, 560, 304]} as const;
type Panel = keyof typeof bounds;
const storageKey = (panel: Panel) => `teamup.webui.width.${panel}`;

function readWidth(panel: Panel): number {
  const [min, max, initial] = bounds[panel];
  try {
    const value = Number(window.localStorage.getItem(storageKey(panel)));
    return Number.isFinite(value) && value >= min && value <= max ? value : initial;
  } catch { return initial; }
}

/** The side panels' widths, as CSS variables for the app grid, remembered per browser. */
export function usePanelWidths(): {style: React.CSSProperties; widths: Record<Panel, number>; set: (panel: Panel, width: number) => void} {
  const [widths, setWidths] = useState<Record<Panel, number>>(() => typeof window === "undefined"
    ? {channels: bounds.channels[2], roster: bounds.roster[2]} : {channels: readWidth("channels"), roster: readWidth("roster")});
  useEffect(() => {
    try { for (const panel of ["channels", "roster"] as const) window.localStorage.setItem(storageKey(panel), String(widths[panel])); } catch { /* this tab only */ }
  }, [widths]);
  const set = (panel: Panel, width: number) => {
    const [min, max] = bounds[panel];
    setWidths((current) => ({...current, [panel]: Math.round(Math.min(max, Math.max(min, width)))}));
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
  // Dragging the channels handle right widens it; the roster handle widens leftwards.
  const direction = panel === "channels" ? 1 : -1;
  return <div className="panel-resizer" role="separator" aria-orientation="vertical" aria-label={label} tabIndex={0}
    aria-valuenow={width} aria-valuemin={min} aria-valuemax={max}
    onPointerDown={(event) => {
      event.preventDefault();
      const startX = event.clientX;
      const startWidth = width;
      const handle = event.currentTarget;
      handle.setPointerCapture(event.pointerId);
      const move = (moveEvent: PointerEvent) => onResize(startWidth + direction * (moveEvent.clientX - startX));
      const end = () => { handle.removeEventListener("pointermove", move); handle.removeEventListener("pointerup", end); handle.removeEventListener("pointercancel", end); };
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
