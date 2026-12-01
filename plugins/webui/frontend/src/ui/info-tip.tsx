import {Info, TriangleAlert} from "lucide-react";
import {useId, type ReactNode} from "react";
import {Button} from "./button";
import {Popover} from "./popover";

/**
 * An explanation (`info`) or the reason a control can't be used (`warning`) behind a small icon (AT-426). The bubble opens on
 * hover, focus and tap; its text is also the icon's description, so a screen reader hears it on focus.
 */
export function InfoTip({kind, label, children}: {kind: "info" | "warning"; label: string; children: ReactNode}) {
  const id = useId();
  const name = kind === "info" ? `About ${label}` : `Why ${label} is unavailable`;
  const Glyph = kind === "info" ? Info : TriangleAlert;
  return <Popover openOnHover arrow collisionPadding={16} side="bottom" align="start" label={name} className="ui-info-bubble"
    trigger={<Button variant="ghost" size="icon-sm" className={`ui-info-tip ui-info-tip-${kind}`} aria-label={name} aria-describedby={id}><Glyph size={16} aria-hidden="true" /></Button>}>
    <div id={id} className="grid gap-2">{children}</div>
  </Popover>;
}
