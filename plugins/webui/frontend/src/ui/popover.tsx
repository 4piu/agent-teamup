import {useMovingAnchor} from "./moving-anchor";
import {useState} from "react";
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

/**
 * Content anchored to a trigger or to any element: it flips and shifts to stay on screen, Escape and an outside click
 * close it, and focus returns to the trigger (or to `finalFocus`). Give `open` and `onOpenChange` to control it (a choice
 * inside may close it). Without a `trigger` it opens only through `open`, positioned at `anchor`.
 */
export function Popover({trigger, anchor, children, label, open, onOpenChange, side, align, className, initialFocus, finalFocus, collisionBoundary, fallbackAxisSide, onPointerEnter, onPointerLeave}: {trigger?: ReactElement;
  onPointerEnter?: PointerEventHandler<HTMLDivElement>; onPointerLeave?: PointerEventHandler<HTMLDivElement>;
  anchor?: Element | null; children: ReactNode; label: string; open?: boolean; onOpenChange?: ComponentProps<typeof BasePopover.Root>["onOpenChange"]; side?: "top" | "bottom" | "left" | "right";
  align?: "start" | "center" | "end"; className?: string; collisionBoundary?: Element | null; /** "none" keeps the popover on its side and lets it shrink, instead of moving beside its anchor when neither side fits (W5-9); unset keeps Base UI's default. */ fallbackAxisSide?: "start" | "end" | "none"; initialFocus?: RefObject<HTMLElement | null> | false; finalFocus?: RefObject<HTMLElement | null> | false}) {
  const [triggerElement, setTriggerElement] = useState<HTMLElement | null>(null);
  const [internalOpen, setInternalOpen] = useState(false);
  const movingAnchor = useMovingAnchor(anchor ?? triggerElement, open ?? internalOpen);
  return <BasePopover.Root open={open} onOpenChange={(next, details) => {onOpenChange?.(next, details); if (!details.isCanceled) setInternalOpen(next);}}>
    {trigger && <BasePopover.Trigger ref={setTriggerElement} render={trigger} />}
    {/* The popover stays 8 CSS pixels inside the viewport, or inside a supplied boundary (the page's popover inset). */}
    <BasePopover.Portal keepMounted><BasePopover.Positioner positionMethod="fixed" className="ui-positioner z-toast" anchor={movingAnchor} side={side} align={align} sideOffset={6} collisionBoundary={collisionBoundary ?? undefined} collisionAvoidance={fallbackAxisSide ? {fallbackAxisSide} : undefined} collisionPadding={8}>
      <BasePopover.Popup className={cn("ui-popup ui-popover max-w-popover p-3", popoverPopupClass, className)} aria-label={label}
        onPointerDownCapture={skipNativeSelectPress} onMouseDownCapture={skipNativeSelectPress} onPointerEnter={onPointerEnter} onPointerLeave={onPointerLeave} initialFocus={initialFocus} finalFocus={finalFocus}>{children}</BasePopover.Popup>
    </BasePopover.Positioner></BasePopover.Portal>
  </BasePopover.Root>;
}

/** A button that closes the popover it is in. */
export function PopoverClose({render, ...props}: {render: ReactElement} & Omit<React.ComponentProps<typeof BasePopover.Close>, "render">) {
  return <BasePopover.Close render={render} {...props} />;
}
