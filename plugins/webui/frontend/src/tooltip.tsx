import {useDirectionChange} from "./use-direction-change";
import {useEffect, useLayoutEffect, useRef, useState} from "react";
import {motionOn} from "./motion";

interface Tip { text: string; rect: DOMRect }
const actionFailureEvent = "action-failure-tooltip";
const tooltipClass = "tooltip-layer fixed z-tooltip w-max max-w-72 whitespace-pre-line rounded-md bg-tooltip px-2 py-1 text-sm leading-sm font-medium text-tooltip-foreground pointer-events-none shadow-md";

export function showActionFailure(anchor: HTMLElement, text: string) {
  document.dispatchEvent(new CustomEvent(actionFailureEvent, {detail: {anchor, text}}));
}

export function useActionFailureTooltip(text: string) {
  const button = useRef<HTMLButtonElement>(null);
  useLayoutEffect(() => {
    const anchor = button.current;
    if (!text || !anchor) return;
    showActionFailure(anchor, text);
    return () => showActionFailure(anchor, "");
  }, [text]);
  return button;
}

function placeTooltip(anchor: DOMRect, box: HTMLElement) {
  const {offsetWidth: width, offsetHeight: height} = box;
  const left = Math.min(Math.max(8, anchor.left + anchor.width / 2 - width / 2), window.innerWidth - width - 8);
  const gap = 6;
  const below = anchor.bottom + gap;
  const top = below + height > window.innerHeight - 8 ? anchor.top - gap - height : below;
  return {left, top};
}

function ActionFailureTooltip({anchor, text}: {anchor: HTMLElement; text: string}) {
  const box = useRef<HTMLDivElement>(null);
  useLayoutEffect(() => {
    let visible = true;
    const update = () => {
      if (!box.current) return;
      const {left, top} = placeTooltip(anchor.getBoundingClientRect(), box.current);
      Object.assign(box.current.style, {left: `${left}px`, top: `${top}px`, visibility: visible && anchor.getClientRects().length ? "visible" : "hidden"});
    };
    update();
    const observer = new IntersectionObserver(([entry]) => { visible = entry.isIntersecting; update(); });
    observer.observe(anchor);
    window.addEventListener("scroll", update, true);
    window.addEventListener("resize", update);
    return () => {
      observer.disconnect();
      window.removeEventListener("scroll", update, true);
      window.removeEventListener("resize", update);
    };
  }, [anchor, text]);
  return <div className={tooltipClass} ref={box} aria-hidden="true">{text}</div>;
}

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
  const [failures, setFailures] = useState<{anchor: HTMLElement; text: string; id: number}[]>([]);
  const tipShown = useRef(false);
  tipShown.current = Boolean(tip);
  const box = useRef<HTMLDivElement>(null);
  useDirectionChange(() => { setTip(undefined); });
  const [position, setPosition] = useState<{left: number; top: number}>();
  const last = useRef<Tip>(undefined);
  const [leaving, setLeaving] = useState<Tip>();

  useEffect(() => {
    const target = (node: EventTarget | null) => (node instanceof Element ? node.closest<HTMLElement>("[data-tooltip]") : null);
    let source: HTMLElement | null = null;
    const failedControls = new Set<HTMLElement>();
    let failureID = 0;
    const showFailure = (event: Event) => {
      const {anchor, text} = (event as CustomEvent<{anchor: HTMLElement; text: string}>).detail;
      if (text) {
        failedControls.add(anchor);
        if (source === anchor) {
          last.current = undefined;
          setLeaving(undefined);
          setTip(undefined);
        }
      } else {
        if (!failedControls.delete(anchor)) return;
        if (source === anchor && source.matches(":hover, :focus-visible")) show(anchor);
      }
      const id = ++failureID;
      setFailures(previous => {
        const others = previous.filter(failure => failure.anchor !== anchor);
        return text ? [...others, {anchor, text, id}] : others;
      });
    };
    const labelChanges = new MutationObserver(() => {
      if (source?.isConnected && (tipShown.current || source.matches(":hover, :focus-visible"))) show(source);
    });
    function show(element: HTMLElement | null) {
      if (source !== element) {
        source = element;
        labelChanges.disconnect();
        if (source) labelChanges.observe(source, {attributeFilter: ["data-tooltip"]});
      }
      const text = element && !failedControls.has(element) ? element.dataset.tooltip : undefined;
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
    document.addEventListener(actionFailureEvent, showFailure);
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
      document.removeEventListener(actionFailureEvent, showFailure);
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
    setPosition(placeTooltip(tip.rect, box.current));
  }, [tip]);

  // The render in which the tip goes away still has it in `last`, so the same element carries on into its close and is never taken off in between.
  const shown = tip ?? leaving ?? (last.current && motionOn() ? last.current : undefined);
  return <>
    {shown && <div ref={box} data-closing={tip ? undefined : ""} onAnimationEnd={() => { if (!tip) doneLeaving(); }} className={tooltipClass} aria-hidden="true"
      style={position ? {left: position.left, top: position.top} : {left: 0, top: 0, visibility: "hidden"}}>{shown.text}</div>}
    {failures.map(({anchor, text, id}) => <ActionFailureTooltip key={id} anchor={anchor} text={text} />)}
  </>;
}
