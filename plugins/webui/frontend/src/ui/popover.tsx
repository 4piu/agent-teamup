import {Popover as BasePopover} from "@base-ui/react/popover";
import type {ReactElement, ReactNode} from "react";

/**
 * Content anchored to its trigger: it flips and shifts to stay on screen, Escape and an outside click close it, and focus
 * returns to the trigger. Give `open` and `onOpenChange` to control it (a choice inside may close it).
 */
export function Popover({trigger, children, label, open, onOpenChange, side, align, className}: {trigger: ReactElement; children: ReactNode; label: string;
  open?: boolean; onOpenChange?: (open: boolean) => void; side?: "top" | "bottom" | "left" | "right"; align?: "start" | "center" | "end"; className?: string}) {
  return <BasePopover.Root open={open} onOpenChange={onOpenChange ? (next) => onOpenChange(next) : undefined}>
    <BasePopover.Trigger render={trigger} />
    <BasePopover.Portal keepMounted><BasePopover.Positioner className="ui-positioner" side={side} align={align} sideOffset={6} collisionPadding={8}>
      <BasePopover.Popup className={`ui-popup ui-popover${className ? ` ${className}` : ""}`} aria-label={label}>{children}</BasePopover.Popup>
    </BasePopover.Positioner></BasePopover.Portal>
  </BasePopover.Root>;
}
