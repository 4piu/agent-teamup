import {memo, type HTMLAttributes} from "react";
import {Badge as BadgePart} from "@/components/ui/badge";

export type BadgeTone = "neutral" | "accent" | "success" | "warning" | "danger" | "outline";

/**
 * A small status chip: a member's status, a priority marker, "This browser". `dot` adds a leading status dot, and `busy` a
 * leading spinner for a state that is still changing (it stands still under reduced motion). `outline` renders as `neutral`.
 */
export const Badge = memo(function Badge({tone = "neutral", dot, busy, count, className, children, ...props}: HTMLAttributes<HTMLSpanElement> & {tone?: BadgeTone; dot?: boolean; busy?: boolean; count?: boolean}) {
  // A badge that is only a dot (presence) is a bare dot: an empty pill never renders.
  const bare = Boolean(dot) && !busy && (children === null || children === undefined || children === false);
  return <BadgePart tone={tone === "outline" ? "neutral" : tone} className={`ui-badge${bare ? " bg-transparent px-0 border-transparent" : ""}${className ? ` ${className}` : ""}`} data-tone={tone === "outline" ? "neutral" : tone} data-count={count || undefined} {...props}>
    {dot && <span className="ui-badge-dot size-2 flex-none rounded-full bg-current" aria-hidden="true" />}
    {busy && <span className="ui-badge-spinner size-2.5 flex-none rounded-full border-2 border-current border-r-transparent motion-safe:animate-spin" aria-hidden="true" />}
    {children}
  </BadgePart>;
});
