import {useEffect, useRef, useState} from "react";
import {createPortal} from "react-dom";
import {Icon, IconButton} from "./icons";
import {Button, Dialog, TruncatedText} from "./ui";

export function FileDownload({url, name}: {url: string; name: string}) {
  return <a className="icon-button" href={url} download={name} aria-label={`Download ${name}`} data-tooltip={`Download ${name}`}><Icon name="download" /></a>;
}

// Decision: native modal overlay with pointer/keyboard pan and fit-relative
// zoom (25–800%). Serves: the owner's image-viewer request. Evidence: the
// previous popup could not inspect screenshot detail. Alternative: browser
// zoom changes all controls. Cost: a small transform state; no image library.
export function ImageViewer({url, name, close}: {url: string; name: string; close: () => void}) {
  const viewport = useRef<HTMLDivElement>(null);
  const closeButton = useRef<HTMLButtonElement>(null);
  const drag = useRef<{id: number; x: number; y: number}>(undefined);
  const [view, setView] = useState({scale: 1, x: 0, y: 0});
  const [unavailable, setUnavailable] = useState(false);
  const scale = (value: number) => Math.min(8, Math.max(.25, value));
  const zoom = (factor: number) => setView((old) => ({...old, scale: scale(old.scale * factor)}));
  const fit = () => setView({scale: 1, x: 0, y: 0});
  useEffect(() => {
    // React focuses autoFocus before showModal; focus the close control once
    // the dialog is in the top layer instead of leaving it on Zoom out.
    closeButton.current?.focus();
    const element = viewport.current;
    const wheel = (event: WheelEvent) => {
      event.preventDefault();
      setView((old) => ({...old, scale: scale(old.scale * Math.exp(-event.deltaY * .002))}));
    };
    element?.addEventListener("wheel", wheel, {passive: false});
    return () => element?.removeEventListener("wheel", wheel);
  }, []);
  // Lists hide their own row actions until hover. A body portal keeps the
  // viewer out of those selectors and of the drawer's inherited styles.
  return createPortal(<Dialog open title={name} titleContent={<TruncatedText text={name} middle />} className="image-viewer" actions="none" onClose={close}>
    <div className="image-viewer-toolbar">
      <IconButton icon="minus" label="Zoom out" disabled={unavailable || view.scale <= .25} onClick={() => zoom(1 / 1.25)} />
      <output aria-label="Image zoom">{Math.round(view.scale * 100)}%</output>
      <IconButton icon="plus" label="Zoom in" disabled={unavailable || view.scale >= 8} onClick={() => zoom(1.25)} />
      <Button variant="ghost" type="button" disabled={unavailable} onClick={fit}>Fit</Button>
      <FileDownload url={url} name={name} />
      <IconButton buttonRef={closeButton} icon="close" label="Close image" onClick={close} />
    </div>
    <div ref={viewport} className="image-viewport" tabIndex={0} role="group" aria-label="Image view: drag or use arrow keys to pan; plus and minus to zoom; zero to fit"
      onKeyDown={(event) => {
        if (unavailable) return;
        const moves: Record<string, [number, number]> = {ArrowLeft: [-40, 0], ArrowRight: [40, 0], ArrowUp: [0, -40], ArrowDown: [0, 40]};
        if (moves[event.key]) { event.preventDefault(); const [x, y] = moves[event.key]; setView((old) => ({...old, x: old.x + x, y: old.y + y})); }
        else if (["+", "=", "-", "0"].includes(event.key)) { event.preventDefault(); if (event.key === "0") fit(); else zoom(event.key === "-" ? 1 / 1.25 : 1.25); }
      }}
      onPointerDown={(event) => { if (event.button !== 0 || unavailable) return; event.preventDefault(); event.currentTarget.focus();
        event.currentTarget.setPointerCapture(event.pointerId); drag.current = {id: event.pointerId, x: event.clientX, y: event.clientY}; }}
      onPointerMove={(event) => { const prior = drag.current; if (!prior || prior.id !== event.pointerId) return;
        const dx = event.clientX - prior.x, dy = event.clientY - prior.y; drag.current = {id: prior.id, x: event.clientX, y: event.clientY};
        setView((old) => ({...old, x: old.x + dx, y: old.y + dy})); }}
      onPointerUp={() => { drag.current = undefined; }} onPointerCancel={() => { drag.current = undefined; }} onLostPointerCapture={() => { drag.current = undefined; }}>
      {unavailable ? <p role="alert">File unavailable.</p> : <img src={url} alt={name} draggable={false} onError={() => setUnavailable(true)}
        style={{transform: `translate(${view.x}px, ${view.y}px) scale(${view.scale})`}} />}
    </div>
  </Dialog>, document.body);
}
