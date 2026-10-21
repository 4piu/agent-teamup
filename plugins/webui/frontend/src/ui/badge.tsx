import type {HTMLAttributes} from "react";

export type BadgeTone = "neutral" | "accent" | "success" | "warning" | "danger" | "outline";

/**
 * A small status chip: a member's status, a priority marker, "This browser". `dot` adds a leading status dot, and `busy` a
 * leading spinner for a state that is still changing (it stands still under reduced motion).
 */
export function Badge({tone = "neutral", dot, busy, className, children, ...props}: HTMLAttributes<HTMLSpanElement> & {tone?: BadgeTone; dot?: boolean; busy?: boolean}) {
  return <span className={`ui-badge${className ? ` ${className}` : ""}`} data-tone={tone} {...props}>{dot && <span className="ui-badge-dot" aria-hidden="true" />}{busy && <span className="ui-badge-spinner" aria-hidden="true" />}{children}</span>;
}
