import {Popover as BasePopover} from "@base-ui/react/popover";
import type {ReactElement,ReactNode} from "react";
export function Popover({trigger,children,label}:{trigger:ReactElement;children:ReactNode;label:string}){return <BasePopover.Root><BasePopover.Trigger render={trigger}/><BasePopover.Portal keepMounted><BasePopover.Positioner sideOffset={6} collisionPadding={8}><BasePopover.Popup className="ui-popup ui-popover" aria-label={label}>{children}</BasePopover.Popup></BasePopover.Positioner></BasePopover.Portal></BasePopover.Root>;}
