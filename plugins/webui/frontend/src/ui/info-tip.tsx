import {Info, TriangleAlert} from "lucide-react";
import {useId, useRef, useState, type ReactNode} from "react";
import {useT} from "../i18n";
import {Button} from "./button";
import {Popover} from "./popover";

const firstControl = 'button, [href], input, [tabindex]';

/** An open bubble is closed by Escape first; a surface that takes Escape for itself leaves the key alone while one is open. */
export const infoTipOpen = (): boolean => document.querySelector('.ui-info-tip[aria-expanded="true"]') !== null;

/**
 * An explanation (`info`) or the reason a control can't be used (`warning`) behind a small icon. The bubble opens on
 * hover, on keyboard focus (a pointer press that focuses the button does not open it by itself) and on tap or click; its text is also the icon's description, so a screen reader hears it on focus.
 * Focus opens it unless a pointer press caused it, so a click doesn't open it and then toggle it shut; blur closes it unless focus moves
 * into the bubble.
 */
export function InfoTip({kind, label, name: given, interactive = false, children}: {kind: "info" | "warning"; label: string; /** The bubble holds a control: Tab goes into it instead of closing it. */ interactive?: boolean; /** The icon's own accessible name, when "About <label>" does not say it. */ name?: string; children: ReactNode}) {
  const t = useT();
  const id = useId();
  const [open, setOpen] = useState(false);
  // A press focuses the button before its click: that focus must not open the bubble, or the click would toggle it shut.
  const pressed = useRef(false);
  const trigger = useRef<HTMLButtonElement>(null);
  // Escape returns focus to the button; that focus must not open the bubble again. Other closes return no focus.
  const closedAt = useRef(-Infinity);
  // A blur closes it without taking focus back from where the person went.
  const [keepFocus, setKeepFocus] = useState(false);
  const change = (next: boolean, reason?: string) => { if (!next && (reason === "escape-key" || reason === "direction-change")) closedAt.current = performance.now(); if (next) setKeepFocus(false); setOpen(next); };
  const name = given ?? t(kind === "info" ? "ui.infoTip.about" : "ui.infoTip.unavailable", {label});
  const Glyph = kind === "info" ? Info : TriangleAlert;
  return <Popover openOnHover arrow collisionPadding={16} side="bottom" align="start" label={name} className="ui-info-bubble" open={open} onOpenChange={(next, details) => change(next, details?.reason ?? "direction-change")} initialFocus={false} finalFocus={keepFocus ? false : undefined}
    trigger={<Button ref={trigger} variant="ghost" size="icon-sm" className={`ui-info-tip ui-info-tip-${kind}`} aria-label={name} aria-describedby={id}
      onPointerDown={() => { pressed.current = true; }} onClick={() => { pressed.current = false; }}
      onKeyDown={(event) => {
        if (event.key !== "Tab") return;
        // The bubble is in a portal, so Tab cannot reach it by order: an interactive bubble is entered by hand.
        const first = interactive && open && !event.shiftKey ? document.getElementById(id)?.querySelector<HTMLElement>(firstControl) : null;
        if (first) { event.preventDefault(); first.focus(); return; }
        setKeepFocus(true); change(false);
      }}
      onFocus={() => { if (!pressed.current && performance.now() - closedAt.current > 300) change(true); }}
      onBlur={(event) => { pressed.current = false; const next = event.relatedTarget; if (!(next instanceof Element && next.closest(".ui-info-bubble"))) { setKeepFocus(true); change(false); } }}><Glyph size={16} aria-hidden="true" /></Button>}>
    <div id={id} className="grid gap-2" onKeyDown={interactive ? (event) => {
      // Escape inside the bubble closes it and gives focus back to the icon without opening it again.
      if (event.key === "Escape") { event.preventDefault(); closedAt.current = performance.now(); change(false); trigger.current?.focus(); return; }
      // Tab moves between the bubble's controls by hand, as the bubble is in a portal; Shift+Tab from the first returns to the icon.
      if (event.key === "Tab") {
        const controls = [...event.currentTarget.querySelectorAll<HTMLElement>(firstControl)], at = controls.indexOf(event.target as HTMLElement);
        const next = event.shiftKey ? (at === 0 ? trigger.current : controls[at - 1]) : controls[at + 1];
        if (at >= 0 && next) { event.preventDefault(); next.focus(); }
      }
    } : undefined}>{children}</div>
  </Popover>;
}
