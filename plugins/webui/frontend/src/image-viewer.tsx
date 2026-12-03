import {useEffect, useRef, useState} from "react";
import {createPortal} from "react-dom";
import {Icon, IconButton} from "./icons";
import {Button, Dialog} from "./ui";
import {FIT, clampScale, doubleTap, drag as dragView, BackdropCloser, isBackdropTap, isDoubleTap, pinch, safariPinch, wheelZoom, DOUBLE_TAP_MS, DOUBLE_TAP_PX, distance, type Point, type View} from "./viewer-gesture";
import {useClosing} from "./presence";
import {useT} from "./i18n";

export function FileDownload({url, name}: {url: string; name: string}) {
  const t = useT();
  return <a className="icon-button" href={url} download={name} aria-label={t("viewer.download", {name})} data-tooltip={t("viewer.download", {name})}><Icon name="download" /></a>;
}

// Decision: native modal overlay with pointer/keyboard pan and fit-relative
// zoom (25–800%). Serves: the owner's image-viewer request. Evidence: the
// previous popup could not inspect screenshot detail. Alternative: browser
// zoom changes all controls. Cost: a small transform state; no image library.
export function ImageViewer({url, name, close}: {url: string; name: string; close: () => void}) {
  const t = useT();
  const viewport = useRef<HTMLDivElement>(null);
  const closeButton = useRef<HTMLButtonElement>(null);
  // Pointers down on the image area, in viewport-centre coordinates, and the
  // gesture they started: one pointer pans, two pinch (IV-1 to IV-3).
  const pointers = useRef(new Map<number, Point>());
  const gesture = useRef<{view: View; a: Point; b: Point}>(undefined);
  const tap = useRef<{id: number; t: number; at: Point; moved: boolean; down: Point}>(undefined);
  const closer = useRef<BackdropCloser>(undefined);
  closer.current ??= new BackdropCloser(close);
  const lastTap = useRef<{t: number; at: Point}>(undefined);
  const closing = useClosing();
  const safariScale = useRef<number>(undefined);
  const current = useRef<View>({scale: 1, x: 0, y: 0});
  const [view, setView] = useState({scale: 1, x: 0, y: 0});
  const [unavailable, setUnavailable] = useState(false);
  const unavailableRef = useRef(false);
  unavailableRef.current = unavailable;
  const scale = clampScale;
  const apply = (next: View) => { current.current = next; setView(next); };
  const zoom = (factor: number) => apply({...current.current, scale: scale(current.current.scale * factor)});
  const fit = () => apply(FIT);
  const local = (event: {clientX: number; clientY: number}): Point => {
    const box = viewport.current!.getBoundingClientRect();
    return {x: event.clientX - box.left - box.width / 2, y: event.clientY - box.top - box.height / 2};
  };
  const eventPoint = (event: {clientX?: unknown; clientY?: unknown}): Point =>
    typeof event.clientX === "number" && Number.isFinite(event.clientX) && typeof event.clientY === "number" && Number.isFinite(event.clientY)
      ? local({clientX: event.clientX, clientY: event.clientY})
      : {x: 0, y: 0};
  // Restart the gesture from where the view is now, so changing the number of
  // fingers never jumps (IV-3).
  const rebase = () => {
    const points = [...pointers.current.values()];
    gesture.current = points.length >= 2 ? {view: current.current, a: points[0], b: points[1]} : undefined;
  };
  useEffect(() => {
    if (closing) return;
    // React focuses autoFocus before showModal; focus the close control once
    // the dialog is in the top layer instead of leaving it on Zoom out.
    closeButton.current?.focus();
    const active = () => Boolean(viewport.current && !viewport.current.closest("[inert]"));
    const wheel = (event: WheelEvent) => {
      if (!active()) return;
      event.preventDefault();
      if (unavailableRef.current || safariScale.current !== undefined) return;
      closer.current?.press();
      apply(wheelZoom(current.current, event.deltaY, eventPoint(event)));
    };
    // IV-5 and IV-6: Safari zooms the page with its own gesture events; take
    // them while the viewer is open, zoom around clientX/clientY from the
    // gesturestart scale, and suppress wheel zoom until gestureend.
    const gestureStart = (event: Event) => {
      event.preventDefault();
      if (!active() || unavailableRef.current) return;
      closer.current?.press();
      safariScale.current = current.current.scale;
    };
    const gestureChange = (event: Event) => {
      event.preventDefault();
      if (safariScale.current === undefined || !active() || unavailableRef.current) return;
      const nextScale = (event as {scale?: unknown}).scale;
      if (typeof nextScale !== "number" || !Number.isFinite(nextScale) || nextScale < 0) return;
      apply(safariPinch(current.current, safariScale.current, nextScale, eventPoint(event as {clientX?: unknown; clientY?: unknown})));
    };
    const gestureEnd = (event: Event) => {
      event.preventDefault();
      safariScale.current = undefined;
    };
    const clearGesture = () => { safariScale.current = undefined; };
    const opts = {capture: true, passive: false} as const;
    document.addEventListener("wheel", wheel, opts);
    document.addEventListener("gesturestart", gestureStart, opts);
    document.addEventListener("gesturechange", gestureChange, opts);
    document.addEventListener("gestureend", gestureEnd, opts);
    document.addEventListener("gesturecancel", gestureEnd, opts);
    window.addEventListener("blur", clearGesture);
    return () => {
      closer.current?.cancel();
      safariScale.current = undefined;
      document.removeEventListener("wheel", wheel, true);
      document.removeEventListener("gesturestart", gestureStart, true);
      document.removeEventListener("gesturechange", gestureChange, true);
      document.removeEventListener("gestureend", gestureEnd, true);
      document.removeEventListener("gesturecancel", gestureEnd, true);
      window.removeEventListener("blur", clearGesture);
    };
  }, [closing]);
  // Lists hide their own row actions until hover. A body portal keeps the
  // viewer out of those selectors and of the drawer's inherited styles.
  return createPortal(<Dialog open title={name} className="image-viewer" actions="none" onClose={close}>
    <div className="image-viewer-toolbar">
      <IconButton icon="minus" label={t("viewer.zoomOut")} disabled={unavailable || view.scale <= .25} onClick={() => zoom(1 / 1.25)} />
      <output aria-label={t("viewer.zoom")}>{Math.round(view.scale * 100)}%</output>
      <IconButton icon="plus" label={t("viewer.zoomIn")} disabled={unavailable || view.scale >= 8} onClick={() => zoom(1.25)} />
      <IconButton icon="fit" label={t("viewer.fit")} disabled={unavailable} onClick={fit} />
      <FileDownload url={url} name={name} />
      <IconButton buttonRef={closeButton} data-autofocus icon="close" label={t("viewer.close")} onClick={close} />
    </div>
    <div ref={viewport} className="image-viewport" tabIndex={0} role="group" aria-label={t("viewer.view")}
      onKeyDown={(event) => {
        if (unavailable) return;
        const moves: Record<string, [number, number]> = {ArrowLeft: [-40, 0], ArrowRight: [40, 0], ArrowUp: [0, -40], ArrowDown: [0, 40]};
        if (moves[event.key]) { event.preventDefault(); const [x, y] = moves[event.key]; apply({...current.current, x: current.current.x + x, y: current.current.y + y}); }
        else if (["+", "=", "-", "0"].includes(event.key)) { event.preventDefault(); if (event.key === "0") fit(); else zoom(event.key === "-" ? 1 / 1.25 : 1.25); }
      }}
      onPointerDown={(event) => { if (event.button !== 0) return; closer.current!.press();
        // An unavailable image has nothing to pan, but a tap on its backdrop still closes the viewer.
        if (unavailable) { tap.current = {id: event.pointerId, t: event.timeStamp, at: local(event), moved: false, down: {x: event.clientX, y: event.clientY}}; return; }
        event.preventDefault(); event.currentTarget.focus();
        event.currentTarget.setPointerCapture(event.pointerId);
        pointers.current.set(event.pointerId, local(event)); rebase();
        tap.current = pointers.current.size === 1 ? {id: event.pointerId, t: event.timeStamp, at: local(event), moved: false, down: {x: event.clientX, y: event.clientY}} : undefined; }}
      onPointerMove={(event) => { const prior = pointers.current.get(event.pointerId);
        if (!prior) { if (tap.current?.id === event.pointerId && distance(tap.current.at, local(event)) > DOUBLE_TAP_PX) tap.current.moved = true; return; }
        const at = local(event); pointers.current.set(event.pointerId, at);
        if (tap.current && distance(tap.current.at, at) > DOUBLE_TAP_PX) tap.current.moved = true;
        const points = [...pointers.current.values()];
        if (points.length >= 2 && gesture.current) apply(pinch(gesture.current, points[0], points[1]));
        else if (points.length === 1) apply(dragView(current.current, prior, at)); }}
      onPointerUp={(event) => { const t = tap.current?.id === event.pointerId ? tap.current : undefined; let second = false;
        if (t && !t.moved && event.timeStamp - t.t <= DOUBLE_TAP_MS) {
          if (isDoubleTap(lastTap.current, event.timeStamp, t.at)) { second = true; lastTap.current = undefined; apply(doubleTap(current.current, t.at)); }
          else lastTap.current = {t: event.timeStamp, at: t.at};
        }
        // CO-19: a still tap or click on the backdrop closes the viewer, as Close does.
        const box = viewport.current?.querySelector("img")?.getBoundingClientRect();
        const closing = isBackdropTap(t && {moved: t.moved, down: t.down, held: event.timeStamp - t.t}, {x: event.clientX, y: event.clientY}, box, second);
        tap.current = undefined; pointers.current.delete(event.pointerId); rebase();
        if (closing) closer.current!.schedule(); }}
      onPointerCancel={(event) => { tap.current = undefined; pointers.current.delete(event.pointerId); rebase(); }}
      onLostPointerCapture={(event) => { if (pointers.current.delete(event.pointerId)) { if (tap.current?.id === event.pointerId) tap.current = undefined; rebase(); } }}>
      {unavailable ? <p role="alert">{t("viewer.unavailable")}</p> : <img src={url} alt={name} draggable={false} onError={() => setUnavailable(true)}
        style={{transform: `translate(${view.x}px, ${view.y}px) scale(${view.scale})`}} />}
    </div>
  </Dialog>, document.body);
}
