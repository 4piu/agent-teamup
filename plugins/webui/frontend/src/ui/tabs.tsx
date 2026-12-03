import {tabIndexForKey} from "../inline-direction";
import {usePageDirection} from "../language-runtime";
import {type ButtonHTMLAttributes, type ComponentProps, type KeyboardEvent} from "react";
import {cn} from "cn";
import {tabClass, tabStripClass} from "@/components/ui/tabs";

/**
 * A strip of tabs (the WAI-ARIA pattern): Left and Right move focus between the tabs, Home and End go to the ends, and Tab leaves the strip
 * (only the selected tab is in the Tab order). A tab activates on click and on Enter or Space. A strip that handles the arrows itself
 * (it activates as focus moves) calls `preventDefault` and this stays out of its way.
 */
export function Tabs({className, onKeyDown, ...props}: ComponentProps<"div">) {
  const direction = usePageDirection();
  const keys = (event: KeyboardEvent<HTMLDivElement>) => {
    onKeyDown?.(event);
    if (event.defaultPrevented) return;
    const tabs = [...event.currentTarget.querySelectorAll<HTMLElement>('[role="tab"]:not(:disabled)')];
    const at = tabs.indexOf(document.activeElement as HTMLElement);
    if (at < 0) return;
    const next = tabIndexForKey(event.key, at, tabs.length, direction);
    if (next < 0) return;
    event.preventDefault();
    tabs[next].focus();
  };
  return <div role="tablist" data-slot="tabs-list" className={cn("ui-tabs", tabStripClass, className)} onKeyDown={keys} {...props} />;
}
export function Tab({className, ...props}: ButtonHTMLAttributes<HTMLButtonElement>) {
  const selected = props["aria-selected"] === true || props["aria-selected"] === "true";
  const known = props["aria-selected"] !== undefined;
  return <button type="button" role="tab" data-slot="tabs-trigger" tabIndex={known ? (selected ? 0 : -1) : undefined} className={cn("ui-tab", tabClass, className)} {...props} />;
}
