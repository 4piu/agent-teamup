import {useDirectionChange} from "./use-direction-change";
import {useEffect, useLayoutEffect, useRef, useState} from "react";
import {motionOn} from "./motion";

interface Tip { text: string; rect: DOMRect }

/**
 * One tooltip layer for every [data-tooltip] control. To keep member-menu
 * tooltips visible above the chat, it is drawn fixed above
 * the page, below the control (above it near the bottom edge) and kept
 * inside the window, so no panel's scrolling can clip it. It shows on hover
 * and on keyboard focus; the control's accessible name already carries the
 * text, so the layer is hidden from assistive technology. A control marked
 * [data-tooltip-press] also shows it on a touch long press (500 ms), which
 * stays until the next tap or scroll and swallows that press's click.
 */
export function TooltipLayer() {
  const [tip, setTip] = useState<Tip>();
  const tipShown = useRef(false);
  tipShown.current = Boolean(tip);
  const box = useRef<HTMLDivElement>(null);
  useDirectionChange(() => { setTip(undefined); });
  const [position, setPosition] = useState<{left: number; top: number}>();

  useEffect(() => {
    const target = (node: EventTarget | null) => (node instanceof Element ? node.closest<HTMLElement>("[data-tooltip]") : null);
    let source: HTMLElement | null = null;
    const labelChanges = new MutationObserver(() => {
      if (source?.isConnected && (tipShown.current || source.matches(":hover, :focus-visible"))) show(source);
    });
    function show(element: HTMLElement | null) {
      if (source !== element) {
        source = element;
        labelChanges.disconnect();
        if (source) labelChanges.observe(source, {attributeFilter: ["data-tooltip"]});
      }
      const text = element?.dataset.tooltip;
      setTip(element && text ? {text, rect: element.getBoundingClientRect()} : undefined);
    }
    const over = (event: PointerEvent) => { if (event.pointerType !== "touch") show(target(event.target)); };
    // A tooltip hidden by a press comes back on the next move over the control.
    const move = (event: PointerEvent) => { if (event.pointerType !== "touch" && !tipShown.current) show(target(event.target)); };
    const out = (event: PointerEvent) => { if (event.pointerType !== "touch" && !target(event.relatedTarget)) setTip(undefined); };
    const focus = (event: FocusEvent) => {
      const element = target(event.target);
      // A pointer or touch focus is not a keyboard focus: it leaves a tooltip already shown (a long press) alone.
      if (element?.matches(":focus-visible")) show(element);
    };
    const hide = () => setTip(undefined);
    // Focus leaving some other control (a long press moves focus to its chip) leaves the tooltip alone.
    const focusOut = (event: FocusEvent) => { if (!source || target(event.target) === source) hide(); };
    let press: {timer: number; x: number; y: number} | undefined;
    let swallow = false;
    const cancelPress = () => { if (press) window.clearTimeout(press.timer); press = undefined; };
    const pressStart = (event: PointerEvent) => {
      cancelPress(); swallow = false;
      const element = event.pointerType === "touch" ? target(event.target) : null;
      if (!element || !element.dataset.tooltipPress) return;
      press = {x: event.clientX, y: event.clientY, timer: window.setTimeout(() => { press = undefined; swallow = true; show(element); }, 500)};
    };
    const pressMove = (event: PointerEvent) => { if (press && Math.hypot(event.clientX - press.x, event.clientY - press.y) > 10) cancelPress(); };
    const click = (event: MouseEvent) => { if (swallow) { swallow = false; event.preventDefault(); event.stopPropagation(); } };
    const menu = (event: Event) => { if (target(event.target)?.dataset.tooltipPress) event.preventDefault(); };
    document.addEventListener("pointerover", over);
    document.addEventListener("pointermove", move);
    document.addEventListener("pointerout", out);
    document.addEventListener("focusin", focus);
    document.addEventListener("focusout", focusOut);
    document.addEventListener("pointerdown", hide);
    document.addEventListener("pointerdown", pressStart);
    document.addEventListener("pointermove", pressMove);
    document.addEventListener("pointerup", cancelPress);
    document.addEventListener("pointercancel", cancelPress);
    document.addEventListener("click", click, true);
    document.addEventListener("contextmenu", menu);
    window.addEventListener("scroll", hide, true);
    window.addEventListener("resize", hide);
    return () => {
      document.removeEventListener("pointerover", over);
      document.removeEventListener("pointermove", move);
      document.removeEventListener("pointerout", out);
      document.removeEventListener("focusin", focus);
      document.removeEventListener("focusout", focusOut);
      document.removeEventListener("pointerdown", hide);
      document.removeEventListener("pointerdown", pressStart);
      document.removeEventListener("pointermove", pressMove);
      document.removeEventListener("pointerup", cancelPress);
      document.removeEventListener("pointercancel", cancelPress);
      document.removeEventListener("click", click, true);
      document.removeEventListener("contextmenu", menu);
      cancelPress();
      labelChanges.disconnect();
      window.removeEventListener("scroll", hide, true);
      window.removeEventListener("resize", hide);
    };
  }, []);

  // The tooltip fades out where it was: the last one stays on screen, inert, until its close motion ends.
  const last = useRef<Tip>(undefined);
  const [leaving, setLeaving] = useState<Tip>();
  useLayoutEffect(() => {
    if (tip) { last.current = tip; setLeaving(undefined); return; }
    if (last.current && motionOn()) setLeaving(last.current); else setPosition(undefined);
    last.current = undefined;
  }, [tip]);
  const doneLeaving = () => { setLeaving(undefined); setPosition(undefined); };
  useEffect(() => {
    if (!leaving) return;
    const timer = window.setTimeout(() => { setLeaving(undefined); setPosition(undefined); }, 500);
    return () => window.clearTimeout(timer);
  }, [leaving]);
  useLayoutEffect(() => {
    if (!tip || !box.current) return;
    const width = box.current.offsetWidth;
    const height = box.current.offsetHeight;
    const gap = 6;
    const left = Math.min(Math.max(8, tip.rect.left + tip.rect.width / 2 - width / 2), window.innerWidth - width - 8);
    const below = tip.rect.bottom + gap;
    const top = below + height > window.innerHeight - 8 ? tip.rect.top - gap - height : below;
    setPosition({left, top});
  }, [tip]);

  // The render in which the tip goes away still has it in `last`, so the same element carries on into its close and is never taken off in between.
  const shown = tip ?? leaving ?? (last.current && motionOn() ? last.current : undefined);
  if (!shown) return null;
  return <div ref={box} data-closing={tip ? undefined : ""} onAnimationEnd={() => { if (!tip) doneLeaving(); }} className="tooltip-layer fixed z-tooltip w-max max-w-72 whitespace-pre-line rounded-md bg-tooltip px-2 py-1 text-sm leading-sm font-medium text-tooltip-foreground pointer-events-none shadow-md" aria-hidden="true"
    style={position ? {left: position.left, top: position.top} : {left: 0, top: 0, visibility: "hidden"}}>{shown.text}</div>;
}
