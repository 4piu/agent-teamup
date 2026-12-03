import {useDirectionChange} from "../use-direction-change";
import {useMovingAnchor} from "./moving-anchor";
import {useEffect, useLayoutEffect, useRef, useState} from "react";
import {useClosing, useReleaseClosed} from "../presence";
import {usePopupFocusRef, useReturnFocusAtClose} from "./focus-at-close";
import {Popover as BasePopover} from "@base-ui/react/popover";
import {cn} from "cn";
import {popoverPopupClass} from "@/components/ui/popover";
import type {ReactElement, ReactNode, RefObject, PointerEventHandler, ComponentProps} from "react";

// A native dropdown can consume the release that follows its opening press.
// Base UI would then mistake the next outside release for a drag from inside
// the popover and skip its click. Skip that tracker for native dropdowns only.
const skipNativeSelectPress: NonNullable<ComponentProps<typeof BasePopover.Popup>["onMouseDownCapture"]> = (event) => {
  const target = event.target;
  if (target instanceof HTMLSelectElement && !target.multiple && target.size <= 1) {
    event.preventBaseUIHandler();
  }
};

type Side = "top" | "bottom" | "inline-start" | "inline-end";
type OpenDetails = Parameters<NonNullable<ComponentProps<typeof BasePopover.Root>["onOpenChange"]>>[1];

/**
 * How a popover avoids the viewport edge. A `holdSide` popover shifts along its anchor from its first frame, so it never
 * opens on the far alignment and then moves to the near one (AT-363, MO-3); it may flip to the other side only until the
 * side it opened with is read, then it keeps that side.
 */
export function collisionFor(holdSide: boolean | undefined, held: Side | undefined, fallbackAxisSide: "start" | "end" | "none" | undefined) {
  if (held) return {side: "none", align: "shift", fallbackAxisSide: "none"} as const;
  if (holdSide) return {align: "shift"} as const;
  return fallbackAxisSide ? {fallbackAxisSide} : undefined;
}

/**
 * Content anchored to a trigger or to any element: it flips and shifts to stay on screen, Escape and an outside click
 * close it, and focus returns to the trigger (or to `finalFocus`). Give `open` and `onOpenChange` to control it (a choice
 * inside may close it). Without a `trigger` it opens only through `open`, positioned at `anchor`.
 */
export function Popover({trigger, anchor, children, label, open: wantedOpen, onOpenChange, side, align, className, initialFocus, finalFocus, collisionBoundary, fallbackAxisSide, onPointerEnter, onPointerLeave, holdSide, openOnHover, arrow, collisionPadding = 8}: {trigger?: ReactElement;
  /** An arrow on the popover's edge pointing at its anchor. */
  arrow?: boolean;
  /** The gap kept between the popover and the viewport edge, in CSS pixels (8 unless given). */
  collisionPadding?: number;
  /** The trigger also opens it on pointer hover (after Base UI's standard delay) and closes it on leave; focus and click work as ever. */
  openOnHover?: boolean;
  /** Keeps the side the popover opened on while it is open: content that grows extends away from the anchor instead of flipping it (AT-351 HC-3). */
  holdSide?: boolean;
  /** Pointer entry and exit of the popover's whole outer box, rounded corners included. */
  onPointerEnter?: PointerEventHandler<HTMLDivElement>; onPointerLeave?: PointerEventHandler<HTMLDivElement>;
  anchor?: Element | null; children: ReactNode; label: string; open?: boolean; onOpenChange?: (open: boolean, details?: OpenDetails) => void; side?: Side;
  align?: "start" | "center" | "end"; className?: string; collisionBoundary?: Element | null; /** "none" keeps the popover on its side and lets it shrink, instead of moving beside its anchor when neither side fits (W5-9); unset keeps Base UI's default. */ fallbackAxisSide?: "start" | "end" | "none"; initialFocus?: RefObject<HTMLElement | null> | false; finalFocus?: RefObject<HTMLElement | null> | false}) {
  const closing = useClosing();
  const release = useReleaseClosed();
  const [triggerElement, setTriggerElement] = useState<HTMLElement | null>(null);
  const [internalOpen, setInternalOpen] = useState(false);
  const isOpen = !closing && (wantedOpen ?? internalOpen);
  useDirectionChange(() => {
    if (!isOpen) return;
    setInternalOpen(false);
    onOpenChange?.(false);
  });
  const movingAnchor = useMovingAnchor(anchor ?? triggerElement, isOpen);
  const [positioner, setPositioner] = useState<HTMLElement | null>(null);
  const [held, setHeld] = useState<Side>();
  // A popover that has started to close takes no Tab stop and no pointer while its exit motion runs (CP-7); the part stays mounted until the motion ends. The positioner is inert, not only the popup: Base UI's focus guards are tabbable siblings of the popup inside it, and a Tab that lands on one while the part unmounts drops focus to the document (AT-396).
  const [popup, setPopup] = usePopupFocusRef(triggerElement ?? (anchor && anchor instanceof HTMLElement ? anchor : null));
  // Focus returns as the popover starts to close, not when its exit motion ends (MO-2): to `finalFocus`, else the trigger, else where it was on open.
  const opener = useRef<HTMLElement | null>(null);
  useLayoutEffect(() => { if (isOpen) opener.current = document.activeElement as HTMLElement | null; }, [isOpen]);
  useReturnFocusAtClose(isOpen, popup, () => finalFocus === false ? null : finalFocus?.current ?? triggerElement ?? (opener.current?.isConnected ? opener.current : null));
  useEffect(() => {
    if (!holdSide || !isOpen || !positioner) { setHeld(undefined); return; }
    // Floating UI places the popover a moment after it mounts, so the side it opened with is read once that has settled.
    let second = 0;
    const first = requestAnimationFrame(() => { second = requestAnimationFrame(() => {
      const value = positioner.getAttribute("data-side");
      if (value === "top" || value === "bottom" || value === "inline-start" || value === "inline-end") setHeld(value);
    }); });
    return () => { cancelAnimationFrame(first); cancelAnimationFrame(second); };
  }, [holdSide, isOpen, positioner]);
  return <BasePopover.Root open={isOpen} onOpenChangeComplete={(next) => { if (!next) release(); }} onOpenChange={(next, details) => {onOpenChange?.(next, details); if (!details.isCanceled) setInternalOpen(next);}}>
    {trigger && <BasePopover.Trigger ref={setTriggerElement} render={trigger} openOnHover={openOnHover} />}
    {/* The popover stays 8 CSS pixels inside the viewport, or inside a supplied boundary (the page's popover inset). */}
    <BasePopover.Portal keepMounted><BasePopover.Positioner ref={setPositioner} inert={!isOpen} onPointerEnter={onPointerEnter} onPointerLeave={onPointerLeave} positionMethod="fixed" className="ui-positioner z-toast" anchor={movingAnchor} side={held ?? side} align={align} sideOffset={6} collisionBoundary={collisionBoundary ?? undefined} collisionAvoidance={collisionFor(holdSide, held, fallbackAxisSide)} collisionPadding={collisionPadding}>
      <BasePopover.Popup ref={setPopup} className={cn("ui-popup ui-popover max-w-popover p-3", popoverPopupClass, className)} aria-label={label} data-held={held ? "" : undefined}
        onPointerDownCapture={skipNativeSelectPress} onMouseDownCapture={skipNativeSelectPress} initialFocus={initialFocus} finalFocus={false}>{children}{arrow && <BasePopover.Arrow className="ui-popover-arrow" />}</BasePopover.Popup>
    </BasePopover.Positioner></BasePopover.Portal>
  </BasePopover.Root>;
}

/** A button that closes the popover it is in. */
export function PopoverClose({render, ...props}: {render: ReactElement} & Omit<React.ComponentProps<typeof BasePopover.Close>, "render">) {
  return <BasePopover.Close render={render} {...props} />;
}
