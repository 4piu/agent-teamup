import {useState} from "react";
import {IconButton} from "./icon-button";

/** Splits a value for a middle ellipsis: the tail keeps the end of a path or ID, the head takes the rest. */
export function splitMiddle(text: string, tail = 14): {head: string; tail: string} {
  if (text.length <= tail * 2) return {head: text, tail: ""};
  return {head: text.slice(0, text.length - tail), tail: text.slice(-tail)};
}

/**
 * A shortened value that keeps the whole of it: the full text is the `title` and the accessible name, and `copy` adds a Copy
 * action (for a path or an ID). `middle` keeps the end visible (a path, an ID); otherwise the end is cut.
 */
export function TruncatedText({text, middle, mono, copyLabel, className}: {text: string; middle?: boolean; mono?: boolean; copyLabel?: string; className?: string}) {
  const [copied, setCopied] = useState<"copied" | "failed">();
  const parts = middle ? splitMiddle(text) : {head: text, tail: ""};
  const copy = async () => {
    try { await navigator.clipboard.writeText(text); setCopied("copied"); } catch { setCopied("failed"); }
  };
  return <span className={`ui-truncated${mono ? " ui-truncated-mono" : ""}${className ? ` ${className}` : ""}`}>
    <span className="ui-truncated-text" title={text}>
      <span className="visually-hidden">{text}</span>
      <span className="ui-truncated-head" aria-hidden="true">{parts.head}</span>
      {parts.tail && <span className="ui-truncated-tail" aria-hidden="true">{parts.tail}</span>}
    </span>
    {copyLabel && <IconButton icon="copy" label={copyLabel} variant="ghost" onClick={() => void copy()} />}
    {copyLabel && <span className="visually-hidden" role="status">{copied === "copied" ? "Copied" : copied === "failed" ? "Copy failed" : ""}</span>}
  </span>;
}
