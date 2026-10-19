import {Popover as BasePopover} from "@base-ui/react/popover";
import type {ReactElement, ReactNode, RefObject} from "react";

/**
 * Content anchored to a trigger or to any element: it flips and shifts to stay on screen, Escape and an outside click
 * close it, and focus returns to the trigger (or to `finalFocus`). Give `open` and `onOpenChange` to control it (a choice
 * inside may close it). Without a `trigger` it opens only through `open`, positioned at `anchor`.
 * A modal popover blocks the page behind it while open; it traps focus only when it holds a PopoverClose.
 */
export function Popover({trigger, anchor, children, label, open, onOpenChange, side, align, className, modal, initialFocus, finalFocus}: {trigger?: ReactElement;
  anchor?: Element | null; children: ReactNode; label: string; open?: boolean; onOpenChange?: (open: boolean) => void; side?: "top" | "bottom" | "left" | "right";
  align?: "start" | "center" | "end"; className?: string; modal?: boolean; initialFocus?: RefObject<HTMLElement | null>; finalFocus?: RefObject<HTMLElement | null>}) {
  return <BasePopover.Root open={open} modal={modal} onOpenChange={onOpenChange ? (next) => onOpenChange(next) : undefined}>
    {trigger && <BasePopover.Trigger render={trigger} />}
    <BasePopover.Portal keepMounted><BasePopover.Positioner className="ui-positioner" anchor={anchor} side={side} align={align} sideOffset={6} collisionPadding={8}>
      <BasePopover.Popup className={`ui-popup ui-popover${className ? ` ${className}` : ""}`} aria-label={label} initialFocus={initialFocus} finalFocus={finalFocus}>{children}</BasePopover.Popup>
    </BasePopover.Positioner></BasePopover.Portal>
  </BasePopover.Root>;
}

/** A button that closes the popover it is in; a modal popover needs one to trap focus. */
export function PopoverClose({render, ...props}: {render: ReactElement} & Omit<React.ComponentProps<typeof BasePopover.Close>, "render">) {
  return <BasePopover.Close render={render} {...props} />;
}
