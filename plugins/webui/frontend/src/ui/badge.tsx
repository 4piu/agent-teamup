import type {HTMLAttributes} from "react";

export type BadgeTone = "neutral" | "accent" | "success" | "warning" | "danger" | "outline";

/** A small status chip: a member's status, a priority marker, "This browser". `dot` adds a leading status dot. */
export function Badge({tone = "neutral", dot, className, children, ...props}: HTMLAttributes<HTMLSpanElement> & {tone?: BadgeTone; dot?: boolean}) {
  return <span className={`ui-badge${className ? ` ${className}` : ""}`} data-tone={tone} {...props}>{dot && <span className="ui-badge-dot" aria-hidden="true" />}{children}</span>;
}
